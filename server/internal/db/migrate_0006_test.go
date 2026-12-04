package db

import (
	"context"
	"database/sql"
	"testing"
)

// Migration 0006: new audit entries carry a JSON object or no details, and
// only the admin role starts with the password reset permission.
func TestMigration0006_AuditContract(t *testing.T) {
	conn, err := sql.Open("sqlite", "file:m0006?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatal(err)
	}

	insert := func(id string, details any) error {
		_, err := conn.Exec(`INSERT INTO audit_log(id, occurred_at_ms, action, details) VALUES (?, 1, 'x', ?)`, id, details)
		return err
	}
	for _, ok := range []struct {
		id      string
		details any
	}{{"a1", nil}, {"a2", `{}`}, {"a3", `{"reason":"self"}`}} {
		if err := insert(ok.id, ok.details); err != nil {
			t.Errorf("details %v refused: %v", ok.details, err)
		}
	}
	for _, bad := range []string{"olivia:operator", `["a"]`, `"text"`, `{"broken"`} {
		if err := insert("b-"+bad, bad); err == nil {
			t.Errorf("details %q accepted, want refused", bad)
		}
	}

	rows, err := conn.Query(`SELECT role_id FROM role_permissions WHERE permission = 'admin_user.reset_password'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var holders []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		holders = append(holders, r)
	}
	if len(holders) != 1 || holders[0] != "admin" {
		t.Fatalf("reset_password holders = %v, want [admin]", holders)
	}
}
