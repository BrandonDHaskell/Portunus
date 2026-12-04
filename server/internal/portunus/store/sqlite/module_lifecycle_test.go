package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// Modules and doors are permanent (migration 0030): a commissioned module
// keeps its door and type, revoke and retire cannot be undone, nothing is
// deleted, and an ID is never handed out twice.

func newLifecycleStores(t *testing.T) (*sql.DB, *sqlitestore.ModuleAdminStore, *sqlitestore.DoorGrantStore) {
	t.Helper()
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	return conn, sqlitestore.NewModuleAdminStore(conn, w), sqlitestore.NewDoorGrantStore(conn, w)
}

func TestModuleLifecycle_CommissionOnlyDiscovered(t *testing.T) {
	ctx := context.Background()
	conn, ms, _ := newLifecycleStores(t)
	seedDoor(t, conn, "door-a")

	err := ms.CommissionModule(ctx, "never-seen", "door-a", store.ModuleDetails{}, store.ModuleTypeACU)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("commission unknown module: got %v, want ErrNotFound", err)
	}

	seedModule(t, conn, "acu-1")
	if err := ms.CommissionModule(ctx, "acu-1", "door-a", store.ModuleDetails{DisplayName: "Front"}, store.ModuleTypeACU); err != nil {
		t.Fatalf("commission discovered module: %v", err)
	}
	err = ms.CommissionModule(ctx, "acu-1", "door-a", store.ModuleDetails{}, store.ModuleTypeACU)
	if !errors.Is(err, store.ErrModuleAlreadyCommissioned) {
		t.Fatalf("second commission: got %v, want ErrModuleAlreadyCommissioned", err)
	}

	rec, err := ms.GetModule(ctx, "acu-1")
	if err != nil || rec == nil {
		t.Fatalf("GetModule: %v", err)
	}
	if rec.DoorID != "door-a" || rec.CommissionedAt == nil || !rec.Enabled || rec.DisplayName != "Front" {
		t.Errorf("unexpected module after commission: %+v", rec)
	}
}

func TestModuleLifecycle_RevokeIsPermanent(t *testing.T) {
	ctx := context.Background()
	conn, ms, _ := newLifecycleStores(t)
	seedModule(t, conn, "acu-2")

	if err := ms.RevokeModule(ctx, "acu-2"); err != nil {
		t.Fatalf("RevokeModule: %v", err)
	}
	if err := ms.RevokeModule(ctx, "acu-2"); !errors.Is(err, store.ErrModuleRevoked) {
		t.Errorf("second revoke: got %v, want ErrModuleRevoked", err)
	}
	if err := ms.CommissionModule(ctx, "acu-2", "", store.ModuleDetails{Location: "x"}, store.ModuleTypePEU); !errors.Is(err, store.ErrModuleRevoked) {
		t.Errorf("commission revoked module: got %v, want ErrModuleRevoked", err)
	}
	if _, err := ms.UpdateModuleDetails(ctx, "acu-2", store.ModuleDetails{DisplayName: "n"}); !errors.Is(err, store.ErrModuleRevoked) {
		t.Errorf("update revoked module: got %v, want ErrModuleRevoked", err)
	}
}

func TestModuleLifecycle_UpdateDetailsReturnsPrevious(t *testing.T) {
	ctx := context.Background()
	conn, ms, _ := newLifecycleStores(t)
	seedModule(t, conn, "peu-1")
	if err := ms.CommissionModule(ctx, "peu-1", "", store.ModuleDetails{DisplayName: "Console", Location: "Lobby"}, store.ModuleTypePEU); err != nil {
		t.Fatalf("commission PEU: %v", err)
	}

	prev, err := ms.UpdateModuleDetails(ctx, "peu-1", store.ModuleDetails{DisplayName: "Console 2", Location: "Office"})
	if err != nil {
		t.Fatalf("UpdateModuleDetails: %v", err)
	}
	if prev.DisplayName != "Console" || prev.Location != "Lobby" {
		t.Errorf("previous details = %+v", prev)
	}
	rec, _ := ms.GetModule(ctx, "peu-1")
	if rec.DisplayName != "Console 2" || rec.Location != "Office" || rec.DoorID != "" {
		t.Errorf("module after update = %+v", rec)
	}
}

