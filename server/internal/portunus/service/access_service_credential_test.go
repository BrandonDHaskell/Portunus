package service_test

// Integration tests for the AccessService credentials + door_grants
// decision path.  These tests use an in-memory SQLite
// database with the production schema applied via the migration runner.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ── test helpers ──────────────────────────────────────────────────────────────

// seedModule commissions an access control unit on a door of the same ID, so
// a test can grant on "door-1" and tap at module "door-1". Tests that need
// the two IDs apart use seedDoor and seedModuleOnDoor.
func seedModule(t *testing.T, dbConn *sql.DB, moduleID string) {
	t.Helper()
	seedDoor(t, dbConn, moduleID)
	seedModuleOnDoor(t, dbConn, moduleID, moduleID)
}

// seedDoor inserts a door row.
func seedDoor(t *testing.T, dbConn *sql.DB, doorID string) {
	t.Helper()
	if _, err := dbConn.Exec(`INSERT OR IGNORE INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES (?,?,0,0)`, doorID, doorID); err != nil {
		t.Fatalf("seedDoor %q: %v", doorID, err)
	}
}

// seedModuleOnDoor inserts a commissioned access control unit bound to doorID.
func seedModuleOnDoor(t *testing.T, dbConn *sql.DB, moduleID, doorID string) {
	t.Helper()
	if _, err := dbConn.Exec(`INSERT OR IGNORE INTO modules(module_id, door_id, module_type, enabled, commissioned_at_ms, created_at_ms, updated_at_ms)
VALUES (?,?,'access_control_unit',1,1,0,0)`, moduleID, doorID); err != nil {
		t.Fatalf("seedModuleOnDoor %q: %v", moduleID, err)
	}
}

func openSvcTestDB(t *testing.T) (*sql.DB, *db.Worker) {
	t.Helper()
	dsn := fmt.Sprintf(
		"file:svc_test_%s?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)",
		t.Name(),
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("openSvcTestDB: %v", err)
	}
	conn.SetMaxOpenConns(1)
	conn.SetMaxIdleConns(1)
	if err := db.Migrate(context.Background(), conn); err != nil {
		conn.Close()
		t.Fatalf("openSvcTestDB migrate: %v", err)
	}
	w := db.NewWorker(conn)
	t.Cleanup(func() {
		w.Close()
		conn.Close()
	})
	return conn, w
}

// ── access decision tests ─────────────────────────────────────────────────────

// TestAccessService_CredentialPath_Granted verifies end-to-end grant when credential is
// active, enabled, and has a non-revoked door authorization.
func TestAccessService_CredentialPath_Granted(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)

	credentialID := "aaaaaaaa-0000-4000-8000-000000000001"
	moduleID := "module-a"
	const uidStr = "04:01:00:01"

	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x01}, nil)

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	registry := service.NewDeviceRegistry(deviceStore)
	eventStore := memory.NewAccessEventStore()
	svc := service.NewAccessService(registry, service.AccessPolicy{}, eventStore)
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{
		ModuleID: moduleID,
		CardUID:  uidStr,
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if !resp.Granted {
		t.Errorf("expected granted=true, got reason=%q", resp.Reason)
	}
	if resp.Reason != "credential_allowed" {
		t.Errorf("expected reason=credential_allowed, got %q", resp.Reason)
	}
}

func TestAccessService_CredentialPath_NoAuthorization(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	seedModule(t, dbConn, "module-a")

	credentialID := "aaaaaaaa-0000-4000-8000-000000000002"
	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x02}, nil)

	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	// The credential holds a door, but not the one it taps: the per-door check
	// must deny it (a credential with no door at all is denied earlier, as
	// credential_created).
	seedDoor(t, dbConn, "other-door")
	if _, err := moStore.GrantAuthorization(ctx, credentialID, "other-door", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}

	deviceStore := memory.NewDeviceStore([]string{"module-a"})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: "module-a", CardUID: "04:01:00:02"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("expected granted=false when no authorization exists")
	}
	if resp.Reason != "credential_not_authorized" {
		t.Errorf("expected reason=credential_not_authorized, got %q", resp.Reason)
	}
}

