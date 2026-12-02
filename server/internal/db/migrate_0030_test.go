package db_test

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

// migrateUpTo29 applies every migration before 0030 by marking 0030 and
// every later migration as already applied (later ones may depend on 0030's
// tables), then returns a function that applies 0030 and the rest.
func migrateUpTo29(t *testing.T, conn *sql.DB) (apply0030 func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	for _, v := range migrationVersionsFrom(t, 30) {
		if _, err := conn.Exec(`INSERT INTO schema_migrations VALUES (?, 0)`, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("migrate to 0029: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := conn.Exec(`DELETE FROM schema_migrations WHERE version >= 30`); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx, conn); err != nil {
			t.Fatalf("apply 0030: %v", err)
		}
	}
}

// migrationVersionsFrom lists the embedded migration versions at or above
// from, read from the migrations directory.
func migrationVersionsFrom(t *testing.T, from int) []int {
	t.Helper()
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".sql") || len(name) < 4 {
			continue
		}
		v, err := strconv.Atoi(name[:4])
		if err != nil {
			t.Fatalf("migration %s: %v", name, err)
		}
		if v >= from {
			out = append(out, v)
		}
	}
	return out
}

// 0030 moves grants from modules to doors without widening anyone's access:
// one active grant per member and door survives, never-enforced time
// restrictions become revoked rows, and PEUs trade their door for a location.
func TestMigration0030_MovesGrantsToDoors(t *testing.T) {
	conn := emptyMemDB(t)
	apply := migrateUpTo29(t, conn)

	if _, err := conn.Exec(`
INSERT INTO doors(door_id, name, location, created_at_ms, updated_at_ms) VALUES
  ('front', 'Front', 'Building A', 0, 0),
  ('lab',   'Lab',   NULL,         0, 0);
INSERT INTO modules(module_id, door_id, module_type, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES
  ('entry',   'front', 'access_control_unit',          1, 1, 0, 0),
  ('exit',    'front', 'access_control_unit',          1, 1, 0, 0),
  ('lab-acu', 'lab',   'access_control_unit',          1, 1, 0, 0),
  ('loose',   NULL,    'access_control_unit',          0, NULL, 0, 0),
  ('console', 'front', 'provisioning_enrollment_unit', 1, 1, 0, 0);
INSERT INTO member_access(uuid, status, enabled, provisioning_status, created_at_ms) VALUES
  ('alice', 'active', 1, 'active', 0),
  ('bob',   'active', 1, 'active', 0),
  ('carol', 'active', 1, 'active', 0);
INSERT INTO module_authorizations(member_uuid, module_id, granted_at_ms, expires_at_ms, revoked_at_ms, time_restriction) VALUES
  -- alice holds both readers of 'front': the never-expiring grant must win
  ('alice', 'entry',   10, 5000, NULL, NULL),
  ('alice', 'exit',    20, NULL, NULL, NULL),
  -- an old revoked grant is history and stays revoked
  ('alice', 'lab-acu',  5, NULL, 7,    NULL),
  -- bob's lab grant was time-restricted (never enforced): must not stay active
  ('bob',   'lab-acu', 30, NULL, NULL, '{"days":"mon-fri"}'),
  -- carol's grant is on a module with no door: nothing to move it to
  ('carol', 'loose',   40, NULL, NULL, NULL),
  -- a grant on the PEU had no door after 0030 and is dropped
  ('carol', 'console', 50, NULL, NULL, NULL);
INSERT INTO role_permissions(role_id, permission, granted_at_ms)
  SELECT 'admin', 'door.delete', 0 WHERE NOT EXISTS (SELECT 1 FROM role_permissions WHERE role_id='admin' AND permission='door.delete');
`); err != nil {
		t.Fatalf("seed pre-0030 data: %v", err)
	}

	apply()

	type grant struct {
		member, door string
		expires      sql.NullInt64
		revoked      bool
	}
	rows, err := conn.Query(`SELECT member_uuid, door_id, expires_at_ms, revoked_at_ms IS NOT NULL
FROM door_authorizations ORDER BY member_uuid, door_id, revoked_at_ms IS NOT NULL, granted_at_ms`)
	if err != nil {
		t.Fatal(err)
	}
	var got []grant
	for rows.Next() {
		var g grant
		if err := rows.Scan(&g.member, &g.door, &g.expires, &g.revoked); err != nil {
			t.Fatal(err)
		}
		got = append(got, g)
	}
	rows.Close()

	want := []grant{
		{"alice", "front", sql.NullInt64{}, false},                        // never-expiring grant kept active
		{"alice", "front", sql.NullInt64{Int64: 5000, Valid: true}, true}, // duplicate recorded as revoked
		{"alice", "lab", sql.NullInt64{}, true},                           // revoked history
		{"bob", "lab", sql.NullInt64{}, true},                             // time-restricted -> revoked
	}
	if len(got) != len(want) {
		t.Fatalf("door_authorizations = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	var doorID sql.NullString
	var location string
	if err := conn.QueryRow(`SELECT door_id, location FROM modules WHERE module_id = 'console'`).Scan(&doorID, &location); err != nil {
		t.Fatal(err)
	}
	if doorID.Valid || location != "Front (Building A)" {
		t.Errorf("PEU after 0030: door=%v location=%q", doorID, location)
	}

	for perm, want := range map[string]int{
		"door.delete": 0, "door.retire": 1, "module.delete": 0, "module.edit": 1,
		"module_auth.grant_any": 0, "door_auth.grant_any": 1, "door_auth.list": 1,
	} {
		var n int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE role_id='admin' AND permission=?`, perm).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("admin %s: %d rows, want %d", perm, n, want)
		}
	}
	var operatorHeld int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE role_id='operator' AND permission='door_auth.grant_held'`).Scan(&operatorHeld)
	if operatorHeld != 1 {
		t.Errorf("operator door_auth.grant_held rows = %d, want 1", operatorHeld)
	}
}
