package sqlite_test

import (
	"context"
	"database/sql"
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

// ── cascade delete ────────────────────────────────────────────────────────────

func TestDoorGrantStore_CascadeOnCredentialDelete(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()

	seedDoor(t, conn, "mod-030")
	seedCredential(t, conn, "ma-uuid-030")
	_, _ = as.GrantAuthorization(ctx, "ma-uuid-030", "mod-030", "", nil, schedule.Schedule{})

	_, err := conn.ExecContext(ctx, `DELETE FROM credentials WHERE credential_id = 'ma-uuid-030'`)
	if err != nil {
		t.Fatalf("delete credential: %v", err)
	}

	var count int
	if err := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM door_grants WHERE credential_id = 'ma-uuid-030'`,
	).Scan(&count); err != nil {
		t.Fatalf("count door_grants: %v", err)
	}
	if count != 0 {
		t.Errorf("expected cascade delete of authorizations, got %d rows", count)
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
INSERT OR IGNORE INTO credentials(credential_id, credential_hash, enabled, created_at_ms)
VALUES (?, ?, 1, ?);`, uuid, testHash(uuid), nowMs)
	if err != nil {
		t.Fatalf("seedCredential(%s): %v", uuid, err)
	}
}
