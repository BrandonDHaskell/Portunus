package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// newDoorAuthSvc builds a DoorAuthorizationService against an in-memory SQLite DB.
func newDoorAuthSvc(t *testing.T) (
	*service.DoorAuthorizationService,
	store.MemberAccessStore,
	store.DoorAuthorizationStore,
) {
	t.Helper()
	dbConn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewMemberAccessStore(dbConn, writer)
	as := sqlitestore.NewDoorAuthorizationStore(dbConn, writer)
	svc := service.NewDoorAuthorizationService(as, ms, nil)

	// Grants reference doors.
	seedDoor(t, dbConn, "woodshop")
	seedDoor(t, dbConn, "laser")
	return svc, ms, as
}

// anyActor returns a GrantActor with grant_any / revoke_any permissions set.
func anyActor() service.GrantActor {
	return service.GrantActor{
		AdminUUID: "admin-uuid",
		Perms: map[string]struct{}{
			permissions.DoorAuthGrantAny:  {},
			permissions.DoorAuthRevokeAny: {},
		},
	}
}

// heldActor returns a GrantActor with only _held permissions and the given linked memberUUID.
func heldActor(linkedMemberUUID string) service.GrantActor {
	return service.GrantActor{
		AdminUUID:  "operator-uuid",
		MemberUUID: linkedMemberUUID,
		Perms: map[string]struct{}{
			permissions.DoorAuthGrantHeld:  {},
			permissions.DoorAuthRevokeHeld: {},
		},
	}
}

// seedActiveMemberWithAuth creates a member that holds an authorization for
// the given moduleID, and so can open it (pending_permission_assignment).
func seedActiveMemberWithAuth(
	t *testing.T,
	ctx context.Context,
	ms store.MemberAccessStore,
	as store.DoorAuthorizationStore,
	memberUUID, moduleID string,
) {
	t.Helper()
	if err := ms.CreateMember(ctx, memberUUID, "", nil, nil); err != nil {
		t.Fatalf("CreateMember %s: %v", memberUUID, err)
	}
	if _, err := as.GrantAuthorization(ctx, memberUUID, moduleID, "", nil); err != nil {
		t.Fatalf("GrantAuthorization seed %s→%s: %v", memberUUID, moduleID, err)
	}
}

func intPtr(n int) *int { return &n }

// ── _any actor ────────────────────────────────────────────────────────────────

func TestDoorAuthService_Grant_AnyActor_GenesisPath(t *testing.T) {
	svc, ms, _ := newDoorAuthSvc(t)
	ctx := context.Background()

	target := "member-target"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	if err := svc.GrantAuthorization(ctx, anyActor(), target, "woodshop", nil); err != nil {
		t.Fatalf("expected success for _any actor, got: %v", err)
	}
}

// ── _held actor: success ──────────────────────────────────────────────────────

func TestDoorAuthService_Grant_HeldActor_CanGrantHeldDoor(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	// operator's linked member holds woodshop
	linkedMember := "op-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, linkedMember, "woodshop")

	// target member receiving the grant
	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember target: %v", err)
	}

	actor := heldActor(linkedMember)
	if err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil); err != nil {
		t.Fatalf("expected success granting held module, got: %v", err)
	}
}

func TestDoorAuthService_Grant_HeldActor_CannotGrantUnheldDoor(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	// operator's linked member holds woodshop only
	linkedMember := "op-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, linkedMember, "woodshop")

	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember target: %v", err)
	}

	actor := heldActor(linkedMember)
	err := svc.GrantAuthorization(ctx, actor, target, "laser", nil)
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope, got: %v", err)
	}
}

// ── _held actor: failure cases ────────────────────────────────────────────────

func TestDoorAuthService_Grant_HeldActor_NoLinkedMember(t *testing.T) {
	svc, ms, _ := newDoorAuthSvc(t)
	ctx := context.Background()

	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	actor := heldActor("") // no linked member
	err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil)
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for unlinked actor, got: %v", err)
	}
}

