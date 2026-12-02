package sqlite_test

import (
	"context"
	"database/sql"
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
