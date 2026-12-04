package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// Access is granted to a physical door. These tests run the decision over the
// real SQLite device registry, so revoking a module takes effect as in prod.

var doorSecret = []byte("door-test-secret")

const doorCredential = "dddddddd-0000-4000-8000-000000000001"

type doorFixture struct {
	conn   *sql.DB
	w      *db.Worker
	admin  *service.AdminService
	auth   *service.DoorGrantService
	access *service.AccessService
}

// newDoorFixture creates door "front", an approved credential enrolled as
// 04:DD:EE:01 and granted on "front", and an access service with allow-all off.
func newDoorFixture(t *testing.T) doorFixture {
	t.Helper()
	ctx := context.Background()
	conn, w := openSvcTestDB(t)
	credentials := sqlitestore.NewCredentialStore(conn, w)
	doorGrant := sqlitestore.NewDoorGrantStore(conn, w)

	f := doorFixture{
		conn:  conn,
		w:     w,
		admin: service.NewAdminService(sqlitestore.NewModuleAdminStore(conn, w), doorSecret, nil),
		auth:  service.NewDoorGrantService(doorGrant, credentials, nil),
	}
	f.access = service.NewAccessService(
		service.NewDeviceRegistry(sqlitestore.NewDeviceStore(conn, w)),
		service.AccessPolicy{}, memory.NewAccessEventStore())
	f.access.SetCredentialStore(credentials)
	f.access.SetDoorGrantStore(doorGrant)
	f.access.SetTimeZone(time.UTC)
	f.access.SetCredentialHashSecret(doorSecret)
	if err := f.access.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	if _, err := f.admin.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "front", Name: "Front"}, "adm"); err != nil {
		t.Fatal(err)
	}
	if err := credentials.CreateCredential(ctx, doorCredential, "", service.HashCardUID([]byte{0x04, 0xDD, 0xEE, 0x01}, doorSecret), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.GrantAuthorization(ctx, grantActor(), doorCredential, "front", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("grant door: %v", err)
	}
	return f
}

func (f doorFixture) commissionACU(t *testing.T, moduleID, doorID string) {
	t.Helper()
	discover(t, f.conn, moduleID)
	if _, err := f.admin.CommissionModule(context.Background(), moduleID, types.CommissionModuleRequest{DoorID: doorID}, "adm"); err != nil {
		t.Fatalf("commission %s: %v", moduleID, err)
	}
}

func (f doorFixture) tap(t *testing.T, moduleID string) types.AccessResponse {
	t.Helper()
	resp, err := f.access.Decide(context.Background(), types.AccessRequest{ModuleID: moduleID, CardUID: "04:DD:EE:01"})
	if err != nil {
		t.Fatalf("Decide(%s): %v", moduleID, err)
	}
	return resp
}

func wantDecision(t *testing.T, resp types.AccessResponse, granted bool, reason string) {
	t.Helper()
	if resp.Granted != granted || resp.Reason != reason {
		t.Errorf("decision = granted:%v reason:%q, want granted:%v reason:%q", resp.Granted, resp.Reason, granted, reason)
	}
}

// One grant on a door opens it through every reader on that door.
func TestDoorAccess_GrantCoversEveryModuleOnTheDoor(t *testing.T) {
	f := newDoorFixture(t)
	f.commissionACU(t, "ac-0000000000f1", "front")
	f.commissionACU(t, "ac-0000000000f2", "front")

	wantDecision(t, f.tap(t, "ac-0000000000f1"), true, "credential_allowed")
	wantDecision(t, f.tap(t, "ac-0000000000f2"), true, "credential_allowed")
}

// Replacing the hardware on a door changes nobody's access: the old module is
// revoked (its taps are refused), the new one works with no re-grant.
func TestDoorAccess_HardwareReplacementKeepsAccess(t *testing.T) {
	f := newDoorFixture(t)
	ctx := context.Background()
	f.commissionACU(t, "ac-0000000000f3", "front")
	wantDecision(t, f.tap(t, "ac-0000000000f3"), true, "credential_allowed")

	if err := f.admin.RevokeModule(ctx, "ac-0000000000f3", "adm"); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.tap(t, "ac-0000000000f3"), false, "unknown_module")

	grants, err := f.auth.ListByDoor(ctx, "front")
	if err != nil || len(grants) != 1 || grants[0].RevokedAt != nil {
		t.Fatalf("door grants after module revoke = %+v, %v", grants, err)
	}

	f.commissionACU(t, "ac-0000000000f4", "front")
	wantDecision(t, f.tap(t, "ac-0000000000f4"), true, "credential_allowed")
}

// A grant on one door never opens another.
func TestDoorAccess_OtherDoorDenied(t *testing.T) {
	f := newDoorFixture(t)
	if _, err := f.admin.RegisterDoor(context.Background(), types.RegisterDoorRequest{DoorID: "back", Name: "Back"}, "adm"); err != nil {
		t.Fatal(err)
	}
	f.commissionACU(t, "ac-0000000000f5", "back")
	wantDecision(t, f.tap(t, "ac-0000000000f5"), false, "credential_not_authorized")
}

