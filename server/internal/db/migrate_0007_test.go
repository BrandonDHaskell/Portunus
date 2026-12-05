package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
)

// Migration 0007: the permission trigger admits exactly what this server
// defines, the grant lookup has an index, and policy_version is gone.
func TestMigration0007_Hardening(t *testing.T) {
	conn, err := sql.Open("sqlite", "file:m0007?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `INSERT INTO roles(role_id, name, is_system, created_at_ms, updated_at_ms) VALUES ('t', 'T', 0, 1, 1)`)
	for _, p := range permissions.All() {
		if _, err := conn.Exec(`INSERT INTO role_permissions(role_id, permission, granted_at_ms) VALUES ('t', ?, 1)`, p); err != nil {
			t.Errorf("defined permission %s refused: %v", p, err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO role_permissions(role_id, permission, granted_at_ms) VALUES ('t', 'root.everything', 1)`); err == nil {
		t.Error("an undefined permission was accepted")
	}

	var plan string
	rows, err := conn.Query(`EXPLAIN QUERY PLAN SELECT grant_id FROM door_grants
		WHERE credential_id = 'c' AND door_id = 'd' ORDER BY granted_at_ms DESC, grant_id DESC LIMIT 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	rows.Close()
	if !strings.Contains(plan, "idx_door_grant_credential_door_time") {
		t.Errorf("grant lookup plan does not use the new index:\n%s", plan)
	}

	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('access_events') WHERE name = 'policy_version'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("policy_version still present (%d), err %v", n, err)
	}
}
