package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/httpapi"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
	"github.com/BrandonDHaskell/Portunus/server/internal/replay"
)

// testCredentialHashSecret is non-empty so credential tests exercise the keyed
// HMAC path that production uses (hazard #1).
var testCredentialHashSecret = []byte("httpapi-test-credential-hash-secret")

type harnessOptions struct {
	HMACSecret   string
	ReplayWindow time.Duration // >0 wires a replay store
	TLSEnabled   bool
	AllowAll     bool
}

// harness is a full HTTP server wired the same way cmd/portunus-server/main.go
// wires it, backed by in-memory SQLite with the real migrations applied.
type harness struct {
	t      testing.TB
	TS     *httptest.Server
	Conn   *sql.DB
	Admin  *http.Cookie // bootstrapped "admin" account, must_change_pw cleared
	Access *service.AccessService

	AdminUsers  *sqlitestore.AdminUserStore
	Roles       *sqlitestore.RoleStore
	Credentials *sqlitestore.CredentialStore
	DoorGrants  *sqlitestore.DoorGrantStore
	Audit       *sqlitestore.AuditStore
	Auth        *service.AuthService
	Heartbeat   *service.HeartbeatService
	Provision   *service.ProvisionService
	DeviceAuth  *service.DeviceAuthMonitor
	Integrity   *service.IntegrityMonitor
	// Logs holds everything the server logged, for tests that check what
	// must never be logged.
	Logs      *lockedBuffer
	Dashboard *service.DashboardService
}