func TestAccessService_CredentialPath_RevokedAuthorization(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)

	credentialID := "aaaaaaaa-0000-4000-8000-000000000003"
	moduleID := "module-a"
	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x03}, nil)

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}
	// An active credential keeps its state when it loses its only door (a credential
	// that never scanned would go back to created instead).
	if _, err := maStore.RecordGrantedAccess(ctx, credentialID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := moStore.RevokeAuthorization(ctx, credentialID, moduleID, ""); err != nil {
		t.Fatalf("RevokeAuthorization: %v", err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: moduleID, CardUID: "04:01:00:03"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("expected granted=false for revoked authorization")
	}
	// After revoke the row still exists with revoked_at_ms set; GetAuthorization
	// returns it and decideCredential fires the RevokedAt branch.
	if resp.Reason != "authorization_revoked" {
		t.Errorf("expected reason=authorization_revoked, got %q", resp.Reason)
	}
}

func TestAccessService_CredentialPath_ExpiredAuthorization(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)

	credentialID := "aaaaaaaa-0000-4000-8000-000000000004"
	moduleID := "module-a"
	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x04}, nil)

	pastExpiry := time.Now().UTC().Add(-24 * time.Hour)

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", &pastExpiry, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: moduleID, CardUID: "04:01:00:04"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("expected granted=false for expired authorization")
	}
	if resp.Reason != "authorization_expired" {
		t.Errorf("expected reason=authorization_expired, got %q", resp.Reason)
	}
}

func TestAccessService_CredentialPath_InactiveCredential(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)

	credentialID := "aaaaaaaa-0000-4000-8000-000000000005"
	moduleID := "module-a"
	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x05}, nil)

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}
	// Its hard expiry passes and the sweep makes it inactive; it keeps its grant.
	past := time.Now().Add(-time.Hour)
	if err := maStore.UpdateCredentialPolicy(ctx, credentialID, &past, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := maStore.InactivateByHardDeadline(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: moduleID, CardUID: "04:01:00:05"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("expected granted=false for an inactive credential")
	}
	if resp.Reason != "credential_inactive" {
		t.Errorf("expected reason=credential_inactive, got %q", resp.Reason)
	}
}

func TestAccessService_CredentialPath_DisabledCredential(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)

	credentialID := "aaaaaaaa-0000-4000-8000-000000000006"
	moduleID := "module-a"
	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x06}, nil)

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}
	if err := maStore.SetEnabled(ctx, credentialID, false); err != nil {
		t.Fatalf("SetEnabled false: %v", err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: moduleID, CardUID: "04:01:00:06"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("expected granted=false for disabled credential")
	}
	if resp.Reason != "credential_disabled" {
		t.Errorf("expected reason=credential_disabled, got %q", resp.Reason)
	}
}

func TestAccessService_CredentialPath_UnknownCredential(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	seedModule(t, dbConn, "module-a")

	deviceStore := memory.NewDeviceStore([]string{"module-a"})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: "module-a", CardUID: "04:FF:FF:FF"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("expected granted=false for unknown credential")
	}
	if resp.Reason != "credential_not_found" {
		t.Errorf("expected reason=credential_not_found, got %q", resp.Reason)
	}
}

// TestAccessService_CredentialPath_UpdatesLastAccess verifies that a granted
// decision updates last_access_at_ms on the credential record.
func TestAccessService_CredentialPath_UpdatesLastAccess(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)

	credentialID := "aaaaaaaa-0000-4000-8000-000000000007"
	moduleID := "module-a"
	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x07}, nil)

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}

	before, _ := maStore.GetCredential(ctx, credentialID)
	if before.LastAccessAt != nil || before.State != store.CredentialStatePendingPermission {
		t.Errorf("before first access: last %v, state %s; want none, pending_permission_assignment", before.LastAccessAt, before.State)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)
	svc.SetAuditStore(sqlitestore.NewAuditStore(dbConn, writer))

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: moduleID, CardUID: "04:01:00:07"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if !resp.Granted {
		t.Fatalf("expected granted=true")
	}

	after, err := maStore.GetCredential(ctx, credentialID)
	if err != nil {
		t.Fatalf("GetCredential after access: %v", err)
	}
	if after.LastAccessAt == nil {
		t.Error("expected last_access_at to be set after granted access")
	}
	// The first successful scan makes the credential active, and says so in the
	// audit log as a system change.
	if after.State != store.CredentialStateActive || after.ActivatedAt == nil {
		t.Errorf("after first scan: state %s activated %v; want active", after.State, after.ActivatedAt)
	}
	var details, actorType string
	if err := dbConn.QueryRow(`SELECT details, actor_type FROM audit_log WHERE action = 'credential.state' AND resource_id = ?`, credentialID).Scan(&details, &actorType); err != nil {
		t.Fatalf("credential.state audit entry: %v", err)
	}
	if actorType != "system" || !strings.Contains(details, `"to":"active"`) || !strings.Contains(details, `"why":"first_scan"`) {
		t.Errorf("credential.state entry = %s by %s", details, actorType)
	}
}

