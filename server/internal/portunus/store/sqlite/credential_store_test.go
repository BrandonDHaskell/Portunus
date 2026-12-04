package sqlite_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// ── Migration: credentials schema ──────────────────────────────────────────

func TestMigration_CredentialTableExists(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	var name string
	err := conn.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='credentials'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("credentials table not found: %v", err)
	}
}

func TestMigration_CredentialIndexes(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	for _, idx := range []string{"idx_credential_access_state", "idx_credential_access_state_expires"} {
		var name string
		err := conn.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx,
		).Scan(&name)
		if err != nil {
			t.Errorf("expected index %q to exist: %v", idx, err)
		}
	}
}

// ── CreateCredential ──────────────────────────────────────────────────────────────

func TestCredentialStore_CreateCredential_InsertsRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "11111111-1111-4111-8111-111111111111"
	if err := ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}

	var count int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM credentials WHERE credential_id = ?`, uuid).Scan(&count); err != nil {
		t.Fatalf("count credentials: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row, got %d", count)
	}
}

// A new credential starts in created, enabled, with its state clock set. The
// retired status columns keep their defaults.
func TestCredentialStore_CreateCredential_DefaultsCorrect(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "22222222-2222-4222-8222-222222222222"
	if err := ms.CreateCredential(ctx, uuid, "operator-uuid", testHash(uuid), nil, nil); err != nil {
		t.Fatal(err)
	}

	rec, err := ms.GetCredential(ctx, uuid)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != store.CredentialStateCreated || !rec.Enabled || rec.InactiveReason != "" {
		t.Errorf("new credential = state %q enabled %v reason %q, want created, enabled, no reason", rec.State, rec.Enabled, rec.InactiveReason)
	}
	if rec.StateChangedAt.IsZero() || !rec.StateChangedAt.Equal(rec.CreatedAt) {
		t.Errorf("state_changed_at = %v, want the creation time %v", rec.StateChangedAt, rec.CreatedAt)
	}
	if rec.CreatedByUUID != "operator-uuid" || rec.ActivatedAt != nil {
		t.Errorf("created_by %q activated_at %v", rec.CreatedByUUID, rec.ActivatedAt)
	}
}

func TestCredentialStore_CreateCredential_WithExpiry(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "44444444-4444-4444-8444-444444444444"
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = ms.CreateCredential(ctx, uuid, "", testHash(uuid), &exp, nil)

	var expiresMs sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT expires_at_ms FROM credentials WHERE credential_id = ?`, uuid).Scan(&expiresMs); err != nil {
		t.Fatalf("read expires_at_ms: %v", err)
	}
	if !expiresMs.Valid || expiresMs.Int64 != exp.UnixMilli() {
		t.Errorf("unexpected expires_at_ms: %v", expiresMs)
	}
}

// ── GetCredential / GetCredentialByHash ─────────────────────────────────────────

func TestCredentialStore_GetCredential_NotFound(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)

	_, err := ms.GetCredential(context.Background(), "nonexistent-uuid")
	if err != store.ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestCredentialStore_GetCredential_RoundTrip(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "55555555-5555-4555-8555-555555555555"
	_ = ms.CreateCredential(ctx, uuid, "op-uuid", testHash(uuid), nil, nil)

	rec, err := ms.GetCredential(ctx, uuid)
	if err != nil {
		t.Fatalf("GetCredential: %v", err)
	}
	if rec.CredentialID != uuid {
		t.Errorf("UUID mismatch: %q", rec.CredentialID)
	}
	if rec.CreatedByUUID != "op-uuid" {
		t.Errorf("CreatedByUUID mismatch: %q", rec.CreatedByUUID)
	}
}

func TestCredentialStore_GetCredentialByHash_Found(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "66666666-6666-4666-8666-666666666666"
	hash := randomHash(t)
	_ = ms.CreateCredential(ctx, uuid, "", hash, nil, nil)

	rec, err := ms.GetCredentialByHash(ctx, hash)
	if err != nil {
		t.Fatalf("GetCredentialByHash: %v", err)
	}
	if rec.CredentialID != uuid {
		t.Errorf("unexpected UUID: %q", rec.CredentialID)
	}
}