func newHarness(t testing.TB, opts harnessOptions) *harness {
	t.Helper()
	ctx := context.Background()

	conn := openAdminDB(t)
	writer := db.NewWorker(conn)
	t.Cleanup(func() { writer.Close() })
	logs := &lockedBuffer{}
	logger := log.New(logs, "", 0)

	deviceStore := sqlitestore.NewDeviceStore(conn, writer)
	heartbeatStore := sqlitestore.NewHeartbeatStore(conn, writer)
	accessEventStore := sqlitestore.NewAccessEventStore(conn, writer)
	moduleAdminStore := sqlitestore.NewModuleAdminStore(conn, writer)
	adminUserStore := sqlitestore.NewAdminUserStore(conn, writer)
	sessionStore := sqlitestore.NewSessionStore(conn, writer)
	roleStore := sqlitestore.NewRoleStore(conn, writer)
	credentialStore := sqlitestore.NewCredentialStore(conn, writer)
	doorGrantStore := sqlitestore.NewDoorGrantStore(conn, writer)
	auditStore := sqlitestore.NewAuditStore(conn, writer)

	registry := service.NewDeviceRegistry(deviceStore)
	accessSvc := service.NewAccessService(registry, service.AccessPolicy{AllowAll: opts.AllowAll}, accessEventStore)
	accessSvc.SetCredentialHashSecret(testCredentialHashSecret)
	accessSvc.SetCredentialStore(credentialStore)
	accessSvc.SetDoorGrantStore(doorGrantStore)
	accessSvc.SetTimeZone(time.UTC)
	if err := accessSvc.Validate(); err != nil {
		t.Fatalf("access Validate: %v", err)
	}

	authSvc := service.NewAuthService(adminUserStore, sessionStore, roleStore, logger, auditStore)
	if err := authSvc.Bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	var replayStore *replay.Store
	if opts.ReplayWindow > 0 {
		replayStore = replay.NewStore(opts.ReplayWindow)
	}

	deviceAuth := service.NewDeviceAuthMonitor(logger)
	integrity := service.NewIntegrityMonitor()
	dashboardSvc, err := service.NewDashboardService(service.DashboardDeps{
		Modules: moduleAdminStore, Health: heartbeatStore, Events: accessEventStore,
		Credentials: credentialStore, AuthFailures: deviceAuth,
	}, 120*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	accessLogSvc, err := service.NewAccessLogService(accessEventStore, moduleAdminStore)
	if err != nil {
		t.Fatal(err)
	}
	auditLogSvc, err := service.NewAuditLogService(auditStore, adminUserStore, moduleAdminStore)
	if err != nil {
		t.Fatal(err)
	}
	heartbeatSvc := service.NewHeartbeatService(heartbeatStore, registry)
	provisionSvc := service.NewProvisionService(registry, credentialStore, accessEventStore, testCredentialHashSecret, auditStore)

	archiveDir := t.TempDir()
	settings := service.NewSettingsService(sqlitestore.NewSettingsStore(conn, writer), auditStore)
	srv := httpapi.NewServer(httpapi.Dependencies{
		Logger:            logger,
		Addr:              ":0",
		HeartbeatService:  heartbeatSvc,
		AccessService:     accessSvc,
		ProvisionService:  provisionSvc,
		AdminService:      service.NewAdminService(moduleAdminStore, auditStore),
		AuthService:       authSvc,
		AdminUserService:  service.NewAdminUserService(adminUserStore, roleStore, sessionStore, auditStore),
		RoleService:       service.NewRoleService(roleStore, auditStore),
		CredentialService: service.NewCredentialService(credentialStore, auditStore, testCredentialHashSecret),
		DoorGrantService:  service.NewDoorGrantService(doorGrantStore, credentialStore, auditStore),
		DashboardService:  dashboardSvc,
		AccessLogService:  accessLogSvc,
		AuditLogService:   auditLogSvc,
		HMACSecret:        opts.HMACSecret,
		ReplayStore:       replayStore,
		DeviceAuthMonitor: deviceAuth,
		IntegrityMonitor:  integrity,
		TLSEnabled:        opts.TLSEnabled,
		SettingsService:   settings,
		NightlyJobs:       service.NewNightlyJobs(settings.NightlyStartTime, logger),
		LogArchiver: service.NewLogArchiver(sqlitestore.NewLogArchiveStore(conn, writer),
			func(ctx context.Context, year int) (store.LogArchiveFile, error) {
				return sqlitestore.OpenArchiveFile(ctx, archiveDir, year)
			}, auditStore, service.LogArchiveConfig{AccessLogAfterDays: 90, AuditLogAfterDays: 90}, logger),
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	h := &harness{
		Logs: logs,
		t:    t, TS: ts, Conn: conn, Access: accessSvc,
		AdminUsers: adminUserStore, Roles: roleStore, Credentials: credentialStore,
		DoorGrants: doorGrantStore, Audit: auditStore, Auth: authSvc,
		Heartbeat: heartbeatSvc, Provision: provisionSvc, DeviceAuth: deviceAuth, Integrity: integrity, Dashboard: dashboardSvc,
	}
	h.Admin = h.loginAs("admin")
	return h
}

// loginAs resets username's password to a known value (which also clears
// must_change_pw) and returns a session cookie.
func (h *harness) loginAs(username string) *http.Cookie {
	h.t.Helper()
	ctx := context.Background()
	user, err := h.AdminUsers.GetAdminUserByUsername(ctx, username)
	if err != nil {
		h.t.Fatalf("loginAs %q: %v", username, err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(testAdminPassword), bcrypt.MinCost)
	if err != nil {
		h.t.Fatalf("bcrypt: %v", err)
	}
	if err := h.AdminUsers.UpdatePasswordHash(ctx, user.UUID, string(hash)); err != nil {
		h.t.Fatalf("set password: %v", err)
	}
	sid, err := h.Auth.Login(ctx, username, testAdminPassword)
	if err != nil {
		h.t.Fatalf("login %q: %v", username, err)
	}
	return &http.Cookie{Name: "portunus_session", Value: sid}
}

// sessionWith creates a fresh role holding exactly perms, an admin user in that
// role, and returns a logged-in session cookie for it.
func (h *harness) sessionWith(perms []string, mustChangePW bool) *http.Cookie {
	h.t.Helper()
	ctx := context.Background()
	safe := strings.NewReplacer("/", "_", " ", "_").Replace(h.t.Name())
	roleID := fmt.Sprintf("r_%s_%d", safe, roleSeq.Add(1))
	if err := h.Roles.CreateRole(ctx, roleID, roleID, ""); err != nil {
		h.t.Fatalf("CreateRole: %v", err)
	}
	if err := h.Roles.SetRolePermissions(ctx, roleID, perms); err != nil {
		h.t.Fatalf("SetRolePermissions: %v", err)
	}
	username := "u_" + roleID
	if err := h.AdminUsers.CreateAdminUser(ctx, "uuid-"+roleID, username, "x", roleID); err != nil {
		h.t.Fatalf("CreateAdminUser: %v", err)
	}
	c := h.loginAs(username)
	if mustChangePW {
		if err := h.AdminUsers.SetMustChangePW(ctx, "uuid-"+roleID, true); err != nil {
			h.t.Fatalf("SetMustChangePW: %v", err)
		}
	}
	return c
}

var roleSeq atomic.Int64

// seedKnownModule commissions an access control unit on a door of the same
// ID, so DeviceRegistry reports it as known and a grant on that door opens it.
// chipID is the module ID for a test door name: names already in chip form
// are kept, others get a stable ac- ID, since a device request must carry a
// chip-derived ID (audit Q5).
func chipID(name string) string {
	if service.IsChipModuleID(name) {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	return "ac-" + hex.EncodeToString(sum[:6])
}

// seedKnownModule commissions a module, chipID(name), on a door named name.
func (h *harness) seedKnownModule(name string) {
	h.t.Helper()
	h.seedDoor(name)
	_, err := h.Conn.Exec(`INSERT INTO modules(module_id, door_id, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES (?,?,1,1,0,0)`, chipID(name), name)
	if err != nil {
		h.t.Fatalf("seedKnownModule %q: %v", name, err)
	}
}

// seedDoor inserts a door.
func (h *harness) seedDoor(doorID string) {
	h.t.Helper()
	if _, err := h.Conn.Exec(`INSERT OR IGNORE INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES (?,?,0,0)`, doorID, doorID); err != nil {
		h.t.Fatalf("seedDoor %q: %v", doorID, err)
	}
}

// discover inserts an uncommissioned module, as its first heartbeat would.
func (h *harness) discover(moduleID string) {
	h.t.Helper()
	if _, err := h.Conn.Exec(`INSERT INTO modules(module_id, enabled, created_at_ms, updated_at_ms) VALUES (?,0,0,0)`, moduleID); err != nil {
		h.t.Fatalf("discover %q: %v", moduleID, err)
	}
}

// seedActiveCredential creates an enabled credential with a stand-in card, in the
// created state (grant it a door to let it in), and returns its UUID. enroll
// swaps in a real card's hash.
func (h *harness) seedActiveCredential(credentialID string) string {
	h.t.Helper()
	if err := h.Credentials.CreateCredential(context.Background(), credentialID, "", testHash(credentialID), nil, nil); err != nil {
		h.t.Fatalf("CreateCredential: %v", err)
	}
	return credentialID
}

func (h *harness) grant(credentialID, doorID string) {
	h.t.Helper()
	if _, err := h.DoorGrants.GrantAuthorization(context.Background(), credentialID, doorID, "", nil, schedule.Schedule{}); err != nil {
		h.t.Fatalf("GrantAuthorization: %v", err)
	}
}

// decide runs the door-side access decision exactly as a device request would
// reach the service: the colon-formatted UID string the firmware sends.
func (h *harness) decide(moduleID, cardUID string) types.AccessResponse {
	h.t.Helper()
	resp, err := h.Access.Decide(context.Background(), types.AccessRequest{ModuleID: chipID(moduleID), CardUID: cardUID})
	if err != nil {
		h.t.Fatalf("Decide: %v", err)
	}
	return resp
}

// heartbeat records a heartbeat through the service, as a device request
// would, so the module's last-seen snapshot and health columns are written
// together.
func (h *harness) heartbeat(req types.HeartbeatRequest) {
	h.t.Helper()
	if _, err := h.Heartbeat.Record(context.Background(), req); err != nil {
		h.t.Fatalf("heartbeat %q: %v", req.ModuleID, err)
	}
}

// noRedirectClient returns a client that surfaces 3xx responses instead of
// following them, for UI handler assertions.
func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// postForm submits an HTML form with the given session cookie and returns the
// unfollowed response.
func (h *harness) postForm(path string, form url.Values, cookie *http.Cookie) *http.Response {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.TS.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		h.t.Fatalf("postForm: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		h.t.Fatalf("postForm do: %v", err)
	}
	return resp
}

// seedPEU inserts a commissioned provisioning & enrollment unit.
func (h *harness) seedPEU(moduleID string) {
	h.t.Helper()
	_, err := h.Conn.Exec(`INSERT INTO modules(module_id, enabled, commissioned_at_ms, module_type, created_at_ms, updated_at_ms) VALUES (?,1,1,'provisioning_enrollment_unit',0,0)`, moduleID)
	if err != nil {
		h.t.Fatalf("seedPEU %q: %v", moduleID, err)
	}
}

// enroll gives credentialID the canonical hash of a colon UID, the same hash
// every enrollment path produces. Test-only: credentials never change cards.
func (h *harness) enroll(credentialID, uid string) {
	h.t.Helper()
	raw, err := service.ParseCardUID(uid)
	if err != nil {
		h.t.Fatalf("ParseCardUID(%q): %v", uid, err)
	}
	if _, err := h.Conn.Exec(`UPDATE credentials SET credential_hash = ? WHERE credential_id = ?`,
		service.HashCardUID(raw, testCredentialHashSecret), credentialID); err != nil {
		h.t.Fatalf("enroll %s: %v", credentialID, err)
	}
}

// lockedBuffer is a bytes.Buffer safe for the server's concurrent writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// seedActiveSponsor creates an active credential with the colon UID's card, able
// to sponsor at a PEU: a door, then a successful scan.
func (h *harness) seedActiveSponsor(uid string) string {
	h.t.Helper()
	const id = "5a5a5a5a-0000-4000-8000-000000000001"
	h.seedActiveCredential(id)
	h.enroll(id, uid)
	h.seedDoor("sponsor-door")
	h.grant(id, "sponsor-door")
	if _, err := h.Credentials.RecordGrantedAccess(context.Background(), id, time.Now()); err != nil {
		h.t.Fatal(err)
	}
	return id
}
