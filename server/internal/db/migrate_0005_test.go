package db

import (
	"context"
	"database/sql"
	"testing"
)

// Migration 0005 archives a disabled account with an audit entry, leaves an
// enabled one alone, drops the enabled column, and gives admin_user.archive
// to every role that held admin_user.disable.
func TestMigration0005_DisabledAccountBecomesArchived(t *testing.T) {
	conn, err := sql.Open("sqlite", "file:m0005?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })

	ms, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, conn, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);`)
	for _, m := range ms {
		if m.version >= 5 {
			break
		}
		mustExec(t, conn, m.sql)
		mustExec(t, conn, `INSERT INTO schema_migrations VALUES (?, 0);`, m.version)
	}
	mustExec(t, conn, `INSERT INTO admin_users(uuid, username, password_hash, role_id, enabled, created_at_ms, updated_at_ms)
		VALUES ('off', 'off', 'x', 'operator', 0, 0, 0), ('on', 'on', 'x', 'admin', 1, 0, 0);`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	var off, on sql.NullInt64
	if err := conn.QueryRow(`SELECT (SELECT archived_at_ms FROM admin_users WHERE uuid = 'off'), (SELECT archived_at_ms FROM admin_users WHERE uuid = 'on')`).Scan(&off, &on); err != nil {
		t.Fatal(err)
	}
	if !off.Valid || on.Valid {
		t.Fatalf("archived_at: off %v, on %v; want only the disabled account archived", off, on)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'admin_user.archived' AND resource_id = 'off'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audit entries = %d, %v", n, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('admin_users') WHERE name = 'enabled'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("admin_users.enabled still present (%d, %v)", n, err)
	}
	var old, renamed int
	if err := conn.QueryRow(`SELECT (SELECT COUNT(*) FROM role_permissions WHERE permission = 'admin_user.disable'),
		(SELECT COUNT(*) FROM role_permissions WHERE permission = 'admin_user.archive')`).Scan(&old, &renamed); err != nil {
		t.Fatal(err)
	}
	if old == 0 || renamed != old {
		t.Fatalf("admin_user.disable rows %d (kept), admin_user.archive rows %d; want one archive row per role that held disable", old, renamed)
	}
}