func TestDoorLifecycle_IDNeverReused(t *testing.T) {
	ctx := context.Background()
	_, ms, _ := newLifecycleStores(t)

	if err := ms.RegisterDoor(ctx, "door-x", "X", ""); err != nil {
		t.Fatalf("RegisterDoor: %v", err)
	}
	if err := ms.RegisterDoor(ctx, "door-x", "Other", "elsewhere"); !errors.Is(err, store.ErrDoorIDTaken) {
		t.Fatalf("re-register door: got %v, want ErrDoorIDTaken", err)
	}
	if _, _, err := ms.RetireDoor(ctx, "door-x", "admin"); err != nil {
		t.Fatalf("RetireDoor: %v", err)
	}
	if err := ms.RegisterDoor(ctx, "door-x", "X again", ""); !errors.Is(err, store.ErrDoorIDTaken) {
		t.Errorf("register retired door ID: got %v, want ErrDoorIDTaken", err)
	}
	door, err := ms.GetDoor(ctx, "door-x")
	if err != nil || door.Name != "X" || door.RetiredAt == nil {
		t.Errorf("door after retire = %+v, %v", door, err)
	}
}

func TestDoorLifecycle_RetireRevokesGrantsAndNeedsNoActiveModule(t *testing.T) {
	ctx := context.Background()
	conn, ms, das := newLifecycleStores(t)
	seedDoor(t, conn, "door-r")
	seedCredential(t, conn, "m-r1")
	seedCredential(t, conn, "m-r2")
	seedModule(t, conn, "acu-r")
	if err := ms.CommissionModule(ctx, "acu-r", "door-r", store.ModuleDetails{}, store.ModuleTypeACU); err != nil {
		t.Fatalf("commission: %v", err)
	}
	for _, m := range []string{"m-r1", "m-r2"} {
		if _, err := das.GrantAuthorization(ctx, m, "door-r", "admin", nil, schedule.Schedule{}); err != nil {
			t.Fatalf("grant %s: %v", m, err)
		}
	}

	if _, _, err := ms.RetireDoor(ctx, "door-r", "admin"); !errors.Is(err, store.ErrDoorHasActiveModules) {
		t.Fatalf("retire with active module: got %v, want ErrDoorHasActiveModules", err)
	}
	if err := ms.RevokeModule(ctx, "acu-r"); err != nil {
		t.Fatalf("RevokeModule: %v", err)
	}
	n, demoted, err := ms.RetireDoor(ctx, "door-r", "admin")
	if err != nil || n != 2 {
		t.Fatalf("RetireDoor = %d, %v; want 2 grants revoked", n, err)
	}
	// Both credentials held only this door and had not scanned yet, so they go
	// back to waiting for a door.
	if !slices.Equal(demoted, []string{"m-r1", "m-r2"}) {
		t.Errorf("demoted = %v, want [m-r1 m-r2]", demoted)
	}
	var state, reason string
	if err := conn.QueryRow(`SELECT m.lifecycle_state, a.revoked_reason FROM credentials m
		JOIN door_grants a ON a.credential_id = m.credential_id WHERE m.credential_id = 'm-r1'`).Scan(&state, &reason); err != nil ||
		state != "created" || reason != "door_retired" {
		t.Errorf("m-r1 after retire: state %q, grant reason %q, %v", state, reason, err)
	}
	if _, _, err := ms.RetireDoor(ctx, "door-r", "admin"); !errors.Is(err, store.ErrDoorRetired) {
		t.Errorf("second retire: got %v, want ErrDoorRetired", err)
	}
	if _, ok, _ := das.HasActiveAuthorization(ctx, "m-r1", "door-r"); ok {
		t.Error("grant still active after retire")
	}
	list, _ := das.ListByDoor(ctx, "door-r")
	if len(list) != 2 {
		t.Errorf("retired door grants kept as history: got %d rows, want 2", len(list))
	}
}

