package sqlite_test

import (
	"context"
	"strings"
	"testing"
	"time"

	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// The table holds a hash of each session token, never the token: a copy of
// the database yields no live session (DB-SEC-01). Lookups by the token still
// work, and deleting by it removes the row.
func TestSessionStore_StoresTokenHash(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	users := sqlitestore.NewAdminUserStore(conn, w)
	ss := sqlitestore.NewSessionStore(conn, w)
	ctx := context.Background()
	if err := users.CreateAdminUser(ctx, "u1", "alice", "hash", "admin"); err != nil {
		t.Fatal(err)
	}
	const token = "4f1c2a9e8d7b6a5f4e3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a19"
	if err := ss.CreateSession(ctx, token, "u1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := conn.QueryRow(`SELECT session_id FROM sessions`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, token) || len(stored) != 64 {
		t.Fatalf("stored session_id = %q, want the token's SHA-256", stored)
	}
	got, err := ss.GetSession(ctx, token)
	if err != nil || got.AdminUUID != "u1" || got.SessionID != token {
		t.Fatalf("GetSession = %+v, %v", got, err)
	}
	if _, err := ss.GetSession(ctx, stored); err == nil {
		t.Fatal("the stored hash works as a session token")
	}
	if err := ss.DeleteSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d sessions left after delete, err %v", n, err)
	}
}