// A module commissioned before the ID carried its type (pm- plus the bare
// MAC, here commissioned as an access control unit) keeps the type it was
// commissioned with and keeps getting decisions: the prefix is read only
// when commissioning.
func TestDoorAccess_LegacyACUWithPMIDStillGranted(t *testing.T) {
	f := newDoorFixture(t)
	if _, err := f.conn.Exec(`INSERT INTO modules(module_id, door_id, module_type, enabled, commissioned_at_ms, created_at_ms, updated_at_ms)
		VALUES ('pm-dcb4d9142518', 'front', 'access_control_unit', 1, 1, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.tap(t, "pm-dcb4d9142518"), true, "credential_allowed")
}

// A provisioning console never satisfies an access decision.
func TestDoorAccess_PEUDenied(t *testing.T) {
	f := newDoorFixture(t)
	discover(t, f.conn, "pm-0000000000f6")
	if _, err := f.admin.CommissionModule(context.Background(), "pm-0000000000f6", types.CommissionModuleRequest{
		ModuleType: string(store.ModuleTypePEU), Location: "Front desk"}, "adm"); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.tap(t, "pm-0000000000f6"), false, "module_not_access_point")
}

// A module that is known but has no door cannot grant. The registry here
// trusts the module (as a misconfiguration might) so the binding check is
// what denies.
func TestDoorAccess_UnassignedModuleDenied(t *testing.T) {
	f := newDoorFixture(t)
	discover(t, f.conn, "ac-0000000000f7")
	f.access = withRegistry(t, f, "ac-0000000000f7")
	wantDecision(t, f.tap(t, "ac-0000000000f7"), false, "module_unassigned")
}

// A retired door grants nothing, even if a module is somehow still bound and
// a grant row is still active.
func TestDoorAccess_RetiredDoorDenied(t *testing.T) {
	f := newDoorFixture(t)
	f.commissionACU(t, "ac-0000000000f8", "front")
	if _, err := f.conn.Exec(`UPDATE doors SET retired_at_ms = 1 WHERE door_id = 'front'`); err != nil {
		t.Fatal(err)
	}
	wantDecision(t, f.tap(t, "ac-0000000000f8"), false, "door_retired")
}

// withRegistry rebuilds the fixture's access service with an in-memory
// registry that trusts the given modules regardless of their database state.
func withRegistry(t *testing.T, f doorFixture, trusted ...string) *service.AccessService {
	t.Helper()
	svc := service.NewAccessService(service.NewDeviceRegistry(memory.NewDeviceStore(trusted)),
		service.AccessPolicy{}, memory.NewAccessEventStore())
	svc.SetCredentialStore(sqlitestore.NewCredentialStore(f.conn, f.w))
	svc.SetDoorGrantStore(sqlitestore.NewDoorGrantStore(f.conn, f.w))
	svc.SetTimeZone(time.UTC)
	svc.SetCredentialHashSecret(doorSecret)
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return svc
}

// failingResolveStore fails the module-to-door lookup with a database error.
type failingResolveStore struct{ store.DoorGrantStore }

func (failingResolveStore) ResolveModuleDoor(context.Context, string) (store.ModuleDoorBinding, error) {
	return store.ModuleDoorBinding{}, errBoom
}

// A database error while finding the module's door fails closed: the request
// errors (HTTP 500 / gRPC Internal), never a decision, and the audit trail
// records module_lookup_error.
func TestDoorAccess_DoorLookupErrorFailsClosed(t *testing.T) {
	f := newDoorFixture(t)
	f.commissionACU(t, "ac-0000000000f8", "front")

	events := memory.NewAccessEventStore()
	svc := service.NewAccessService(service.NewDeviceRegistry(sqlitestore.NewDeviceStore(f.conn, f.w)),
		service.AccessPolicy{}, events)
	svc.SetCredentialStore(sqlitestore.NewCredentialStore(f.conn, f.w))
	svc.SetDoorGrantStore(failingResolveStore{sqlitestore.NewDoorGrantStore(f.conn, f.w)})
	svc.SetTimeZone(time.UTC)
	svc.SetCredentialHashSecret(doorSecret)

	resp, err := svc.Decide(context.Background(), types.AccessRequest{ModuleID: "ac-0000000000f8", CardUID: "04:DD:EE:01"})
	if !errors.Is(err, errBoom) || resp.Granted {
		t.Fatalf("Decide = %+v, %v; want errBoom and no grant", resp, err)
	}
	got := events.Events()
	if len(got) != 1 || got[0].Granted || got[0].Reason != "module_lookup_error" {
		t.Fatalf("audit events = %+v, want one module_lookup_error deny", got)
	}
}

// A module the registry trusts but that has no row in the database (a
// registry and store out of step) is denied as unknown_module, not granted.
func TestDoorAccess_TrustedButMissingModuleDenied(t *testing.T) {
	f := newDoorFixture(t)
	f.access = withRegistry(t, f, "ac-00000000beef")
	wantDecision(t, f.tap(t, "ac-00000000beef"), false, "unknown_module")
}