// ── ListCredentials / ListPendingAuthorizations ───────────────────────────────────

func TestCredentialStore_ListCredentials_ReturnsAll(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuids := []string{
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
	}
	for _, id := range uuids {
		_ = ms.CreateCredential(ctx, id, "", testHash(id), nil, nil)
	}

	credentials, err := ms.ListCredentials(ctx)
	if err != nil {
		t.Fatalf("ListCredentials: %v", err)
	}
	if len(credentials) < 2 {
		t.Errorf("expected at least 2 credentials, got %d", len(credentials))
	}
}

// ListCreated lists only the credentials waiting for a door, oldest first.
func TestCredentialStore_ListCreated(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")

	for _, id := range []string{"c-waiting", "c-has-door", "c-archived"} {
		if err := ms.CreateCredential(ctx, id, "", testHash(id), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := as.GrantAuthorization(ctx, "c-has-door", "front", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ArchiveCredential(ctx, "c-archived", "admin-1"); err != nil {
		t.Fatal(err)
	}

	created, err := ms.ListCreated(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].CredentialID != "c-waiting" {
		t.Fatalf("ListCreated = %+v, want only c-waiting", created)
	}
}

// ── Status / Enabled mutations ────────────────────────────────────────────────

func TestCredentialStore_SetEnabled_False(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	_ = ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil)
	_ = ms.SetEnabled(ctx, uuid, false)

	rec, _ := ms.GetCredential(ctx, uuid)
	if rec.Enabled {
		t.Error("expected enabled=false after SetEnabled(false)")
	}
}

// ── AttachCredential ──────────────────────────────────────────────────────────

func TestCredentialStore_CreateCredential_StoresHash(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "11111111-aaaa-4aaa-8aaa-111111111111"
	hash := randomHash(t)
	_ = ms.CreateCredential(ctx, uuid, "", hash, nil, nil)

	rec, _ := ms.GetCredential(ctx, uuid)
	if string(rec.CredentialHash) != string(hash) {
		t.Error("credential_hash not stored correctly")
	}
}

func TestCredentialStore_CreateCredential_DuplicateConflict(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid1 := "22222222-aaaa-4aaa-8aaa-222222222222"
	uuid2 := "33333333-aaaa-4aaa-8aaa-333333333333"
	hash := randomHash(t)

	_ = ms.CreateCredential(ctx, uuid1, "", hash, nil, nil)

	err := ms.CreateCredential(ctx, uuid2, "", hash, nil, nil)
	if err != store.ErrCredentialConflict {
		t.Errorf("expected ErrCredentialConflict, got %v", err)
	}
}

func TestCredentialStore_CreateCredential_InvalidHashLength(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)

	for _, h := range [][]byte{nil, {0x01, 0x02}} {
		if err := ms.CreateCredential(context.Background(), "any-uuid", "", h, nil, nil); err == nil {
			t.Errorf("CreateCredential with a %d-byte hash: got nil error", len(h))
		}
	}
}

// ── UpdateLastAccess ──────────────────────────────────────────────────────────

// A granted scan records the time; the first one by a credential waiting for its
// first scan makes it active, once, and sets activated_at.
func TestCredentialStore_RecordGrantedAccess(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")

	uuid := "55555555-aaaa-4aaa-8aaa-555555555555"
	if err := ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := as.GrantAuthorization(ctx, uuid, "front", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}

	first := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	activated, err := ms.RecordGrantedAccess(ctx, uuid, first)
	if err != nil || !activated {
		t.Fatalf("first scan: activated %v, err %v; want activated", activated, err)
	}
	rec, _ := ms.GetCredential(ctx, uuid)
	if rec.State != store.CredentialStateActive || rec.ActivatedAt == nil || !rec.ActivatedAt.Equal(first) ||
		rec.LastAccessAt == nil || !rec.LastAccessAt.Equal(first) || !rec.StateChangedAt.Equal(first) {
		t.Fatalf("after first scan = %+v", rec)
	}

	second := first.Add(time.Hour)
	if activated, err := ms.RecordGrantedAccess(ctx, uuid, second); err != nil || activated {
		t.Fatalf("second scan: activated %v, err %v; want no state change", activated, err)
	}
	rec, _ = ms.GetCredential(ctx, uuid)
	if !rec.LastAccessAt.Equal(second) || !rec.ActivatedAt.Equal(first) || !rec.StateChangedAt.Equal(first) {
		t.Errorf("after second scan: last %v activated %v changed %v", rec.LastAccessAt, rec.ActivatedAt, rec.StateChangedAt)
	}

	if _, err := ms.RecordGrantedAccess(ctx, "no-such-credential", second); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown credential: %v, want ErrNotFound", err)
	}
}