// ── expiry worker tests ───────────────────────────────────────────────────────

func TestExpiryWorker_RunsOnStart(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	seedDoor(t, dbConn, "front")

	past := time.Now().UTC().Add(-1 * time.Hour)
	if err := maStore.CreateCredential(ctx, "worker-001", "", testHash("worker-001"), &past, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, "worker-001", "front", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}

	worker := service.NewExpiryWorker(maStore, nil, service.ExpiryWorkerConfig{IntervalMinutes: 60}, silentLogger())
	workerCtx, cancel := context.WithCancel(ctx)
	worker.Start(workerCtx)
	// Give the goroutine a moment to run the initial sweep.
	time.Sleep(50 * time.Millisecond)
	cancel()
	worker.Stop()

	rec, err := maStore.GetCredential(ctx, "worker-001")
	if err != nil {
		t.Fatalf("GetCredential: %v", err)
	}
	if rec.State != store.CredentialStateInactive || rec.InactiveReason != store.InactiveReasonHardExpiry {
		t.Errorf("worker-001 = %s %s, want inactive by hard expiry after the start-up sweep", rec.State, rec.InactiveReason)
	}
}

// ── credential uniqueness tests ───────────────────────────────────────────────

func TestCredentialService_Enroll_DuplicateActive(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	svc := service.NewCredentialService(maStore, nil)

	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x08}, nil)
	if _, err := svc.Enroll(ctx, "", credHash, nil, nil); err != nil {
		t.Fatalf("Enroll m1: %v", err)
	}
	// A card waiting for its first scan is refused as pending.
	if _, err := svc.Enroll(ctx, "", credHash, nil, nil); !errors.Is(err, service.ErrDuplicateCredentialPending) {
		t.Errorf("second enroll: got %v, want ErrDuplicateCredentialPending", err)
	}
}

func TestCredentialService_Enroll_DuplicateInactive(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	svc := service.NewCredentialService(maStore, nil)

	credHash := service.HashCardUID([]byte{0x04, 0x01, 0x00, 0x09}, nil)
	m1, err := svc.Enroll(ctx, "", credHash, nil, nil)
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if _, err := maStore.ArchiveCredential(ctx, m1.CredentialID, ""); err != nil {
		t.Fatalf("ArchiveCredential: %v", err)
	}
	if _, err := svc.Enroll(ctx, "", credHash, nil, nil); !errors.Is(err, service.ErrDuplicateCredentialInactive) {
		t.Errorf("enroll of an archived card: got %v, want ErrDuplicateCredentialInactive", err)
	}
}

// ── cross-path test ───────────────────────────────────────────────────────────

