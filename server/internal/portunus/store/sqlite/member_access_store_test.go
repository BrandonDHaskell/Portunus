package sqlite_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// ── Migration: member_access schema ──────────────────────────────────────────

func TestMigration_MemberAccessTableExists(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	var name string
	err := conn.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='table' AND name='member_access'`,
	).Scan(&name)
	if err != nil {
		t.Fatalf("member_access table not found: %v", err)
	}
}

func TestMigration_MemberAccessIndexes(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	for _, idx := range []string{"idx_member_access_state", "idx_member_access_state_expires"} {
		var name string
		err := conn.QueryRowContext(ctx,
			`SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idx,
		).Scan(&name)
		if err != nil {
			t.Errorf("expected index %q to exist: %v", idx, err)
		}
	}
}

// ── CreateMember ──────────────────────────────────────────────────────────────

func TestMemberAccessStore_CreateMember_InsertsRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "11111111-1111-4111-8111-111111111111"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	var count int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM member_access WHERE uuid = ?`, uuid).Scan(&count); err != nil {
		t.Fatalf("count member_access: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row, got %d", count)
	}
}

// A new member starts in created, enabled, with its state clock set. The
// retired status columns keep their defaults.
func TestMemberAccessStore_CreateMember_DefaultsCorrect(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "22222222-2222-4222-8222-222222222222"
	if err := ms.CreateMember(ctx, uuid, "operator-uuid", nil, nil); err != nil {
		t.Fatal(err)
	}

	rec, err := ms.GetMember(ctx, uuid)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != store.MemberStateCreated || !rec.Enabled || rec.InactiveReason != "" {
		t.Errorf("new member = state %q enabled %v reason %q, want created, enabled, no reason", rec.State, rec.Enabled, rec.InactiveReason)
	}
	if rec.StateChangedAt.IsZero() || !rec.StateChangedAt.Equal(rec.CreatedAt) {
		t.Errorf("state_changed_at = %v, want the creation time %v", rec.StateChangedAt, rec.CreatedAt)
	}
	if rec.CreatedByUUID != "operator-uuid" || rec.ActivatedAt != nil {
		t.Errorf("created_by %q activated_at %v", rec.CreatedByUUID, rec.ActivatedAt)
	}
}

func TestMemberAccessStore_CreateMember_WithExpiry(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "44444444-4444-4444-8444-444444444444"
	exp := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = ms.CreateMember(ctx, uuid, "", &exp, nil)

	var expiresMs sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT expires_at_ms FROM member_access WHERE uuid = ?`, uuid).Scan(&expiresMs); err != nil {
		t.Fatalf("read expires_at_ms: %v", err)
	}
	if !expiresMs.Valid || expiresMs.Int64 != exp.UnixMilli() {
		t.Errorf("unexpected expires_at_ms: %v", expiresMs)
	}
}

// ── GetMember / GetMemberByCredential ─────────────────────────────────────────

func TestMemberAccessStore_GetMember_NotFound(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)

	_, err := ms.GetMember(context.Background(), "nonexistent-uuid")
	if err != store.ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestMemberAccessStore_GetMember_RoundTrip(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "55555555-5555-4555-8555-555555555555"
	_ = ms.CreateMember(ctx, uuid, "op-uuid", nil, nil)

	rec, err := ms.GetMember(ctx, uuid)
	if err != nil {
		t.Fatalf("GetMember: %v", err)
	}
	if rec.UUID != uuid {
		t.Errorf("UUID mismatch: %q", rec.UUID)
	}
	if rec.CreatedByUUID != "op-uuid" {
		t.Errorf("CreatedByUUID mismatch: %q", rec.CreatedByUUID)
	}
}

func TestMemberAccessStore_GetMemberByCredential_Found(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "66666666-6666-4666-8666-666666666666"
	hash := randomHash(t)
	_ = ms.CreateMember(ctx, uuid, "", nil, nil)
	_ = ms.AttachCredential(ctx, uuid, hash)

	rec, err := ms.GetMemberByCredential(ctx, hash)
	if err != nil {
		t.Fatalf("GetMemberByCredential: %v", err)
	}
	if rec.UUID != uuid {
		t.Errorf("unexpected UUID: %q", rec.UUID)
	}
}

// ── ListMembers / ListPendingAuthorizations ───────────────────────────────────

func TestMemberAccessStore_ListMembers_ReturnsAll(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuids := []string{
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
	}
	for _, id := range uuids {
		_ = ms.CreateMember(ctx, id, "", nil, nil)
	}

	members, err := ms.ListMembers(ctx)
	if err != nil {
		t.Fatalf("ListMembers: %v", err)
	}
	if len(members) < 2 {
		t.Errorf("expected at least 2 members, got %d", len(members))
	}
}

