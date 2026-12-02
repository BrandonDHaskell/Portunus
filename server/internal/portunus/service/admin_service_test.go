package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// errDB is a sentinel that stands in for a real database failure.
var errDB = errors.New("simulated disk I/O error")

// failingModuleStore fails every call with errDB, to prove the service never
// masks a database failure as a not-found or lifecycle error.
type failingModuleStore struct{ store.ModuleAdminStore }

func (failingModuleStore) CommissionModule(context.Context, string, string, store.ModuleDetails, store.ModuleType) error {
	return errDB
}
func (failingModuleStore) UpdateModuleDetails(context.Context, string, store.ModuleDetails) (store.ModuleDetails, error) {
	return store.ModuleDetails{}, errDB
}
func (failingModuleStore) ReplaceModule(context.Context, string, string) error { return errDB }
func (failingModuleStore) RevokeModule(context.Context, string) error          { return errDB }
func (failingModuleStore) GetModule(context.Context, string) (*store.ModuleRecord, error) {
	return nil, errDB
}
func (failingModuleStore) RegisterDoor(context.Context, string, string, string) error { return errDB }
func (failingModuleStore) GetDoor(context.Context, string) (*store.DoorRecord, error) {
	return nil, errDB
}
func (failingModuleStore) RetireDoor(context.Context, string, string) (int, []string, error) {
	return 0, nil, errDB
}

// newAdminFixture returns an AdminService over migrated in-memory SQLite.
func newAdminFixture(t *testing.T) (*service.AdminService, *sql.DB) {
	t.Helper()
	conn, w := openSvcTestDB(t)
	return service.NewAdminService(sqlitestore.NewModuleAdminStore(conn, w), nil, nil), conn
}

