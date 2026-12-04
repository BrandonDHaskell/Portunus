package db

import (
	"context"
	"database/sql"
	"testing"
)

// Migration 0002 turns a disabled credential into an archived one exactly as
// an account's archive would: grants revoked at the archive instant with
// reason credential_archived (so a restore gives them back), and an audit
// entry. Credentials that were enabled, or already archived, are untouched.
func TestMigration0002_DisabledBecomesArchived(t *testing.T) {
	ctx := context.Background()
	conn, err := sql.Open("sqlite", "file:m0002?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })

	// The database as a server on migration 0001 left it.
	ms, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if ms[0].version != 1 {
		t.Fatalf("first migration is %d", ms[0].version)
	}
	mustExec(t, conn, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);`)
	mustExec(t, conn, ms[0].sql)
	mustExec(t, conn, `INSERT INTO schema_migrations VALUES (1, 0);`)

	mustExec(t, conn, `INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES ('front', 'Front', 0, 0);`)
	for _, c := range []struct {
		id, state string
		enabled   int
		archived  any
	}{
		{"held", "active", 0, nil},
		{"open", "active", 1, nil},
		{"gone", "archived", 0, int64(5)},
	} {
		mustExec(t, conn, `INSERT INTO credentials(credential_id, credential_hash, lifecycle_state, enabled, created_at_ms, archived_at_ms)
			VALUES (?, randomblob(32), ?, ?, 0, ?);`, c.id, c.state, c.enabled, c.archived)
	}
	mustExec(t, conn, `INSERT INTO door_grants(credential_id, door_id, granted_at_ms) VALUES ('held', 'front', 1), ('open', 'front', 1);`)

	if err := Migrate(ctx, conn); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	var state string
	var archivedAt, revokedAt int64
	var reason string
	if err := conn.QueryRow(`SELECT lifecycle_state, archived_at_ms FROM credentials WHERE credential_id = 'held'`).Scan(&state, &archivedAt); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT revoked_at_ms, revoked_reason FROM door_grants WHERE credential_id = 'held'`).Scan(&revokedAt, &reason); err != nil {
		t.Fatal(err)
	}
	if state != "archived" || archivedAt == 0 || revokedAt != archivedAt || reason != "credential_archived" {
		t.Fatalf("held: state %s archived %d, grant revoked %d (%s); want archived with the grant revoked at the same instant as credential_archived",
			state, archivedAt, revokedAt, reason)
	}
	var audits int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'credential.archive' AND resource_id = 'held' AND actor_type = 'system'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit entries for held = %d, %v; want 1", audits, err)
	}

	var openRevoked sql.NullInt64
	if err := conn.QueryRow(`SELECT c.lifecycle_state, g.revoked_at_ms FROM credentials c JOIN door_grants g USING (credential_id) WHERE credential_id = 'open'`).Scan(&state, &openRevoked); err != nil {
		t.Fatal(err)
	}
	if state != "active" || openRevoked.Valid {
		t.Fatalf("open: state %s, grant revoked %v; want untouched", state, openRevoked)
	}
	if err := conn.QueryRow(`SELECT archived_at_ms FROM credentials WHERE credential_id = 'gone'`).Scan(&archivedAt); err != nil || archivedAt != 5 {
		t.Fatalf("gone: archived_at %d, %v; want its original archive kept", archivedAt, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit entries = %d, %v; want only the one for held", audits, err)
	}

	var cols int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('credentials') WHERE name = 'enabled'`).Scan(&cols); err != nil || cols != 0 {
		t.Fatalf("credentials.enabled still present (%d, %v)", cols, err)
	}
}

func mustExec(t *testing.T, conn *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}