func TestDoorAuthService_Grant_HeldActor_InactiveMember(t *testing.T) {
	svc, ms, _ := newDoorAuthSvc(t)
	ctx := context.Background()

	// linked member exists but is disabled
	linkedMember := "op-member-disabled"
	if err := ms.CreateMember(ctx, linkedMember, "", nil, nil); err != nil {
		t.Fatalf("CreateMember linked: %v", err)
	}
	if err := ms.SetEnabled(ctx, linkedMember, false); err != nil {
		t.Fatalf("SetEnabled false: %v", err)
	}

	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember target: %v", err)
	}

	actor := heldActor(linkedMember)
	err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil)
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for inactive linked member, got: %v", err)
	}
}

func TestDoorAuthService_Grant_HeldActor_ExpiredAuthorization(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	linkedMember := "op-member-expired-auth"
	if err := ms.CreateMember(ctx, linkedMember, "", nil, nil); err != nil {
		t.Fatalf("CreateMember linked: %v", err)
	}

	// grant an authorization that has already expired
	past := time.Now().UTC().Add(-time.Hour)
	if _, err := as.GrantAuthorization(ctx, linkedMember, "woodshop", "", &past); err != nil {
		t.Fatalf("GrantAuthorization (expired): %v", err)
	}

	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember target: %v", err)
	}

	actor := heldActor(linkedMember)
	err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil)
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for expired authorization, got: %v", err)
	}
}

func TestDoorAuthService_Grant_HeldActor_RevokedAuthorization(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	linkedMember := "op-member-revoked-auth"
	if err := ms.CreateMember(ctx, linkedMember, "", nil, nil); err != nil {
		t.Fatalf("CreateMember linked: %v", err)
	}
	if _, err := as.GrantAuthorization(ctx, linkedMember, "woodshop", "", nil); err != nil {
		t.Fatalf("GrantAuthorization: %v", err)
	}
	if _, err := as.RevokeAuthorization(ctx, linkedMember, "woodshop", ""); err != nil {
		t.Fatalf("RevokeAuthorization: %v", err)
	}

	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember target: %v", err)
	}

	actor := heldActor(linkedMember)
	err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil)
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for revoked authorization, got: %v", err)
	}
}

// ── revoke: symmetric ─────────────────────────────────────────────────────────

func TestDoorAuthService_Revoke_AnyActor(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	target := "target-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, target, "woodshop")

	if err := svc.RevokeAuthorization(ctx, anyActor(), target, "woodshop"); err != nil {
		t.Fatalf("expected success for _any revoke, got: %v", err)
	}
}

func TestDoorAuthService_Revoke_HeldActor_CanRevokeHeldDoor(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	linkedMember := "op-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, linkedMember, "woodshop")

	target := "target-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, target, "woodshop")

	actor := heldActor(linkedMember)
	if err := svc.RevokeAuthorization(ctx, actor, target, "woodshop"); err != nil {
		t.Fatalf("expected success revoking held module, got: %v", err)
	}
}

func TestDoorAuthService_Revoke_HeldActor_CannotRevokeUnheldDoor(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	// operator holds woodshop, not laser
	linkedMember := "op-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, linkedMember, "woodshop")

	target := "target-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, target, "laser")

	actor := heldActor(linkedMember)
	err := svc.RevokeAuthorization(ctx, actor, target, "laser")
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope revoking unheld module, got: %v", err)
	}
}

func TestDoorAuthService_Revoke_HeldActor_NoLinkedMember(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	target := "target-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, target, "woodshop")

	actor := heldActor("") // no linked member
	err := svc.RevokeAuthorization(ctx, actor, target, "woodshop")
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for unlinked actor on revoke, got: %v", err)
	}
}

// ── no permission ─────────────────────────────────────────────────────────────

func TestDoorAuthService_Grant_NoPermission(t *testing.T) {
	svc, ms, _ := newDoorAuthSvc(t)
	ctx := context.Background()

	target := "target-member"
	if err := ms.CreateMember(ctx, target, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}

	actor := service.GrantActor{AdminUUID: "nobody", Perms: map[string]struct{}{}}
	err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil)
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for actor with no permissions, got: %v", err)
	}
}

func TestDoorAuthService_Revoke_NoPermission(t *testing.T) {
	svc, ms, as := newDoorAuthSvc(t)
	ctx := context.Background()

	target := "target-member"
	seedActiveMemberWithAuth(t, ctx, ms, as, target, "woodshop")

	actor := service.GrantActor{AdminUUID: "nobody", Perms: map[string]struct{}{}}
	err := svc.RevokeAuthorization(ctx, actor, target, "woodshop")
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for actor with no permissions, got: %v", err)
	}
}

