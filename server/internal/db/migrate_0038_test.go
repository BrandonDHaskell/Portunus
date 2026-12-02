package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

// 0038 maps every member to one lifecycle state, from the status and
// provisioning_status it held and the grants it holds, and removes no row.
func TestMigration0038_MapsMembersToLifecycleStates(t *testing.T) {
	ctx := context.Background()
	conn := emptyMemDB(t)
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	for _, v := range migrationVersionsFrom(t, 38) {
		if _, err := conn.Exec(`INSERT INTO schema_migrations VALUES (?, 0)`, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("migrate to 0037: %v", err)
	}

	now := time.Now().UnixMilli()
	day := int64(86400000)
	// uuid, status, provisioning_status, expires_at_ms, last_access_at_ms
	if _, err := conn.Exec(`
INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES ('front', 'Front', 0, 0);
INSERT INTO member_access(uuid, status, enabled, expires_at_ms, activated_at_ms, last_access_at_ms, created_at_ms, provisioning_status, archived_at_ms) VALUES
  ('scanned',       'active',    1, NULL, 100, 500,  10, 'active',                NULL),
  ('never-scanned', 'active',    1, NULL, 100, NULL, 10, 'active',                NULL),
  ('no-door',       'active',    1, NULL, 100, 500,  10, 'active',                NULL),
  ('expired-grant', 'active',    1, NULL, 100, 500,  10, 'active',                NULL),
  ('capture',       'active',    1, NULL, NULL, NULL, 10, 'pending_authorization', NULL),
  ('incomplete',    'active',    1, NULL, NULL, NULL, 10, 'incomplete',           NULL),
  ('hard-expired',  'expired',   1, ?,    100, 500,  10, 'active',                NULL),
  ('lapsed',        'expired',   1, NULL, 100, 500,  10, 'active',                NULL),
  ('archived',      'archived',  1, NULL, 100, 500,  10, 'active',                700),
  ('suspended',     'suspended', 1, NULL, 100, 500,  10, 'active',                NULL);
INSERT INTO door_authorizations(member_uuid, door_id, granted_at_ms, expires_at_ms, revoked_at_ms) VALUES
  ('scanned',       'front', 0, NULL, NULL),
  ('never-scanned', 'front', 0, NULL, NULL),
  ('no-door',       'front', 0, NULL, 50),
  ('expired-grant', 'front', 0, ?,    NULL),
  ('suspended',     'front', 0, NULL, NULL);
`, now-day, now-day); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.Exec(`DELETE FROM schema_migrations WHERE version >= 38`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("apply 0038: %v", err)
	}

	type row struct {
		state, reason string
		enabled       int
		changed       int64
	}
	want := map[string]row{
		"scanned":       {"active", "", 1, 100},
		"never-scanned": {"pending_permission_assignment", "", 1, 100},
		"no-door":       {"created", "", 1, 100},
		"expired-grant": {"created", "", 1, 100},
		"capture":       {"created", "", 1, 10},
		"incomplete":    {"created", "", 1, 10},
		"hard-expired":  {"inactive", "hard_expiry", 1, -1},
		"lapsed":        {"inactive", "inactivity", 1, -1},
		"archived":      {"archived", "", 1, 700},
		"suspended":     {"active", "", 0, 100},
	}
	rows, err := conn.Query(`SELECT uuid, lifecycle_state, COALESCE(inactive_reason,''), enabled, state_changed_at_ms FROM member_access`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	seen := 0
	for rows.Next() {
		var id string
		var got row
		if err := rows.Scan(&id, &got.state, &got.reason, &got.enabled, &got.changed); err != nil {
			t.Fatal(err)
		}
		seen++
		w, ok := want[id]
		if !ok {
			t.Errorf("unexpected member %s", id)
			continue
		}
		if w.changed == -1 {
			// The archive countdown of an expired member starts at the migration
			// (SQLite's 'now' has one-second resolution).
			if got.changed < now/1000*1000 {
				t.Errorf("%s: state_changed_at %d, want the migration time (>= %d)", id, got.changed, now/1000*1000)
			}
			got.changed = -1
		}
		if got != w {
			t.Errorf("%s = %+v, want %+v", id, got, w)
		}
	}
	if seen != len(want) {
		t.Errorf("%d members after 0038, want %d: no row may be removed", seen, len(want))
	}
	var grants int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM door_authorizations`).Scan(&grants); err != nil || grants != 5 {
		t.Errorf("door_authorizations = %d, %v; want 5", grants, err)
	}
}