// ── ArchiveCredential ─────────────────────────────────────────────────────────────

// Archiving moves the credential to archived and revokes its active grants,
// marking them as revoked by archiving so a restore can give them back.
func TestCredentialStore_ArchiveCredential(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")
	seedDoor(t, conn, "lab")

	uuid := "66666666-aaaa-4aaa-8aaa-666666666666"
	if err := ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"front", "lab"} {
		if _, err := as.GrantAuthorization(ctx, uuid, d, "", nil, schedule.Schedule{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := as.RevokeAuthorization(ctx, uuid, "lab", "admin-uuid"); err != nil {
		t.Fatal(err)
	}
	doors, err := ms.ArchiveCredential(ctx, uuid, "admin-uuid")
	if err != nil || len(doors) != 1 || doors[0] != "front" {
		t.Fatalf("ArchiveCredential revoked %v, %v; want [front]", doors, err)
	}

	rec, _ := ms.GetCredential(ctx, uuid)
	if rec.State != store.CredentialStateArchived || rec.ArchivedAt == nil || rec.ArchivedByUUID != "admin-uuid" {
		t.Errorf("after archive = state %q at %v by %q", rec.State, rec.ArchivedAt, rec.ArchivedByUUID)
	}
	grants, _ := as.ListByCredential(ctx, uuid)
	for _, g := range grants {
		want := map[string]store.RevokedReason{"front": store.RevokedReasonCredentialArchived, "lab": store.RevokedReasonAccount}[g.DoorID]
		if g.RevokedAt == nil || g.RevokedReason != want {
			t.Errorf("%s grant revoked at %v for %q, want %q", g.DoorID, g.RevokedAt, g.RevokedReason, want)
		}
	}
}

// ── credential_hash UNIQUE constraint ────────────────────────────────────────

func TestMigration_CredentialHashUniqueConstraint(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	hash := randomHash(t)
	uuid1 := "77777777-aaaa-4aaa-8aaa-777777777777"
	uuid2 := "88888888-aaaa-4aaa-8aaa-888888888888"

	_ = ms.CreateCredential(ctx, uuid1, "", hash, nil, nil)
	_ = ms.CreateCredential(ctx, uuid2, "", testHash(uuid2), nil, nil)

	// Direct SQL to bypass the pre-check: the DB constraint must still fire.
	_, err := conn.ExecContext(ctx,
		`UPDATE credentials SET credential_hash = ? WHERE credential_id = ?`, hash, uuid2)
	if err == nil {
		t.Error("expected UNIQUE constraint violation when assigning same hash to second credential")
	}
}

// ── ApprovePending ────────────────────────────────────────────────────────────

// ── ArchiveStalePending ───────────────────────────────────────────────────────

// setStateChanged back-dates when a credential entered its current state.
func setStateChanged(t *testing.T, conn *sql.DB, uuid string, at time.Time) {
	t.Helper()
	if _, err := conn.Exec(`UPDATE credentials SET state_changed_at_ms = ? WHERE credential_id = ?`, at.UTC().UnixMilli(), uuid); err != nil {
		t.Fatalf("back-date %s: %v", uuid, err)
	}
}

func TestCredentialStore_ArchiveStaleCreated_ArchivesOldRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "stale-001"
	if err := ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	setStateChanged(t, conn, uuid, time.Now().Add(-8*24*time.Hour))

	n, err := ms.ArchiveStaleCreated(ctx, time.Now().UTC(), 7)
	if err != nil || n != 1 {
		t.Fatalf("ArchiveStaleCreated = %d, %v; want 1", n, err)
	}
	rec, _ := ms.GetCredential(ctx, uuid)
	if rec.State != store.CredentialStateArchived || rec.ArchivedAt == nil || rec.ArchivedByUUID != "" {
		t.Errorf("after sweep = state %q at %v by %q; want archived by the system", rec.State, rec.ArchivedAt, rec.ArchivedByUUID)
	}
}

func TestCredentialStore_ArchiveStaleCreated_KeepsYoungRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	uuid := "fresh-001"
	if err := ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	n, err := ms.ArchiveStaleCreated(ctx, time.Now().UTC(), 7)
	if err != nil || n != 0 {
		t.Fatalf("ArchiveStaleCreated = %d, %v; want 0", n, err)
	}
	if rec, _ := ms.GetCredential(ctx, uuid); rec.State != store.CredentialStateCreated {
		t.Errorf("state = %q, want created (untouched)", rec.State)
	}
}

