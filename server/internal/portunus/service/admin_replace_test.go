package service_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

type replaceFixture struct {
	conn  *sql.DB
	svc   *service.AdminService
	audit *sqlitestore.AuditStore
}

// newReplaceFixture: door "front" with a commissioned reader ac-…a1 named
// "Front reader", and discovered modules ac-…b1 and ac-…b2.
func newReplaceFixture(t *testing.T) replaceFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	f := replaceFixture{conn: conn, audit: sqlitestore.NewAuditStore(conn, w)}
	f.svc = service.NewAdminService(sqlitestore.NewModuleAdminStore(conn, w), nil, f.audit)
	ctx := context.Background()
	if _, err := f.svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "front", Name: "Front"}, "adm"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ac-0000000000a1", "ac-0000000000b1", "ac-0000000000b2"} {
		discover(t, conn, id)
	}
	if _, err := f.svc.CommissionModule(ctx, "ac-0000000000a1", types.CommissionModuleRequest{DoorID: "front", DisplayName: "Front reader"}, "adm"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f replaceFixture) module(t *testing.T, id string) *types.ModuleInfo {
	t.Helper()
	m, err := f.svc.GetModule(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestReplaceModule(t *testing.T) {
	f := newReplaceFixture(t)
	ctx := context.Background()

	got, err := f.svc.ReplaceModule(ctx, "ac-0000000000a1", "ac-0000000000b1", "adm")
	if err != nil {
		t.Fatal(err)
	}
	if got.ModuleID != "ac-0000000000b1" || got.DoorID != "front" || got.DisplayName != "Front reader" || got.Status != types.ModuleStatusActive {
		t.Errorf("replacement = %+v, want b1 commissioned on front as Front reader", got)
	}
	if old := f.module(t, "ac-0000000000a1"); old.Status != types.ModuleStatusRevoked || old.DoorID != "front" {
		t.Errorf("old module = %+v, want revoked and still bound to front", old)
	}

	entries, err := f.audit.ListAudit(ctx, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, e := range entries {
		if strings.HasPrefix(e.Action, "module.") && e.ResourceID != "" && strings.Contains(e.Details+e.ResourceID, "b1") {
			seen = append(seen, e.Action+" "+e.ResourceID)
		}
	}
	for _, want := range []string{"module.replace ac-0000000000a1", "module.commission ac-0000000000b1", "module.revoke ac-0000000000a1"} {
		found := false
		for _, s := range seen {
			found = found || s == want
		}
		if !found {
			t.Errorf("no %q audit entry; have %v", want, seen)
		}
	}
}

// A failure inside the transaction leaves both modules as they were: the old
// one still in service, the new one still discovered.
func TestReplaceModule_FailureLeavesBothUnchanged(t *testing.T) {
	f := newReplaceFixture(t)
	if _, err := f.conn.Exec(`CREATE TRIGGER test_fail_revoke BEFORE UPDATE OF revoked_at_ms ON modules
BEGIN SELECT RAISE(ABORT, 'test: revoke fails'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ReplaceModule(context.Background(), "ac-0000000000a1", "ac-0000000000b1", "adm"); err == nil {
		t.Fatal("replace succeeded although its revoke step failed")
	}
	if old := f.module(t, "ac-0000000000a1"); old.Status != types.ModuleStatusActive {
		t.Errorf("old module after a failed replace: %s, want active", old.Status)
	}
	if repl := f.module(t, "ac-0000000000b1"); repl.Status != types.ModuleStatusDiscovered {
		t.Errorf("new module after a failed replace: %s, want discovered", repl.Status)
	}
}

func TestReplaceModule_Refusals(t *testing.T) {
	f := newReplaceFixture(t)
	ctx := context.Background()
	discover(t, f.conn, "door-legacy")     // older firmware's configured ID: never trusted
	discover(t, f.conn, "pm-0000000000b3") // a PEU: cannot take over a door
	if _, err := f.svc.CommissionModule(ctx, "ac-0000000000b2", types.CommissionModuleRequest{DoorID: "front"}, "adm"); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name, old, new string
		want           error
	}{
		{"same module", "ac-0000000000a1", "ac-0000000000a1", service.ErrReplaceSameModule},
		{"replacement not chip-derived", "ac-0000000000a1", "door-legacy", service.ErrModuleIDFormat},
		{"replacement already commissioned", "ac-0000000000a1", "ac-0000000000b2", service.ErrReplacementNotDiscovered},
		{"replacement unknown", "ac-0000000000a1", "ac-0000000000ff", service.ErrModuleNotFound},
		{"old not commissioned", "ac-0000000000b1", "ac-0000000000a1", service.ErrModuleNotCommissioned},
		{"old unknown", "ac-00000000000f", "ac-0000000000b1", service.ErrModuleNotFound},
		{"replacement is another type", "ac-0000000000a1", "pm-0000000000b3", service.ErrModuleTypeMismatch},
	} {
		if _, err := f.svc.ReplaceModule(ctx, tt.old, tt.new, "adm"); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	if a1 := f.module(t, "ac-0000000000a1"); a1.Status != types.ModuleStatusActive {
		t.Errorf("a refused replace changed the old module: %s", a1.Status)
	}

	// A revoked module can neither be replaced again nor be a replacement.
	if _, err := f.svc.ReplaceModule(ctx, "ac-0000000000a1", "ac-0000000000b1", "adm"); err != nil {
		t.Fatal(err)
	}
	discover(t, f.conn, "ac-0000000000c1")
	if _, err := f.svc.ReplaceModule(ctx, "ac-0000000000a1", "ac-0000000000c1", "adm"); !errors.Is(err, service.ErrModuleRevoked) {
		t.Errorf("replacing a revoked module: %v", err)
	}
	if _, err := f.svc.ReplaceModule(ctx, "ac-0000000000b1", "ac-0000000000a1", "adm"); !errors.Is(err, service.ErrReplacementNotDiscovered) {
		t.Errorf("a revoked module as the replacement: %v", err)
	}
}
