package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// ── Migration: door_grants schema ───────────────────────────────────

func TestMigration_DoorGrantsTableExists(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	var name string
	err := conn.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='door_grants'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("door_grants table not found: %v", err)
	}
}

func TestMigration_DoorGrantsIndexes(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	for _, idx := range []string{
		"uidx_door_grant_active_grant",
		"idx_door_grant_active",
		"idx_door_grant_expires",
	} {
		var n string
		err := conn.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx,
		).Scan(&n)
		if err != nil {
			t.Errorf("expected index %q to exist: %v", idx, err)
		}
	}
}

func TestMigration_DoorGrantUniqueCredentialDoor(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().UnixMilli()
	seedDoor(t, conn, "mod-001")
	seedCredential(t, conn, "ma-uuid-001")

	_, err := conn.ExecContext(ctx, `
INSERT INTO door_grants(credential_id, door_id, granted_at_ms)
VALUES ('ma-uuid-001', 'mod-001', ?)`, now)
	if err != nil {
		t.Fatalf("first insert: %v", err)
	}
	_, err = conn.ExecContext(ctx, `
INSERT INTO door_grants(credential_id, door_id, granted_at_ms)
VALUES ('ma-uuid-001', 'mod-001', ?)`, now)
	if err == nil {
		t.Error("expected UNIQUE constraint violation on duplicate (credential_id, door_id)")
	}
}

// ── GrantAuthorization ────────────────────────────────────────────────────────