// The worker skips the sweep when the TTL is 0; the store only has to run it
// without error if called.
func TestCredentialStore_ArchiveStaleCreated_ZeroTTL(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	if _, err := ms.ArchiveStaleCreated(context.Background(), time.Now().UTC(), 0); err != nil {
		t.Fatalf("ArchiveStaleCreated(ttl=0): %v", err)
	}
}

// A credential that got a door is no longer waiting, however old.
func TestCredentialStore_ArchiveStaleCreated_SkipsCredentialsWithDoors(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	as := sqlitestore.NewDoorGrantStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")

	uuid := "pending-old-001"
	if err := ms.CreateCredential(ctx, uuid, "", testHash(uuid), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := as.GrantAuthorization(ctx, uuid, "front", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}
	setStateChanged(t, conn, uuid, time.Now().Add(-30*24*time.Hour))

	if n, err := ms.ArchiveStaleCreated(ctx, time.Now().UTC(), 7); err != nil || n != 0 {
		t.Errorf("ArchiveStaleCreated = %d, %v; want 0 (the credential has a door)", n, err)
	}
}

// ── helpers ───────────────────────────────────────────────────────────────────

func randomHash(t *testing.T) []byte {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("randomHash: %v", err)
	}
	return b
}

// An archived credential is finished business: the stale sweep does not touch
// it again.
func TestCredentialStore_ArchivedLeavesStaleSweepAlone(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewCredentialStore(conn, w)
	ctx := context.Background()

	for _, id := range []string{"p-live", "p-archived"} {
		if err := ms.CreateCredential(ctx, id, "", testHash(id), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ms.ArchiveCredential(ctx, "p-archived", "admin-1"); err != nil {
		t.Fatal(err)
	}

	before, _ := ms.GetCredential(ctx, "p-archived")
	n, err := ms.ArchiveStaleCreated(ctx, time.Now().Add(365*24*time.Hour), 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("stale sweep archived %d rows, want 1 (only p-live)", n)
	}
	after, _ := ms.GetCredential(ctx, "p-archived")
	if after.ArchivedByUUID != "admin-1" || !after.ArchivedAt.Equal(*before.ArchivedAt) {
		t.Errorf("sweep rewrote an existing archive: by %q at %v (was %q at %v)", after.ArchivedByUUID, after.ArchivedAt, before.ArchivedByUUID, before.ArchivedAt)
	}
}
