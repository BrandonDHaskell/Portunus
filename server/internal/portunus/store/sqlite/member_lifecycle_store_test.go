package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

type lifecycleFixture struct {
	conn *sql.DB
	ms   *sqlitestore.MemberAccessStore
	as   *sqlitestore.DoorAuthorizationStore
}

func newLifecycleFixture(t *testing.T) lifecycleFixture {
	t.Helper()
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	seedDoor(t, conn, "front")
	seedDoor(t, conn, "lab")
	return lifecycleFixture{conn: conn, ms: sqlitestore.NewMemberAccessStore(conn, w), as: sqlitestore.NewDoorAuthorizationStore(conn, w)}
}

// member creates a member and, with doors, grants them; state then is
// pending_permission_assignment.
func (f lifecycleFixture) member(t *testing.T, id string, doors ...string) {
	t.Helper()
	ctx := context.Background()
	if err := f.ms.CreateMember(ctx, id, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range doors {
		if _, err := f.as.GrantAuthorization(ctx, id, d, "", nil); err != nil {
			t.Fatal(err)
		}
	}
}

func (f lifecycleFixture) state(t *testing.T, id string) (store.MemberState, store.InactiveReason) {
	t.Helper()
	rec, err := f.ms.GetMember(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.State, rec.InactiveReason
}

// The first grant moves created to pending_permission_assignment; a second
// grant changes nothing; revoking one of two doors keeps the member pending;
// revoking the last moves it back to created.
func TestLifecycle_GrantAndRevokeMoveState(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	f.member(t, "m1")

	if promoted, err := f.as.GrantAuthorization(ctx, "m1", "front", "", nil); err != nil || !promoted {
		t.Fatalf("first grant: promoted %v, %v", promoted, err)
	}
	if st, _ := f.state(t, "m1"); st != store.MemberStatePendingPermission {
		t.Fatalf("after first grant: %s", st)
	}
	if promoted, err := f.as.GrantAuthorization(ctx, "m1", "lab", "", nil); err != nil || promoted {
		t.Fatalf("second grant: promoted %v, %v; want no state change", promoted, err)
	}
	if demoted, err := f.as.RevokeAuthorization(ctx, "m1", "lab", "adm"); err != nil || demoted {
		t.Fatalf("revoke one of two: demoted %v, %v", demoted, err)
	}
	if demoted, err := f.as.RevokeAuthorization(ctx, "m1", "front", "adm"); err != nil || !demoted {
		t.Fatalf("revoke last: demoted %v, %v", demoted, err)
	}
	if st, _ := f.state(t, "m1"); st != store.MemberStateCreated {
		t.Errorf("after last revoke: %s, want created", st)
	}
	grants, _ := f.as.ListByMember(ctx, "m1")
	for _, g := range grants {
		if g.RevokedReason != store.RevokedReasonAccount {
			t.Errorf("%s revoked for %q, want account", g.DoorID, g.RevokedReason)
		}
	}
}

// An active member that loses every door stays active: it has scanned, and
// is simply denied at doors it no longer holds.
func TestLifecycle_RevokingActiveMembersLastDoorKeepsItActive(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	f.member(t, "m1", "front")
	if _, err := f.ms.RecordGrantedAccess(ctx, "m1", time.Now()); err != nil {
		t.Fatal(err)
	}
	if demoted, err := f.as.RevokeAuthorization(ctx, "m1", "front", "adm"); err != nil || demoted {
		t.Fatalf("revoke: demoted %v, %v", demoted, err)
	}
	if st, _ := f.state(t, "m1"); st != store.MemberStateActive {
		t.Errorf("state %s, want active", st)
	}
}

// Hard expiry and inactivity move active and pending members to inactive
// with the reason; members in other states, or within their limits, stay.
func TestLifecycle_InactivationSweeps(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)
	days := 10

	// hard expiry
	f.member(t, "h-active", "front")
	f.member(t, "h-pending", "front")
	f.member(t, "h-created")
	f.member(t, "h-future", "front")
	if _, err := f.ms.RecordGrantedAccess(ctx, "h-active", now); err != nil {
		t.Fatal(err)
	}
	for id, exp := range map[string]time.Time{"h-active": past, "h-pending": past, "h-created": past, "h-future": future} {
		if err := f.ms.UpdateMemberPolicy(ctx, id, &exp, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.ms.InactivateByHardDeadline(ctx, now)
	if err != nil || !slices.Equal(got, []string{"h-active", "h-pending"}) {
		t.Fatalf("InactivateByHardDeadline = %v, %v", got, err)
	}
	if st, r := f.state(t, "h-active"); st != store.MemberStateInactive || r != store.InactiveReasonHardExpiry {
		t.Errorf("h-active = %s %s", st, r)
	}
	if st, _ := f.state(t, "h-created"); st != store.MemberStateCreated {
		t.Errorf("a created member has no doors to lose: %s", st)
	}

	// inactivity: counted from the later of the last scan and entering the state
	f.member(t, "i-old-scan", "front")
	f.member(t, "i-recent-state", "front")
	f.member(t, "i-recent-scan", "front")
	f.member(t, "i-no-limit", "lab")
	for _, id := range []string{"i-old-scan", "i-recent-state", "i-recent-scan"} {
		if err := f.ms.UpdateMemberPolicy(ctx, id, nil, &days); err != nil {
			t.Fatal(err)
		}
	}
	old := now.Add(-20 * 24 * time.Hour)
	if _, err := f.ms.RecordGrantedAccess(ctx, "i-old-scan", old); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ms.RecordGrantedAccess(ctx, "i-recent-scan", old); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ms.RecordGrantedAccess(ctx, "i-recent-scan", now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Scanned long ago, but reactivated (entered its state) yesterday.
	if _, err := f.conn.Exec(`UPDATE member_access SET last_access_at_ms = ?, state_changed_at_ms = ? WHERE uuid = 'i-recent-state'`,
		old.UnixMilli(), now.Add(-24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	setStateChanged(t, f.conn, "i-no-limit", old)
	got, err = f.ms.InactivateByInactivity(ctx, now)
	if err != nil || !slices.Equal(got, []string{"i-old-scan"}) {
		t.Fatalf("InactivateByInactivity = %v, %v; want [i-old-scan]", got, err)
	}
	if st, r := f.state(t, "i-old-scan"); st != store.MemberStateInactive || r != store.InactiveReasonInactivity {
		t.Errorf("i-old-scan = %s %s", st, r)
	}
}

// Members inactive past the threshold are archived and their grants revoked
// as member_archived; a member inactive for less time is kept.
func TestLifecycle_ArchiveInactive(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	f.member(t, "a-old", "front", "lab")
	f.member(t, "a-new", "front")
	for _, id := range []string{"a-old", "a-new"} {
		if err := f.ms.UpdateMemberPolicy(ctx, id, &past, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.ms.InactivateByHardDeadline(ctx, now); err != nil {
		t.Fatal(err)
	}
	setStateChanged(t, f.conn, "a-old", now.Add(-8*24*time.Hour))

	got, err := f.ms.ArchiveInactive(ctx, now, 7)
	if err != nil || !slices.Equal(got, []string{"a-old"}) {
		t.Fatalf("ArchiveInactive = %v, %v; want [a-old]", got, err)
	}
	if st, r := f.state(t, "a-old"); st != store.MemberStateArchived || r != "" {
		t.Errorf("a-old = %s %q, want archived with no inactive reason", st, r)
	}
	if st, _ := f.state(t, "a-new"); st != store.MemberStateInactive {
		t.Errorf("a-new = %s, want inactive", st)
	}
	grants, _ := f.as.ListByMember(ctx, "a-old")
	if len(grants) != 2 {
		t.Fatalf("grants = %d, want 2 kept", len(grants))
	}
	for _, g := range grants {
		if g.RevokedAt == nil || g.RevokedReason != store.RevokedReasonMemberArchived || g.RevokedByUUID != "" {
			t.Errorf("%s: revoked %v reason %q by %q", g.DoorID, g.RevokedAt, g.RevokedReason, g.RevokedByUUID)
		}
	}
	// An inactive member keeps its grants until it is archived.
	if grants, _ := f.as.ListByMember(ctx, "a-new"); grants[0].RevokedAt != nil {
		t.Error("an inactive member's grant was revoked before archiving")
	}
}

// inactivate makes a member inactive by a hard expiry an hour ago.
func (f lifecycleFixture) inactivate(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	if err := f.ms.UpdateMemberPolicy(ctx, id, &past, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := f.ms.InactivateByHardDeadline(ctx, time.Now()); err != nil || !slices.Contains(got, id) {
		t.Fatalf("inactivate %s: %v, %v", id, got, err)
	}
}

// Reactivating moves an inactive member back to pending with its grants,
// clears the reason, restarts the clock and, when asked, sets or clears the
// expiry in the same write. Any other state is refused.
func TestLifecycle_ReactivateMember(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	f.member(t, "r1", "front")
	f.inactivate(t, "r1")
	setStateChanged(t, f.conn, "r1", time.Now().Add(-48*time.Hour))

	future := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Millisecond)
	if err := f.ms.ReactivateMember(ctx, "r1", &future, true); err != nil {
		t.Fatalf("ReactivateMember: %v", err)
	}
	rec, _ := f.ms.GetMember(ctx, "r1")
	if rec.State != store.MemberStatePendingPermission || rec.InactiveReason != "" ||
		rec.ExpiresAt == nil || !rec.ExpiresAt.Equal(future) || time.Since(rec.StateChangedAt) > time.Minute {
		t.Fatalf("after reactivate = %+v", rec)
	}
	if _, ok, _ := f.as.HasActiveAuthorization(ctx, "r1", "front"); !ok {
		t.Error("the member's door grant did not survive inactivity")
	}

	// Without setExpiry the expiry is left as it is; with setExpiry and nil it is cleared.
	f.member(t, "r2", "front")
	f.inactivate(t, "r2")
	if err := f.ms.ReactivateMember(ctx, "r2", nil, false); err != nil {
		t.Fatal(err)
	}
	if rec, _ := f.ms.GetMember(ctx, "r2"); rec.ExpiresAt == nil {
		t.Error("reactivating without setExpiry cleared the expiry")
	}
	f.member(t, "r3", "front")
	f.inactivate(t, "r3")
	if err := f.ms.ReactivateMember(ctx, "r3", nil, true); err != nil {
		t.Fatal(err)
	}
	if rec, _ := f.ms.GetMember(ctx, "r3"); rec.ExpiresAt != nil {
		t.Error("reactivating with setExpiry and no date did not clear the expiry")
	}

	if err := f.ms.ReactivateMember(ctx, "r1", nil, false); !errors.Is(err, store.ErrMemberNotInactive) {
		t.Errorf("reactivating a pending member: %v, want ErrMemberNotInactive", err)
	}
	if err := f.ms.ReactivateMember(ctx, "nobody", nil, false); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown member: %v, want ErrNotFound", err)
	}
}

// Restoring gives back, as new rows, exactly the doors the last archiving
// revoked: not a door revoked by an account before, not a retired door, not
// a grant past its expiry. The revoked rows are kept.
func TestLifecycle_RestoreMember(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	seedDoor(t, f.conn, "shop")
	seedDoor(t, f.conn, "old")
	f.member(t, "m1", "front", "lab", "shop", "old")
	if _, err := f.as.RevokeAuthorization(ctx, "m1", "lab", "adm"); err != nil {
		t.Fatal(err)
	}
	// The shop grant expires soon: still active when archived, past its
	// expiry when restored.
	if _, err := f.conn.Exec(`UPDATE door_authorizations SET expires_at_ms = ? WHERE member_uuid = 'm1' AND door_id = 'shop'`,
		time.Now().Add(-time.Second).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ms.ArchiveMember(ctx, "m1", "adm", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec(`UPDATE doors SET retired_at_ms = 1 WHERE door_id = 'old'`); err != nil {
		t.Fatal(err)
	}

	res, err := f.ms.RestoreMember(ctx, "m1", "admin-2")
	if err != nil {
		t.Fatalf("RestoreMember: %v", err)
	}
	if res.State != store.MemberStatePendingPermission || !slices.Equal(res.Restored, []string{"front"}) {
		t.Fatalf("restore = %+v", res)
	}
	wantSkipped := []store.SkippedGrant{{DoorID: "old", Why: "door_retired"}, {DoorID: "shop", Why: "grant_expired"}}
	if !slices.Equal(res.Skipped, wantSkipped) {
		t.Errorf("skipped = %+v, want %+v", res.Skipped, wantSkipped)
	}
	rec, _ := f.ms.GetMember(ctx, "m1")
	if rec.State != store.MemberStatePendingPermission || rec.RestoredAt == nil || rec.RestoredByUUID != "admin-2" || rec.ArchivedAt == nil {
		t.Errorf("after restore = %+v", rec)
	}
	if _, ok, _ := f.as.HasActiveAuthorization(ctx, "m1", "front"); !ok {
		t.Error("front was not granted again")
	}
	if _, ok, _ := f.as.HasActiveAuthorization(ctx, "m1", "lab"); ok {
		t.Error("lab, revoked by an account before archiving, came back")
	}
	grants, _ := f.as.ListByMember(ctx, "m1")
	if len(grants) != 5 {
		t.Errorf("%d grant rows, want 5: the 4 originals kept plus 1 new", len(grants))
	}

	if _, err := f.ms.RestoreMember(ctx, "m1", ""); !errors.Is(err, store.ErrMemberNotArchived) {
		t.Errorf("restoring a pending member: %v, want ErrMemberNotArchived", err)
	}
}

// Archive, restore, archive, restore: the second restore gives back only
// what the second archiving took, once.
func TestLifecycle_RestoreTwiceGivesBackOnlyTheLastArchiving(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	f.member(t, "m1", "front", "lab")
	if _, err := f.ms.ArchiveMember(ctx, "m1", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ms.RestoreMember(ctx, "m1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.as.RevokeAuthorization(ctx, "m1", "lab", "adm"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // a distinct archive time
	if _, err := f.ms.ArchiveMember(ctx, "m1", "", false); err != nil {
		t.Fatal(err)
	}
	res, err := f.ms.RestoreMember(ctx, "m1", "")
	if err != nil || !slices.Equal(res.Restored, []string{"front"}) || len(res.Skipped) != 0 {
		t.Fatalf("second restore = %+v, %v; want only front", res, err)
	}
	var active int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM door_authorizations WHERE member_uuid = 'm1' AND revoked_at_ms IS NULL`).Scan(&active); err != nil || active != 1 {
		t.Errorf("%d active grants, %v; want 1", active, err)
	}
}

// A member archived with no door comes back waiting for one.
func TestLifecycle_RestoreWithNoDoorsIsCreated(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	f.member(t, "m1")
	if _, err := f.ms.ArchiveMember(ctx, "m1", "", false); err != nil {
		t.Fatal(err)
	}
	res, err := f.ms.RestoreMember(ctx, "m1", "")
	if err != nil || res.State != store.MemberStateCreated || len(res.Restored) != 0 {
		t.Fatalf("restore = %+v, %v; want created with no doors", res, err)
	}
}

// ActivateMember moves only a pending member that holds an active, unexpired
// grant; it keeps the first activation time and restarts the state clock.
func TestLifecycle_ActivateMember(t *testing.T) {
	f := newLifecycleFixture(t)
	ctx := context.Background()
	now := time.Now()

	if err := f.ms.ActivateMember(ctx, "nobody", now); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown member: %v, want ErrNotFound", err)
	}
	f.member(t, "created")
	if err := f.ms.ActivateMember(ctx, "created", now); !errors.Is(err, store.ErrMemberNotPending) {
		t.Errorf("created member: %v, want ErrMemberNotPending", err)
	}

	// Pending, but its only grant has expired: no door to be let in at.
	f.member(t, "lapsed", "front")
	if _, err := f.conn.Exec(`UPDATE door_authorizations SET expires_at_ms = ? WHERE member_uuid = 'lapsed'`, now.Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := f.ms.ActivateMember(ctx, "lapsed", now); !errors.Is(err, store.ErrMemberNoActiveDoor) {
		t.Errorf("only an expired grant: %v, want ErrMemberNoActiveDoor", err)
	}
	if st, _ := f.state(t, "lapsed"); st != store.MemberStatePendingPermission {
		t.Errorf("a refused activation changed the member: %s", st)
	}

	f.member(t, "m1", "front")
	if err := f.ms.ActivateMember(ctx, "m1", now); err != nil {
		t.Fatalf("ActivateMember: %v", err)
	}
	rec, err := f.ms.GetMember(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != store.MemberStateActive || rec.ActivatedAt == nil ||
		rec.ActivatedAt.UnixMilli() != now.UnixMilli() || rec.StateChangedAt.UnixMilli() != now.UnixMilli() {
		t.Fatalf("after activate = %+v", rec)
	}
	if err := f.ms.ActivateMember(ctx, "m1", now); !errors.Is(err, store.ErrMemberNotPending) {
		t.Errorf("already active: %v, want ErrMemberNotPending", err)
	}
	if activated, err := f.ms.RecordGrantedAccess(ctx, "m1", now.Add(time.Hour)); err != nil || activated {
		t.Errorf("a scan after activation: activated %v, %v; want no change", activated, err)
	}
	if rec, _ := f.ms.GetMember(ctx, "m1"); rec.ActivatedAt.UnixMilli() != now.UnixMilli() {
		t.Errorf("activated_at moved to %v", rec.ActivatedAt)
	}
}
