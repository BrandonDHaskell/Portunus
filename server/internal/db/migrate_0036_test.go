package db_test

import (
	"context"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

// 0036 rebuilds audit_log to allow a cli actor; every row and index must
// survive, and the other checks must still hold.
func TestMigration0036_AuditLogKeepsRowsAndAllowsCLI(t *testing.T) {
	conn := emptyMemDB(t)
	ctx := context.Background()
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);
INSERT INTO schema_migrations VALUES (36, 0);`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("migrate to 0035: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO audit_log(id, occurred_at_ms, actor_uuid, actor_type, action, resource_type, resource_id, details, ip_address, result) VALUES
  ('a', 1, 'adm', 'admin', 'door.register', 'door', 'front', '{"name":"Front"}', '10.0.0.1:1', 'success'),
  ('b', 2, NULL, 'system', 'member.expire', 'member_access', NULL, NULL, NULL, 'failure')`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO audit_log(id, occurred_at_ms, actor_type, action) VALUES ('c', 3, 'cli', 'x')`); err == nil {
		t.Fatal("a cli actor was accepted before 0036")
	}

	if _, err := conn.Exec(`DELETE FROM schema_migrations WHERE version = 36`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("apply 0036: %v", err)
	}

	var n int
	var details, ip, result string
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows after 0036 = %d, %v; want 2", n, err)
	}
	if err := conn.QueryRow(`SELECT details, ip_address, result FROM audit_log WHERE id = 'a'`).Scan(&details, &ip, &result); err != nil ||
		details != `{"name":"Front"}` || ip != "10.0.0.1:1" || result != "success" {
		t.Errorf("row a = %q %q %q, %v", details, ip, result, err)
	}
	if _, err := conn.Exec(`INSERT INTO audit_log(id, occurred_at_ms, actor_type, action) VALUES ('c', 3, 'cli', 'admin_user.password_reset')`); err != nil {
		t.Errorf("cli actor rejected after 0036: %v", err)
	}
	if _, err := conn.Exec(`INSERT INTO audit_log(id, occurred_at_ms, actor_type, action) VALUES ('d', 4, 'robot', 'x')`); err == nil {
		t.Error("an unknown actor type was accepted")
	}
	if _, err := conn.Exec(`INSERT INTO audit_log(id, occurred_at_ms, action, result) VALUES ('e', 5, 'x', 'maybe')`); err == nil {
		t.Error("an unknown result was accepted")
	}
	for _, idx := range []string{"idx_audit_log_time", "idx_audit_log_actor_time", "idx_audit_log_action_time", "idx_audit_log_resource_time"} {
		if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s missing after 0036", idx)
		}
	}
}