func TestDoorGrant_ResolveModuleDoor(t *testing.T) {
	ctx := context.Background()
	conn, ms, das := newLifecycleStores(t)
	seedDoor(t, conn, "door-b")
	seedModule(t, conn, "acu-b")
	seedModule(t, conn, "peu-b")
	seedModule(t, conn, "disc-b")
	if err := ms.CommissionModule(ctx, "acu-b", "door-b", store.ModuleDetails{}, store.ModuleTypeACU); err != nil {
		t.Fatal(err)
	}
	if err := ms.CommissionModule(ctx, "peu-b", "", store.ModuleDetails{Location: "Desk"}, store.ModuleTypePEU); err != nil {
		t.Fatal(err)
	}

	b, err := das.ResolveModuleDoor(ctx, "acu-b")
	if err != nil || b.ModuleType != store.ModuleTypeACU || b.DoorID != "door-b" || b.DoorRetired {
		t.Errorf("ACU binding = %+v, %v", b, err)
	}
	b, err = das.ResolveModuleDoor(ctx, "peu-b")
	if err != nil || b.ModuleType != store.ModuleTypePEU || b.DoorID != "" {
		t.Errorf("PEU binding = %+v, %v", b, err)
	}
	b, err = das.ResolveModuleDoor(ctx, "disc-b")
	if err != nil || b.DoorID != "" {
		t.Errorf("discovered binding = %+v, %v", b, err)
	}
	if _, err := das.ResolveModuleDoor(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown module: got %v, want ErrNotFound", err)
	}

	if retired, err := das.DoorRetired(ctx, "door-b"); err != nil || retired {
		t.Errorf("DoorRetired(door-b) = %v, %v", retired, err)
	}
	if _, err := das.DoorRetired(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("DoorRetired unknown: got %v, want ErrNotFound", err)
	}
}

// The database itself refuses what the service layer never does, so a stray
// SQL statement or a future bug cannot quietly break permanence.
func TestPermanenceTriggers(t *testing.T) {
	ctx := context.Background()
	conn, ms, _ := newLifecycleStores(t)
	seedDoor(t, conn, "door-t")
	seedDoor(t, conn, "door-u")
	seedDoor(t, conn, "door-v")
	seedModule(t, conn, "acu-t")
	seedModule(t, conn, "acu-new")
	seedCredential(t, conn, "cred-t")
	if err := ms.CommissionModule(ctx, "acu-t", "door-t", store.ModuleDetails{}, store.ModuleTypeACU); err != nil {
		t.Fatal(err)
	}
	if err := ms.RevokeModule(ctx, "acu-t"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ms.RetireDoor(ctx, "door-u", ""); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"delete module":    `DELETE FROM modules WHERE module_id = 'acu-t'`,
		"delete door":      `DELETE FROM doors WHERE door_id = 'door-u'`,
		"move module":      `UPDATE modules SET door_id = 'door-v' WHERE module_id = 'acu-t'`,
		"retype module":    `UPDATE modules SET module_type = 'provisioning_enrollment_unit' WHERE module_id = 'acu-t'`,
		"un-revoke module": `UPDATE modules SET revoked_at_ms = NULL WHERE module_id = 'acu-t'`,
		"re-enable module": `UPDATE modules SET enabled = 1 WHERE module_id = 'acu-t'`,
		"un-retire door":   `UPDATE doors SET retired_at_ms = NULL WHERE door_id = 'door-u'`,
	}
	for name, stmt := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := conn.ExecContext(ctx, stmt)
			if err == nil || !strings.Contains(err.Error(), "permanent") && !strings.Contains(err.Error(), "keeps its door") {
				t.Errorf("%s: got %v, want trigger abort", stmt, err)
			}
		})
	}

	// Migration 0004: a retired door gets no new module and no new grant.
	for name, stmt := range map[string]string{
		"module onto retired door": `UPDATE modules SET door_id = 'door-u', commissioned_at_ms = 1 WHERE module_id = 'acu-new'`,
		"grant on retired door":    `INSERT INTO door_grants(credential_id, door_id, granted_at_ms) VALUES ('cred-t', 'door-u', 1)`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err == nil || !strings.Contains(err.Error(), "retired door") {
			t.Errorf("%s: got %v, want trigger abort", name, err)
		}
	}

	// Heartbeat-style writes on a revoked module still work.
	if _, err := conn.ExecContext(ctx, `UPDATE modules SET last_seen_at_ms = ? WHERE module_id = 'acu-t'`,
		time.Now().UnixMilli()); err != nil {
		t.Errorf("last_seen update on revoked module: %v", err)
	}
}