// TestAccess_FirmwareEnrolledCredential_IsGranted proves that a credential
// enrolled the way the provisioning console enrolls it (server receives raw UID
// bytes and applies HashCardUID) is subsequently granted when the access
// module taps the same card and sends the colon-formatted UID string.
//
// Keep the "firmware side" block annotated — it is the mirror of
// provisioning_fsm.cpp handle_credential_read (Scan 2) + server_comm.cpp
// handle_provision.  Any drift between that code and this block is a bug.
func TestAccess_FirmwareEnrolledCredential_IsGranted(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	moduleID := "module-prov"
	credentialID := "bbbbbbbb-0000-4000-8000-000000000001"
	secret := []byte("test-hmac-secret")

	// ── Firmware side (mirrors provisioning_fsm.cpp Scan 2 + server_comm handle_provision) ──
	// The device sends raw UID bytes in credential_uid; the server hashes them.
	rawUID := []byte{0x04, 0xA3, 0x2B, 0x1C}
	enrolledHash := service.HashCardUID(rawUID, secret)
	// ── End firmware side ──

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", enrolledHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := moStore.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)
	svc.SetCredentialHashSecret(secret)

	// ── Door side (mirrors system_fsm + server_comm card_uid encoding) ──
	// credential_uid_to_hex produces "04:A3:2B:1C" for rawUID above.
	resp, err := svc.Decide(ctx, types.AccessRequest{
		ModuleID: moduleID,
		CardUID:  "04:A3:2B:1C",
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if !resp.Granted {
		t.Errorf("expected granted=true for firmware-enrolled credential, got reason=%q", resp.Reason)
	}
}

// ── fail-open regression test ─────────────────────────────────────────────────

// TestAccessService_FailOpen_UnauthorizedModuleIsDenied is the wiring regression
// guard required by P1-1.  It constructs the service the same way main.go does
// (both credential-access and module-auth stores wired) and asserts that a credential
// whose credential IS enrolled but has NO door authorization is denied with
// reason "credential_not_authorized".
//
// If moduleAuthStore were ever accidentally removed from the wiring, the service
// would error out (branch 3/4 hard-error path), not silently grant.  If the
// credential-access path were accidentally replaced with a credential-only path, this
// test would catch the regression: "credential_allowed" would appear instead of
// "credential_not_authorized".
func TestAccessService_FailOpen_UnauthorizedModuleIsDenied(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	moduleID := "module-guard"
	seedModule(t, dbConn, moduleID)
	credentialID := "cccccccc-0000-4000-8000-000000000001"

	credHash := service.HashCardUID([]byte{0x04, 0xBB, 0xCC, 0xDD}, nil)

	if err := maStore.CreateCredential(ctx, credentialID, "", credHash, nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	// The credential holds a door, but not the one it taps: the per-door check
	// must deny it (a credential with no door at all is denied earlier, as
	// credential_created).
	seedDoor(t, dbConn, "other-door")
	if _, err := moStore.GrantAuthorization(ctx, credentialID, "other-door", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}

	deviceStore := memory.NewDeviceStore([]string{moduleID})
	svc := service.NewAccessService(service.NewDeviceRegistry(deviceStore), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	resp, err := svc.Decide(ctx, types.AccessRequest{
		ModuleID: moduleID,
		CardUID:  "04:BB:CC:DD",
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted {
		t.Error("enrolled credential with no door authorization must not be granted")
	}
	if resp.Reason != "credential_not_authorized" {
		t.Errorf("expected reason=credential_not_authorized, got %q — wiring regression?", resp.Reason)
	}
}

// ── pending (unapproved) credentials ──────────────────────────────────────────────

// A credential in created holds no door, so the grant check would deny it anyway;
// the state check denies it first, by name, even if a grant row exists that
// bypassed the store (written directly here).
func TestAccessService_CreatedCredential_DeniedWhateverRowsExist(t *testing.T) {
	ctx := context.Background()
	dbConn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(dbConn, writer)
	moStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	const moduleID, credentialID = "module-pend", "ffffffff-0000-4000-8000-000000000001"
	secret := []byte("pending-test-secret")

	seedModule(t, dbConn, moduleID)
	if err := maStore.CreateCredential(ctx, credentialID, "", service.HashCardUID([]byte{0x04, 0x11, 0x22, 0x33}, secret), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, err := dbConn.Exec(`INSERT INTO door_grants(credential_id, door_id, granted_at_ms) VALUES (?, ?, 0)`, credentialID, moduleID); err != nil {
		t.Fatal(err)
	}

	svc := service.NewAccessService(service.NewDeviceRegistry(memory.NewDeviceStore([]string{moduleID})), service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(maStore)
	svc.SetDoorGrantStore(moStore)
	svc.SetTimeZone(time.UTC)
	svc.SetCredentialHashSecret(secret)

	resp, err := svc.Decide(ctx, types.AccessRequest{ModuleID: moduleID, CardUID: "04:11:22:33"})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if resp.Granted || resp.Reason != "credential_created" {
		t.Fatalf("created credential: granted=%v reason=%q, want denied credential_created", resp.Granted, resp.Reason)
	}
	if rec, _ := maStore.GetCredential(ctx, credentialID); rec.State != store.CredentialStateCreated || rec.LastAccessAt != nil {
		t.Errorf("a denied scan changed the credential: %s, last %v", rec.State, rec.LastAccessAt)
	}
}