func TestDoorGrantStore_Grant_InsertsRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-002")
	seedCredential(t, conn, "ma-uuid-002")

	if _, err := as.GrantAuthorization(ctx, "ma-uuid-002", "mod-002", "admin-uuid", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}

	var count int
	if err := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM door_grants WHERE credential_id='ma-uuid-002' AND door_id='mod-002'`,
	).Scan(&count); err != nil {
		t.Fatalf("count door_grants: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row, got %d", count)
	}
}

func TestDoorGrantStore_Grant_DuplicateConflict(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-003")
	seedCredential(t, conn, "ma-uuid-003")

	_, _ = as.GrantAuthorization(ctx, "ma-uuid-003", "mod-003", "", nil, schedule.Schedule{})
	_, err := as.GrantAuthorization(ctx, "ma-uuid-003", "mod-003", "", nil, schedule.Schedule{})
	if err != store.ErrAuthorizationAlreadyExists {
		t.Errorf("expected ErrAuthorizationAlreadyExists, got %v", err)
	}
}

func TestDoorGrantStore_Grant_AllowsAfterRevoke(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-004")
	seedCredential(t, conn, "ma-uuid-004")

	_, _ = as.GrantAuthorization(ctx, "ma-uuid-004", "mod-004", "", nil, schedule.Schedule{})
	_, _ = as.RevokeAuthorization(ctx, "ma-uuid-004", "mod-004", "admin")
	// Re-granting after revoke should succeed (inserts a new row).
	if _, err := as.GrantAuthorization(ctx, "ma-uuid-004", "mod-004", "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("re-grant after revoke: %v", err)
	}
}

func TestDoorGrantStore_Grant_WithExpiry(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-005")
	seedCredential(t, conn, "ma-uuid-005")

	exp := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	_, _ = as.GrantAuthorization(ctx, "ma-uuid-005", "mod-005", "", &exp, schedule.Schedule{})

	rec, err := as.GetAuthorization(ctx, "ma-uuid-005", "mod-005")
	if err != nil {
		t.Fatalf("GetAuthorization: %v", err)
	}
	if rec.ExpiresAt == nil || !rec.ExpiresAt.Equal(exp) {
		t.Errorf("unexpected ExpiresAt: %v", rec.ExpiresAt)
	}
}

// ── RevokeAuthorization ───────────────────────────────────────────────────────

func TestDoorGrantStore_Revoke_SetsTimestamp(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-007")
	seedCredential(t, conn, "ma-uuid-007")

	_, _ = as.GrantAuthorization(ctx, "ma-uuid-007", "mod-007", "", nil, schedule.Schedule{})
	if _, err := as.RevokeAuthorization(ctx, "ma-uuid-007", "mod-007", "admin-uuid"); err != nil {
		t.Fatalf("RevokeAuthorization: %v", err)
	}

	rec, _ := as.GetAuthorization(ctx, "ma-uuid-007", "mod-007")
	if rec.RevokedAt == nil {
		t.Error("expected revoked_at_ms to be set")
	}
	if rec.RevokedByUUID != "admin-uuid" {
		t.Errorf("unexpected revoked_by_uuid: %q", rec.RevokedByUUID)
	}
}

func TestDoorGrantStore_Revoke_NotFound(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)

	_, err := as.RevokeAuthorization(context.Background(), "ghost", "ghost-mod", "")
	if err != store.ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// ── GetAuthorization ──────────────────────────────────────────────────────────

func TestDoorGrantStore_GetAuthorization_NotFound(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)

	_, err := as.GetAuthorization(context.Background(), "nobody", "nomod")
	if err != store.ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// ── ListByCredential / ListByDoor ───────────────────────────────────────────────

func TestDoorGrantStore_ListByCredential(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-010")
	seedDoor(t, conn, "mod-011")
	seedCredential(t, conn, "ma-uuid-010")

	_, _ = as.GrantAuthorization(ctx, "ma-uuid-010", "mod-010", "", nil, schedule.Schedule{})
	_, _ = as.GrantAuthorization(ctx, "ma-uuid-010", "mod-011", "", nil, schedule.Schedule{})

	list, err := as.ListByCredential(ctx, "ma-uuid-010")
	if err != nil {
		t.Fatalf("ListByCredential: %v", err)
	}
	if len(list) != 2 {
		t.Errorf("expected 2 authorizations, got %d", len(list))
	}
}

func TestDoorGrantStore_ListByDoor(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-020")
	seedCredential(t, conn, "ma-uuid-020")
	seedCredential(t, conn, "ma-uuid-021")

	_, _ = as.GrantAuthorization(ctx, "ma-uuid-020", "mod-020", "", nil, schedule.Schedule{})
	_, _ = as.GrantAuthorization(ctx, "ma-uuid-021", "mod-020", "", nil, schedule.Schedule{})

	list, err := as.ListByDoor(ctx, "mod-020")
	if err != nil {
		t.Fatalf("ListByDoor: %v", err)
	}
	if len(list) != 2 {
		t.Errorf("expected 2 authorizations, got %d", len(list))
	}
}

// ── nothing is deleted ─────────────────────────────────────────────────────────

// Nothing is deleted (DB-INT-03): the database refuses to delete a
// credential, a grant or an account, so a credential's grants and history
// cannot be cascaded away, and a revoked grant cannot be un-revoked.
func TestDoorGrantStore_DeletesAndUnrevokeRefused(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-030")
	seedCredential(t, conn, "ma-uuid-030")
	if _, err := as.GrantAuthorization(ctx, "ma-uuid-030", "mod-030", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO admin_users(uuid, username, password_hash, created_at_ms, updated_at_ms) VALUES ('acct-1', 'someone', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DELETE FROM credentials WHERE credential_id = 'ma-uuid-030'`,
		`DELETE FROM door_grants WHERE credential_id = 'ma-uuid-030'`,
		`DELETE FROM admin_users WHERE uuid = 'acct-1'`,
	} {
		if _, err := conn.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: allowed", q)
		}
	}
	var count int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM door_grants WHERE credential_id = 'ma-uuid-030'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("grants after refused deletes = %d, %v; want 1", count, err)
	}

	if _, err := as.RevokeAuthorization(ctx, "ma-uuid-030", "mod-030", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE door_grants SET revoked_at_ms = NULL WHERE credential_id = 'ma-uuid-030'`); err == nil {
		t.Error("un-revoking a grant was allowed")
	}
}

// ── helpers ───────────────────────────────────────────────────────────────────

// seedDoor inserts a door row to satisfy FK constraints on door_grants.
func seedDoor(t *testing.T, conn *sql.DB, doorID string) {
	t.Helper()
	nowMs := time.Now().UTC().UnixMilli()
	_, err := conn.ExecContext(context.Background(), `
INSERT OR IGNORE INTO doors(door_id, name, created_at_ms, updated_at_ms)
VALUES (?, ?, ?, ?);`, doorID, doorID, nowMs, nowMs)
	if err != nil {
		t.Fatalf("seedDoor(%s): %v", doorID, err)
	}
}

// seedCredential inserts a bare credentials row to satisfy FK constraints on
// door_grants.
func seedCredential(t *testing.T, conn *sql.DB, uuid string) {
	t.Helper()
	nowMs := time.Now().UTC().UnixMilli()
	_, err := conn.ExecContext(context.Background(), `
INSERT OR IGNORE INTO credentials(credential_id, credential_hash, created_at_ms)
VALUES (?, ?, ?);`, uuid, testHash(uuid), nowMs)
	if err != nil {
		t.Fatalf("seedCredential(%s): %v", uuid, err)
	}
}

// The grant's own write refuses a retired door and a credential that must be
// reactivated or restored first, whatever the caller checked before it
// (DB-INT-04).
func TestDoorGrantStore_Grant_RechecksInsideTheWrite(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "open-door")
	seedDoor(t, conn, "old-door")
	if _, err := conn.Exec(`UPDATE doors SET retired_at_ms = 1 WHERE door_id = 'old-door'`); err != nil {
		t.Fatal(err)
	}
	seedCredential(t, conn, "c-live")
	seedCredential(t, conn, "c-gone")
	if _, err := conn.Exec(`UPDATE credentials SET lifecycle_state = 'archived', archived_at_ms = 1 WHERE credential_id = 'c-gone'`); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		cred, door string
		want       error
	}{
		{"c-live", "old-door", store.ErrDoorRetired},
		{"c-gone", "open-door", store.ErrGrantCredentialArchived},
	} {
		if _, err := as.GrantAuthorization(ctx, tc.cred, tc.door, "", nil, schedule.Schedule{}); !errors.Is(err, tc.want) {
			t.Errorf("grant %s on %s = %v, want %v", tc.cred, tc.door, err, tc.want)
		}
	}
	if _, err := as.GrantAuthorization(ctx, "c-live", "open-door", "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("grant on a door in service: %v", err)
	}
}
