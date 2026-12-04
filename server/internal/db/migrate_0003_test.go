package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
)

// Migration 0003's transition trigger allows exactly the documented
// credential state changes (docs/database.md, Credential lifecycle states).
func TestMigration0003_CredentialTransitions(t *testing.T) {
	allowed := map[string][]string{
		"created":                       {"pending_permission_assignment", "archived"},
		"pending_permission_assignment": {"active", "created", "inactive", "archived"},
		"active":                        {"inactive", "archived"},
		"inactive":                      {"pending_permission_assignment", "archived"},
		"archived":                      {"pending_permission_assignment", "created"},
	}
	states := []string{"created", "pending_permission_assignment", "active", "inactive", "archived"}

	conn, err := sql.Open("sqlite", "file:m0003?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatal(err)
	}

	reason := func(state string) any {
		if state == "inactive" {
			return "inactivity"
		}
		return nil
	}
	n := 0
	for _, from := range states {
		for _, to := range states {
			n++
			id := fmt.Sprintf("c%02d", n)
			mustExec(t, conn, `INSERT INTO credentials(credential_id, credential_hash, lifecycle_state, inactive_reason, created_at_ms)
				VALUES (?, randomblob(32), ?, ?, 1);`, id, from, reason(from))
			_, err := conn.Exec(`UPDATE credentials SET lifecycle_state = ?, inactive_reason = ? WHERE credential_id = ?`, to, reason(to), id)
			want := from == to
			for _, ok := range allowed[from] {
				want = want || ok == to
			}
			if (err == nil) != want {
				t.Errorf("%s -> %s: err %v, want allowed=%v", from, to, err, want)
			}
		}
	}

	// inactive_reason goes with inactive, and only with it.
	if _, err := conn.Exec(`INSERT INTO credentials(credential_id, credential_hash, lifecycle_state, created_at_ms) VALUES ('x1', randomblob(32), 'inactive', 1)`); err == nil {
		t.Error("inactive with no reason was allowed")
	}
	if _, err := conn.Exec(`INSERT INTO credentials(credential_id, credential_hash, lifecycle_state, inactive_reason, created_at_ms) VALUES ('x2', randomblob(32), 'active', 'inactivity', 1)`); err == nil {
		t.Error("a reason on an active credential was allowed")
	}

	// A row written without its state time starts its clock at creation.
	mustExec(t, conn, `INSERT INTO credentials(credential_id, credential_hash, created_at_ms) VALUES ('x3', randomblob(32), 77)`)
	var changed int64
	if err := conn.QueryRow(`SELECT state_changed_at_ms FROM credentials WHERE credential_id = 'x3'`).Scan(&changed); err != nil || changed != 77 {
		t.Fatalf("state_changed_at_ms = %d, %v; want created_at_ms (77)", changed, err)
	}
}