// ListCreated lists only the members waiting for a door, oldest first.
func TestMemberAccessStore_ListCreated(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	as := sqlitestore.NewDoorAuthorizationStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")

	for _, id := range []string{"c-waiting", "c-has-door", "c-archived"} {
		if err := ms.CreateMember(ctx, id, "", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := as.GrantAuthorization(ctx, "c-has-door", "front", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ArchiveMember(ctx, "c-archived", "admin-1", false); err != nil {
		t.Fatal(err)
	}

	created, err := ms.ListCreated(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].UUID != "c-waiting" {
		t.Fatalf("ListCreated = %+v, want only c-waiting", created)
	}
}

// ── Status / Enabled mutations ────────────────────────────────────────────────

// The status and provisioning_status columns are retired (migration 0038):
// the database refuses any write that would give them meaning again.
func TestMemberAccessStore_OldStatusColumnsAreRetired(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	for name, q := range map[string]string{
		"status":              `UPDATE member_access SET status = 'expired' WHERE uuid = ?`,
		"provisioning_status": `UPDATE member_access SET provisioning_status = 'pending_authorization' WHERE uuid = ?`,
	} {
		if _, err := conn.ExecContext(ctx, q, uuid); err == nil || !strings.Contains(err.Error(), "retired") {
			t.Errorf("writing %s: %v, want the retired-column trigger", name, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO member_access(uuid, status, created_at_ms) VALUES ('x', 'expired', 0)`); err == nil {
		t.Error("inserting a member with a non-default status should be refused")
	}
}

func TestMemberAccessStore_SetEnabled_False(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "ffffffff-ffff-4fff-8fff-ffffffffffff"
	_ = ms.CreateMember(ctx, uuid, "", nil, nil)
	_ = ms.SetEnabled(ctx, uuid, false)

	rec, _ := ms.GetMember(ctx, uuid)
	if rec.Enabled {
		t.Error("expected enabled=false after SetEnabled(false)")
	}
}

// ── AttachCredential ──────────────────────────────────────────────────────────

func TestMemberAccessStore_AttachCredential_Success(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "11111111-aaaa-4aaa-8aaa-111111111111"
	hash := randomHash(t)
	_ = ms.CreateMember(ctx, uuid, "", nil, nil)

	if err := ms.AttachCredential(ctx, uuid, hash); err != nil {
		t.Fatalf("AttachCredential: %v", err)
	}

	rec, _ := ms.GetMember(ctx, uuid)
	if string(rec.CredentialHash) != string(hash) {
		t.Error("credential_hash not stored correctly")
	}
}

func TestMemberAccessStore_AttachCredential_DuplicateConflict(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid1 := "22222222-aaaa-4aaa-8aaa-222222222222"
	uuid2 := "33333333-aaaa-4aaa-8aaa-333333333333"
	hash := randomHash(t)

	_ = ms.CreateMember(ctx, uuid1, "", nil, nil)
	_ = ms.CreateMember(ctx, uuid2, "", nil, nil)
	_ = ms.AttachCredential(ctx, uuid1, hash)

	err := ms.AttachCredential(ctx, uuid2, hash)
	if err != store.ErrMemberCredentialConflict {
		t.Errorf("expected ErrMemberCredentialConflict, got %v", err)
	}
}

func TestMemberAccessStore_AttachCredential_InvalidHashLength(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)

	err := ms.AttachCredential(context.Background(), "any-uuid", []byte{0x01, 0x02})
	if err == nil {
		t.Error("expected error for short hash, got nil")
	}
}

// ── UpdateLastAccess ──────────────────────────────────────────────────────────

// A granted scan records the time; the first one by a member waiting for its
// first scan makes it active, once, and sets activated_at.
func TestMemberAccessStore_RecordGrantedAccess(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	as := sqlitestore.NewDoorAuthorizationStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")

	uuid := "55555555-aaaa-4aaa-8aaa-555555555555"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := as.GrantAuthorization(ctx, uuid, "front", "", nil); err != nil {
		t.Fatal(err)
	}

	first := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	activated, err := ms.RecordGrantedAccess(ctx, uuid, first)
	if err != nil || !activated {
		t.Fatalf("first scan: activated %v, err %v; want activated", activated, err)
	}
	rec, _ := ms.GetMember(ctx, uuid)
	if rec.State != store.MemberStateActive || rec.ActivatedAt == nil || !rec.ActivatedAt.Equal(first) ||
		rec.LastAccessAt == nil || !rec.LastAccessAt.Equal(first) || !rec.StateChangedAt.Equal(first) {
		t.Fatalf("after first scan = %+v", rec)
	}

	second := first.Add(time.Hour)
	if activated, err := ms.RecordGrantedAccess(ctx, uuid, second); err != nil || activated {
		t.Fatalf("second scan: activated %v, err %v; want no state change", activated, err)
	}
	rec, _ = ms.GetMember(ctx, uuid)
	if !rec.LastAccessAt.Equal(second) || !rec.ActivatedAt.Equal(first) || !rec.StateChangedAt.Equal(first) {
		t.Errorf("after second scan: last %v activated %v changed %v", rec.LastAccessAt, rec.ActivatedAt, rec.StateChangedAt)
	}

	if _, err := ms.RecordGrantedAccess(ctx, "no-such-member", second); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown member: %v, want ErrNotFound", err)
	}
}

// ── ArchiveMember ─────────────────────────────────────────────────────────────

// Archiving moves the member to archived and revokes its active grants,
// marking them as revoked by archiving so a restore can give them back.
func TestMemberAccessStore_ArchiveMember(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	as := sqlitestore.NewDoorAuthorizationStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")
	seedDoor(t, conn, "lab")

	uuid := "66666666-aaaa-4aaa-8aaa-666666666666"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"front", "lab"} {
		if _, err := as.GrantAuthorization(ctx, uuid, d, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := as.RevokeAuthorization(ctx, uuid, "lab", "admin-uuid"); err != nil {
		t.Fatal(err)
	}
	doors, err := ms.ArchiveMember(ctx, uuid, "admin-uuid", false)
	if err != nil || len(doors) != 1 || doors[0] != "front" {
		t.Fatalf("ArchiveMember revoked %v, %v; want [front]", doors, err)
	}

	rec, _ := ms.GetMember(ctx, uuid)
	if rec.State != store.MemberStateArchived || rec.ArchivedAt == nil || rec.ArchivedByUUID != "admin-uuid" {
		t.Errorf("after archive = state %q at %v by %q", rec.State, rec.ArchivedAt, rec.ArchivedByUUID)
	}
	grants, _ := as.ListByMember(ctx, uuid)
	for _, g := range grants {
		want := map[string]store.RevokedReason{"front": store.RevokedReasonMemberArchived, "lab": store.RevokedReasonAccount}[g.DoorID]
		if g.RevokedAt == nil || g.RevokedReason != want {
			t.Errorf("%s grant revoked at %v for %q, want %q", g.DoorID, g.RevokedAt, g.RevokedReason, want)
		}
	}
}

// ── credential_hash UNIQUE constraint ────────────────────────────────────────

func TestMigration_CredentialHashUniqueConstraint(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	hash := randomHash(t)
	uuid1 := "77777777-aaaa-4aaa-8aaa-777777777777"
	uuid2 := "88888888-aaaa-4aaa-8aaa-888888888888"

	_ = ms.CreateMember(ctx, uuid1, "", nil, nil)
	_ = ms.CreateMember(ctx, uuid2, "", nil, nil)
	_ = ms.AttachCredential(ctx, uuid1, hash)

	// Direct SQL to bypass the pre-check: the DB constraint must still fire.
	_, err := conn.ExecContext(ctx,
		`UPDATE member_access SET credential_hash = ? WHERE uuid = ?`, hash, uuid2)
	if err == nil {
		t.Error("expected UNIQUE constraint violation when assigning same hash to second member")
	}
}

// ── ApprovePending ────────────────────────────────────────────────────────────

// ── ArchiveStalePending ───────────────────────────────────────────────────────

// setStateChanged back-dates when a member entered its current state.
func setStateChanged(t *testing.T, conn *sql.DB, uuid string, at time.Time) {
	t.Helper()
	if _, err := conn.Exec(`UPDATE member_access SET state_changed_at_ms = ? WHERE uuid = ?`, at.UTC().UnixMilli(), uuid); err != nil {
		t.Fatalf("back-date %s: %v", uuid, err)
	}
}

func TestMemberAccessStore_ArchiveStaleCreated_ArchivesOldRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "stale-001"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	setStateChanged(t, conn, uuid, time.Now().Add(-8*24*time.Hour))

	n, err := ms.ArchiveStaleCreated(ctx, time.Now().UTC(), 7)
	if err != nil || n != 1 {
		t.Fatalf("ArchiveStaleCreated = %d, %v; want 1", n, err)
	}
	rec, _ := ms.GetMember(ctx, uuid)
	if rec.State != store.MemberStateArchived || rec.ArchivedAt == nil || rec.ArchivedByUUID != "" {
		t.Errorf("after sweep = state %q at %v by %q; want archived by the system", rec.State, rec.ArchivedAt, rec.ArchivedByUUID)
	}
}

func TestMemberAccessStore_ArchiveStaleCreated_KeepsYoungRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	uuid := "fresh-001"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	n, err := ms.ArchiveStaleCreated(ctx, time.Now().UTC(), 7)
	if err != nil || n != 0 {
		t.Fatalf("ArchiveStaleCreated = %d, %v; want 0", n, err)
	}
	if rec, _ := ms.GetMember(ctx, uuid); rec.State != store.MemberStateCreated {
		t.Errorf("state = %q, want created (untouched)", rec.State)
	}
}

// The worker skips the sweep when the TTL is 0; the store only has to run it
// without error if called.
func TestMemberAccessStore_ArchiveStaleCreated_ZeroTTL(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	if _, err := ms.ArchiveStaleCreated(context.Background(), time.Now().UTC(), 0); err != nil {
		t.Fatalf("ArchiveStaleCreated(ttl=0): %v", err)
	}
}

// A member that got a door is no longer waiting, however old.
func TestMemberAccessStore_ArchiveStaleCreated_SkipsMembersWithDoors(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	as := sqlitestore.NewDoorAuthorizationStore(conn, w)
	ctx := context.Background()
	seedDoor(t, conn, "front")

	uuid := "pending-old-001"
	if err := ms.CreateMember(ctx, uuid, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := as.GrantAuthorization(ctx, uuid, "front", "", nil); err != nil {
		t.Fatal(err)
	}
	setStateChanged(t, conn, uuid, time.Now().Add(-30*24*time.Hour))

	if n, err := ms.ArchiveStaleCreated(ctx, time.Now().UTC(), 7); err != nil || n != 0 {
		t.Errorf("ArchiveStaleCreated = %d, %v; want 0 (the member has a door)", n, err)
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

// An archived member is finished business: the stale sweep does not touch
// it again.
func TestMemberAccessStore_ArchivedLeavesStaleSweepAlone(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	ctx := context.Background()

	for _, id := range []string{"p-live", "p-archived"} {
		if err := ms.CreateMember(ctx, id, "", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ms.ArchiveMember(ctx, "p-archived", "admin-1", false); err != nil {
		t.Fatal(err)
	}

	before, _ := ms.GetMember(ctx, "p-archived")
	n, err := ms.ArchiveStaleCreated(ctx, time.Now().Add(365*24*time.Hour), 1)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("stale sweep archived %d rows, want 1 (only p-live)", n)
	}
	after, _ := ms.GetMember(ctx, "p-archived")
	if after.ArchivedByUUID != "admin-1" || !after.ArchivedAt.Equal(*before.ArchivedAt) {
		t.Errorf("sweep rewrote an existing archive: by %q at %v (was %q at %v)", after.ArchivedByUUID, after.ArchivedAt, before.ArchivedByUUID, before.ArchivedAt)
	}
}

func TestMemberAccessStore_Label(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	ms := sqlitestore.NewMemberAccessStore(conn, w)
	const id = "eeeeeeee-0000-4000-8000-00000000000a"
	if err := ms.CreateMember(ctx, id, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	label := func() string {
		t.Helper()
		rec, err := ms.GetMember(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Label
	}
	if got := label(); got != "" {
		t.Errorf("new member label = %q, want none", got)
	}
	if err := ms.SetMemberLabel(ctx, id, "Ada Lovelace"); err != nil || label() != "Ada Lovelace" {
		t.Errorf("set: err %v, label %q", err, label())
	}
	var isNull bool
	if err := ms.SetMemberLabel(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT label IS NULL FROM member_access WHERE uuid = ?`, id).Scan(&isNull); err != nil || !isNull {
		t.Errorf("clearing should store NULL, got null=%v err=%v", isNull, err)
	}
	if err := ms.SetMemberLabel(ctx, "no-such-member", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown member: %v, want ErrNotFound", err)
	}
	// The schema backs up the service's length limit.
	if _, err := conn.Exec(`UPDATE member_access SET label = ? WHERE uuid = ?`, strings.Repeat("x", 101), id); err == nil {
		t.Error("a 101-character label passed the CHECK constraint")
	}

	// Archiving keeps the label unless asked to clear it.
	if err := ms.SetMemberLabel(ctx, id, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ArchiveMember(ctx, id, "admin-1", false); err != nil || label() != "Ada Lovelace" {
		t.Errorf("archive without clearing: err %v, label %q", err, label())
	}
	const id2 = "eeeeeeee-0000-4000-8000-00000000000b"
	if err := ms.CreateMember(ctx, id2, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := ms.SetMemberLabel(ctx, id2, "Grace Hopper"); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ArchiveMember(ctx, id2, "admin-1", true); err != nil {
		t.Fatal(err)
	}
	rec, _ := ms.GetMember(ctx, id2)
	if rec.Label != "" || rec.State != store.MemberStateArchived {
		t.Errorf("archive with clearing: state %s, label %q", rec.State, rec.Label)
	}
}
