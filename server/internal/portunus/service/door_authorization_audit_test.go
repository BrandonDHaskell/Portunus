package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

type modAuthFixture struct {
	svc   *service.DoorAuthorizationService
	ms    store.MemberAccessStore
	as    store.DoorAuthorizationStore
	audit store.AuditStore
}

// newModAuthFixture seeds doors woodshop and laser plus an active member
// "target" with no authorizations.
func newModAuthFixture(t *testing.T) modAuthFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	f := modAuthFixture{
		ms:    sqlitestore.NewMemberAccessStore(conn, w),
		as:    sqlitestore.NewDoorAuthorizationStore(conn, w),
		audit: sqlitestore.NewAuditStore(conn, w),
	}
	f.svc = service.NewDoorAuthorizationService(f.as, f.ms, f.audit)
	seedModule(t, conn, "woodshop")
	seedModule(t, conn, "laser")
	if err := f.ms.CreateMember(context.Background(), "target", "", testHash("target"), nil, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// lastAudit returns the newest audit entry and its decoded details.
func (f modAuthFixture) lastAudit(t *testing.T) (store.AuditEntry, map[string]any) {
	t.Helper()
	entries, err := f.audit.ListAuditEntries(context.Background(), 1)
	if err != nil || len(entries) == 0 {
		t.Fatalf("ListAuditEntries: %v (n=%d)", err, len(entries))
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(entries[0].Details), &details); err != nil {
		t.Fatalf("audit details are not JSON: %q", entries[0].Details)
	}
	return entries[0], details
}

func TestDoorAuth_DuplicateRevokeRegrant(t *testing.T) {
	f := newModAuthFixture(t)
	ctx := context.Background()

	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "woodshop", nil); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "woodshop", nil); !errors.Is(err, service.ErrAuthorizationAlreadyExists) {
		t.Fatalf("duplicate grant: got %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "target", "woodshop"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "target", "woodshop"); !errors.Is(err, service.ErrAuthorizationNotFound) {
		t.Fatalf("second revoke: got %v, want ErrAuthorizationNotFound", err)
	}
	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "woodshop", nil); err != nil {
		t.Fatalf("re-grant after revoke: %v", err)
	}
}

func TestDoorAuth_GrantStoresExpiryAndGrantor(t *testing.T) {
	f := newModAuthFixture(t)
	ctx := context.Background()
	exp := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Millisecond)

	if err := f.svc.GrantAuthorization(ctx, grantActor(), " target ", " laser ", &exp); err != nil {
		t.Fatalf("grant: %v", err)
	}
	recs, err := f.svc.ListByMember(ctx, "target")
	if err != nil || len(recs) != 1 {
		t.Fatalf("ListByMember: %+v, %v", recs, err)
	}
	r := recs[0]
	if r.DoorID != "laser" || r.GrantedByUUID != "admin-uuid" || r.ExpiresAt == nil || !r.ExpiresAt.Equal(exp) {
		t.Fatalf("stored authorization = %+v", r)
	}
	byDoor, err := f.svc.ListByDoor(ctx, "laser")
	if err != nil || len(byDoor) != 1 || byDoor[0].MemberUUID != "target" {
		t.Fatalf("ListByDoor: %+v, %v", byDoor, err)
	}
	if none, err := f.svc.ListByDoor(ctx, "woodshop"); err != nil || len(none) != 0 {
		t.Fatalf("ListByDoor(woodshop) = %+v, %v; want empty", none, err)
	}
}

func TestDoorAuth_RequiredFields(t *testing.T) {
	f := newModAuthFixture(t)
	ctx := context.Background()
	if err := f.svc.GrantAuthorization(ctx, grantActor(), " ", "woodshop", nil); !errors.Is(err, service.ErrMemberUUIDRequired) {
		t.Errorf("grant blank member: %v", err)
	}
	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "", nil); !errors.Is(err, service.ErrDoorIDRequired) {
		t.Errorf("grant blank door: %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "", "woodshop"); !errors.Is(err, service.ErrMemberUUIDRequired) {
		t.Errorf("revoke blank member: %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "target", " "); !errors.Is(err, service.ErrDoorIDRequired) {
		t.Errorf("revoke blank door: %v", err)
	}
}

// Every refused grant or revoke leaves an audit row naming why, attributed to
// the acting admin. The caller only ever sees ErrGrantOutOfScope.
func TestDoorAuth_RefusalsAreAudited(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, f modAuthFixture)
		call   func(f modAuthFixture) error
		action string
		reason string
	}{
		{
			name: "grant without permission",
			call: func(f modAuthFixture) error {
				return f.svc.GrantAuthorization(context.Background(), service.GrantActor{AdminUUID: "nobody"}, "target", "woodshop", nil)
			},
			action: "door_auth.granted", reason: "no_grant_permission",
		},
		{
			name: "revoke without permission",
			call: func(f modAuthFixture) error {
				return f.svc.RevokeAuthorization(context.Background(), service.GrantActor{AdminUUID: "nobody"}, "target", "woodshop")
			},
			action: "door_auth.revoked", reason: "no_revoke_permission",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newModAuthFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			if err := tc.call(f); !errors.Is(err, service.ErrGrantOutOfScope) {
				t.Fatalf("got %v, want ErrGrantOutOfScope", err)
			}
			e, details := f.lastAudit(t)
			if e.Action != tc.action || e.Result != "failure" || details["reason"] != tc.reason {
				t.Fatalf("audit = action %q result %q details %v; want %s failure reason %s", e.Action, e.Result, details, tc.action, tc.reason)
			}
			if e.ActorUUID == "" || e.ActorType != store.ActorTypeAdmin {
				t.Errorf("audit actor = %q/%q, want the acting admin", e.ActorUUID, e.ActorType)
			}
		})
	}
}

// A retired door is permanent: a grant onto it is refused, audited, and
// writes nothing. Unknown doors are refused too.
func TestDoorAuth_GrantOntoRetiredDoorRefused(t *testing.T) {
	ctx := context.Background()
	conn, w := openSvcTestDB(t)
	members := sqlitestore.NewMemberAccessStore(conn, w)
	auth := sqlitestore.NewDoorAuthorizationStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewDoorAuthorizationService(auth, members, audit)
	admin := service.NewAdminService(sqlitestore.NewModuleAdminStore(conn, w), nil, nil)

	seedDoor(t, conn, "old-door")
	if err := members.CreateMember(ctx, "target", "", testHash("target"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RetireDoor(ctx, "old-door", "adm"); err != nil {
		t.Fatal(err)
	}

	if err := svc.GrantAuthorization(ctx, grantActor(), "target", "old-door", nil); !errors.Is(err, service.ErrDoorRetired) {
		t.Fatalf("grant onto retired door: got %v, want ErrDoorRetired", err)
	}
	entries, err := audit.ListAuditEntries(ctx, 1)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAuditEntries: %v (n=%d)", err, len(entries))
	}
	if e := entries[0]; e.Action != "door_auth.granted" || e.Result != "failure" || e.ResourceID != "old-door" || !strings.Contains(e.Details, `"door_retired"`) {
		t.Errorf("audit = %+v", e)
	}
	if recs, _ := svc.ListByDoor(ctx, "old-door"); len(recs) != 0 {
		t.Errorf("a grant was written onto a retired door: %+v", recs)
	}

	if err := svc.GrantAuthorization(ctx, grantActor(), "target", "no-such-door", nil); !errors.Is(err, service.ErrDoorNotFound) {
		t.Errorf("grant onto unknown door: got %v, want ErrDoorNotFound", err)
	}
}