// ── grants to unapproved members ──────────────────────────────────────────────

// An inactive member is reactivated, and an archived one restored, before it
// gets a door: a grant is refused, writes no row, and is audited.
func TestDoorAuthService_Grant_InactiveOrArchivedMemberRefused(t *testing.T) {
	dbConn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewMemberAccessStore(dbConn, writer)
	as := sqlitestore.NewDoorAuthorizationStore(dbConn, writer)
	audit := sqlitestore.NewAuditStore(dbConn, writer)
	svc := service.NewDoorAuthorizationService(as, ms, audit)
	ctx := context.Background()
	seedModule(t, dbConn, "woodshop")
	seedDoor(t, dbConn, "lab")

	seedActiveMemberWithAuth(t, ctx, ms, as, "lapsed-1", "lab")
	past := time.Now().Add(-time.Hour)
	if err := ms.UpdateMemberPolicy(ctx, "lapsed-1", &past, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.InactivateByHardDeadline(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ms.CreateMember(ctx, "gone-1", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ArchiveMember(ctx, "gone-1", "", false); err != nil {
		t.Fatal(err)
	}

	for member, want := range map[string]error{"lapsed-1": service.ErrMemberInactive, "gone-1": service.ErrMemberArchived} {
		if err := svc.GrantAuthorization(ctx, anyActor(), member, "woodshop", nil); !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", member, err, want)
		}
		if _, err := as.GetAuthorization(ctx, member, "woodshop"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: authorization row written (err=%v)", member, err)
		}
	}
	requireAuditEntry(t, audit, "door_auth.granted", "woodshop")
}

// A member's first door moves it from created to pending_permission_assignment,
// and losing its last door before it ever scanned moves it back; each change is
// audited as member.state by the acting account.
func TestDoorAuthService_GrantAndRevokeAuditStateChanges(t *testing.T) {
	dbConn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewMemberAccessStore(dbConn, writer)
	as := sqlitestore.NewDoorAuthorizationStore(dbConn, writer)
	audit := sqlitestore.NewAuditStore(dbConn, writer)
	svc := service.NewDoorAuthorizationService(as, ms, audit)
	ctx := context.Background()
	seedModule(t, dbConn, "woodshop")

	if err := ms.CreateMember(ctx, "new-1", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	actor := anyActor()
	if err := svc.GrantAuthorization(ctx, actor, "new-1", "woodshop", nil); err != nil {
		t.Fatal(err)
	}
	if rec, _ := ms.GetMember(ctx, "new-1"); rec.State != store.MemberStatePendingPermission {
		t.Fatalf("after grant: %s", rec.State)
	}
	if err := svc.RevokeAuthorization(ctx, actor, "new-1", "woodshop"); err != nil {
		t.Fatal(err)
	}
	if rec, _ := ms.GetMember(ctx, "new-1"); rec.State != store.MemberStateCreated {
		t.Fatalf("after revoke: %s", rec.State)
	}
	rows, err := dbConn.Query(`SELECT details, COALESCE(actor_uuid,'') FROM audit_log WHERE action = 'member.state' AND resource_id = 'new-1' ORDER BY occurred_at_ms, rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var d, by string
		if err := rows.Scan(&d, &by); err != nil {
			t.Fatal(err)
		}
		if by != actor.AdminUUID {
			t.Errorf("member.state by %q, want the acting account %q", by, actor.AdminUUID)
		}
		got = append(got, d)
	}
	if len(got) != 2 || !strings.Contains(got[0], `"to":"pending_permission_assignment"`) || !strings.Contains(got[1], `"to":"created"`) {
		t.Errorf("member.state entries = %v", got)
	}
}

func TestDoorAuthService_Grant_UnknownMember(t *testing.T) {
	svc, _, _ := newDoorAuthSvc(t)
	err := svc.GrantAuthorization(context.Background(), anyActor(), "no-such-member", "woodshop", nil)
	if !errors.Is(err, service.ErrMemberNotFound) {
		t.Fatalf("got %v, want ErrMemberNotFound", err)
	}
}