// discover inserts a module row as a heartbeat would: uncommissioned.
func discover(t *testing.T, conn *sql.DB, moduleID string) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO modules(module_id, enabled, created_at_ms, updated_at_ms) VALUES (?,0,0,0)`, moduleID); err != nil {
		t.Fatalf("discover %q: %v", moduleID, err)
	}
}

// ── B12: not-found vs DB-error propagation ────────────────────────────────────

func TestAdminService_DBErrorsPropagated(t *testing.T) {
	svc := service.NewAdminService(failingModuleStore{}, nil, nil)
	ctx := context.Background()

	checks := map[string]error{
		"revoke": svc.RevokeModule(ctx, "any", "adm"),
	}
	_, checks["commission"] = svc.CommissionModule(ctx, "pm-0000000000ff", types.CommissionModuleRequest{
		ModuleType: string(store.ModuleTypePEU), Location: "desk"}, "adm")
	_, checks["details"] = svc.UpdateModuleDetails(ctx, "any", types.UpdateModuleDetailsRequest{DisplayName: "x"}, "adm")
	_, checks["register door"] = svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "d", Name: "D"}, "adm")
	_, checks["retire door"] = svc.RetireDoor(ctx, "d", "adm")
	_, checks["get door"] = svc.GetDoor(ctx, "d")

	for name, err := range checks {
		if !errors.Is(err, errDB) {
			t.Errorf("%s: expected wrapped errDB, got %v", name, err)
		}
		for _, masked := range []error{service.ErrModuleNotFound, service.ErrDoorNotFound, service.ErrModuleRevoked, service.ErrDoorIDTaken} {
			if errors.Is(err, masked) {
				t.Errorf("%s: DB error masked as %v", name, masked)
			}
		}
	}
}

func TestAdminService_NotFound(t *testing.T) {
	svc, _ := newAdminFixture(t)
	ctx := context.Background()

	if err := svc.RevokeModule(ctx, "missing", "adm"); !errors.Is(err, service.ErrModuleNotFound) {
		t.Errorf("revoke: got %v", err)
	}
	if _, err := svc.CommissionModule(ctx, "pm-00000000dead", types.CommissionModuleRequest{ModuleType: "provisioning_enrollment_unit", Location: "x"}, "adm"); !errors.Is(err, service.ErrModuleNotFound) {
		t.Errorf("commission: got %v", err)
	}
	if _, err := svc.UpdateModuleDetails(ctx, "missing", types.UpdateModuleDetailsRequest{}, "adm"); !errors.Is(err, service.ErrModuleNotFound) {
		t.Errorf("details: got %v", err)
	}
	if _, err := svc.RetireDoor(ctx, "missing", "adm"); !errors.Is(err, service.ErrDoorNotFound) {
		t.Errorf("retire: got %v", err)
	}
}

// ── commissioning rules ───────────────────────────────────────────────────────

func TestCommissionModule_Validation(t *testing.T) {
	svc, conn := newAdminFixture(t)
	ctx := context.Background()
	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "door-a", Name: "A"}, "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "door-old", Name: "Old"}, "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetireDoor(ctx, "door-old", "adm"); err != nil {
		t.Fatal(err)
	}
	const acuID, peuID = "ac-0000000000e1", "pm-0000000000e2"
	discover(t, conn, acuID)
	discover(t, conn, peuID)

	acu := string(store.ModuleTypeACU)
	peu := string(store.ModuleTypePEU)
	cases := []struct {
		name string
		id   string
		req  types.CommissionModuleRequest
		want error
	}{
		{"ACU without door", acuID, types.CommissionModuleRequest{ModuleType: acu}, service.ErrModuleDoorRequired},
		{"type comes from the ID", acuID, types.CommissionModuleRequest{}, service.ErrModuleDoorRequired},
		{"ACU on missing door", acuID, types.CommissionModuleRequest{ModuleType: acu, DoorID: "nope"}, service.ErrDoorNotFound},
		{"ACU on retired door", acuID, types.CommissionModuleRequest{ModuleType: acu, DoorID: "door-old"}, service.ErrDoorRetired},
		{"PEU with door", peuID, types.CommissionModuleRequest{DoorID: "door-a", Location: "x"}, service.ErrModuleDoorNotAllowed},
		{"PEU without location", peuID, types.CommissionModuleRequest{ModuleType: peu}, service.ErrModuleLocationRequired},
		{"bad type", acuID, types.CommissionModuleRequest{ModuleType: "toaster"}, service.ErrInvalidModuleType},
		{"PEU type on an ac- ID", acuID, types.CommissionModuleRequest{ModuleType: peu, Location: "x"}, service.ErrModuleTypeMismatch},
		{"ACU type on a pm- ID", peuID, types.CommissionModuleRequest{ModuleType: acu, DoorID: "door-a"}, service.ErrModuleTypeMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.CommissionModule(ctx, tc.id, tc.req, "adm"); !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
	if _, err := svc.CommissionModule(ctx, "", types.CommissionModuleRequest{}, "adm"); !errors.Is(err, service.ErrModuleIDRequired) {
		t.Errorf("empty module id: got %v", err)
	}
}

func TestCommissionModule_ACUThenFixed(t *testing.T) {
	svc, conn := newAdminFixture(t)
	ctx := context.Background()
	for _, d := range []string{"door-a", "door-b"} {
		if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: d, Name: d}, "adm"); err != nil {
			t.Fatal(err)
		}
	}
	discover(t, conn, "ac-0000000000d1")

	info, err := svc.CommissionModule(ctx, "ac-0000000000d1", types.CommissionModuleRequest{DoorID: "door-a", DisplayName: "Front"}, "adm")
	if err != nil {
		t.Fatalf("commission: %v", err)
	}
	if info.Status != types.ModuleStatusActive || info.DoorID != "door-a" || info.ModuleType != string(store.ModuleTypeACU) {
		t.Errorf("commissioned module = %+v", info)
	}

	// The door cannot be changed by commissioning again.
	if _, err := svc.CommissionModule(ctx, "ac-0000000000d1", types.CommissionModuleRequest{DoorID: "door-b"}, "adm"); !errors.Is(err, service.ErrModuleAlreadyCommissioned) {
		t.Errorf("re-commission to another door: got %v", err)
	}
	// Name and location stay editable.
	info, err = svc.UpdateModuleDetails(ctx, "ac-0000000000d1", types.UpdateModuleDetailsRequest{DisplayName: "Front entrance"}, "adm")
	if err != nil || info.DisplayName != "Front entrance" || info.DoorID != "door-a" {
		t.Errorf("update details = %+v, %v", info, err)
	}
}

func TestCommissionModule_PEUHasLocationNotDoor(t *testing.T) {
	svc, conn := newAdminFixture(t)
	ctx := context.Background()
	discover(t, conn, "pm-0000000000c1")

	info, err := svc.CommissionModule(ctx, "pm-0000000000c1", types.CommissionModuleRequest{
		ModuleType: string(store.ModuleTypePEU), Location: "Front desk"}, "adm")
	if err != nil {
		t.Fatalf("commission PEU: %v", err)
	}
	if info.DoorID != "" || info.Location != "Front desk" {
		t.Errorf("PEU = %+v", info)
	}
	if _, err := svc.UpdateModuleDetails(ctx, "pm-0000000000c1", types.UpdateModuleDetailsRequest{DisplayName: "Console"}, "adm"); !errors.Is(err, service.ErrModuleLocationRequired) {
		t.Errorf("clearing a PEU location: got %v", err)
	}
}

func TestRevokeModule_PermanentAndIDNeverReused(t *testing.T) {
	svc, conn := newAdminFixture(t)
	ctx := context.Background()
	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "door-a", Name: "A"}, "adm"); err != nil {
		t.Fatal(err)
	}
	discover(t, conn, "ac-0000000000d2")
	if _, err := svc.CommissionModule(ctx, "ac-0000000000d2", types.CommissionModuleRequest{DoorID: "door-a"}, "adm"); err != nil {
		t.Fatal(err)
	}

	if err := svc.RevokeModule(ctx, "ac-0000000000d2", "adm"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := svc.RevokeModule(ctx, "ac-0000000000d2", "adm"); !errors.Is(err, service.ErrModuleRevoked) {
		t.Errorf("second revoke: got %v", err)
	}
	if _, err := svc.CommissionModule(ctx, "ac-0000000000d2", types.CommissionModuleRequest{DoorID: "door-a"}, "adm"); !errors.Is(err, service.ErrModuleAlreadyCommissioned) && !errors.Is(err, service.ErrModuleRevoked) {
		t.Errorf("re-commission revoked module: got %v", err)
	}
	info, err := svc.GetModule(ctx, "ac-0000000000d2")
	if err != nil || info.Status != types.ModuleStatusRevoked {
		t.Errorf("revoked module = %+v, %v", info, err)
	}
}

func TestRetireDoor_ThroughService(t *testing.T) {
	svc, conn := newAdminFixture(t)
	ctx := context.Background()
	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "door-a", Name: "A"}, "adm"); err != nil {
		t.Fatal(err)
	}
	discover(t, conn, "ac-0000000000d1")
	if _, err := svc.CommissionModule(ctx, "ac-0000000000d1", types.CommissionModuleRequest{DoorID: "door-a"}, "adm"); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.RetireDoor(ctx, "door-a", "adm"); !errors.Is(err, service.ErrDoorHasActiveModules) {
		t.Fatalf("retire with active module: got %v", err)
	}
	if err := svc.RevokeModule(ctx, "ac-0000000000d1", "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RetireDoor(ctx, "door-a", "adm"); err != nil {
		t.Fatalf("retire: %v", err)
	}
	door, err := svc.GetDoor(ctx, "door-a")
	if err != nil || !door.Retired || door.RetiredAt == "" {
		t.Errorf("retired door = %+v, %v", door, err)
	}
	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "door-a", Name: "A2"}, "adm"); !errors.Is(err, service.ErrDoorIDTaken) {
		t.Errorf("reuse retired door id: got %v", err)
	}
}

// Only chip-derived IDs ("ac-" or "pm-" + 12 lowercase hex) can be
// commissioned, so a module running older firmware with a configured ID is
// discovered but never trusted.
func TestCommissionModule_RequiresChipDerivedID(t *testing.T) {
	svc, conn := newAdminFixture(t)
	ctx := context.Background()
	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "door-a", Name: "A"}, "adm"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"door-001", "ac-DCB4D9142518", "ac-dcb4d914251", "ac-dcb4d91425188", "dcb4d9142518", "xx-dcb4d9142518", "AC-dcb4d9142518"} {
		discover(t, conn, id)
		if _, err := svc.CommissionModule(ctx, id, types.CommissionModuleRequest{DoorID: "door-a"}, "adm"); !errors.Is(err, service.ErrModuleIDFormat) {
			t.Errorf("commission %q: got %v, want ErrModuleIDFormat", id, err)
		}
	}
	discover(t, conn, "ac-dcb4d9142518")
	if _, err := svc.CommissionModule(ctx, "ac-dcb4d9142518", types.CommissionModuleRequest{DoorID: "door-a"}, "adm"); err != nil {
		t.Errorf("chip-derived ID: %v", err)
	}
}
