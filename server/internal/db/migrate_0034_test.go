package db_test

import (
	"bytes"
	"context"
	"database/sql"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

// 0034's backfill attributes past events through members' current cards,
// but only to a member who already existed when the event happened.
func TestMigration0034_BackfillsMemberUUID(t *testing.T) {
	conn := emptyMemDB(t)
	ctx := context.Background()
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL);
INSERT INTO schema_migrations VALUES (34, 0);`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("migrate to 0033: %v", err)
	}

	hash := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }
	alice, bob, lost := hash(1), hash(2), hash(3)
	if _, err := conn.Exec(`INSERT INTO modules(module_id, enabled, created_at_ms, updated_at_ms) VALUES ('m1', 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	// bob was enrolled at 1000 with a card that was used before then.
	if _, err := conn.Exec(`INSERT INTO member_access(uuid, credential_hash, status, enabled, provisioning_status, created_at_ms) VALUES
  ('alice', ?, 'active', 1, 'active', 100),
  ('bob',   ?, 'active', 1, 'active', 1000)`, alice, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO access_events(access_event_id, module_id, received_at_ms, credential_hash, decision_granted, decision_reason, decided_at_ms) VALUES
  (1, 'm1', 200,  ?,    1, 'credential_allowed', 200),
  (2, 'm1', 500,  ?,    0, 'credential_not_found', 500),
  (3, 'm1', 1500, ?,    1, 'credential_allowed', 1500),
  (4, 'm1', 1600, ?,    0, 'credential_not_found', 1600),
  (5, 'm1', 1700, NULL, 0, 'invalid_credential_format', 1700)`, alice, bob, bob, lost); err != nil {
		t.Fatal(err)
	}

	if _, err := conn.Exec(`DELETE FROM schema_migrations WHERE version = 34`); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("apply 0034: %v", err)
	}

	want := map[int]string{
		1: "alice", // her card, after she was enrolled
		2: "",      // bob's card, but before bob existed: not pinned on him
		3: "bob",
		4: "", // a card no member holds now (reissued or never enrolled)
		5: "", // no credential at all
	}
	rows, err := conn.Query(`SELECT access_event_id, member_uuid FROM access_events ORDER BY access_event_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var member sql.NullString
		if err := rows.Scan(&id, &member); err != nil {
			t.Fatal(err)
		}
		if member.String != want[id] {
			t.Errorf("event %d: member_uuid = %q, want %q", id, member.String, want[id])
		}
	}

	for _, idx := range []string{"idx_access_events_door", "idx_access_events_member", "idx_access_events_module"} {
		var n int
		if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, idx).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s missing", idx)
		}
	}
}
