package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

type modAuthFixture struct {
	svc   *service.DoorGrantService
	ms    store.CredentialStore
	as    store.DoorGrantStore
	audit store.AuditStore
}

// newModAuthFixture seeds doors woodshop and laser plus an active credential
// "target" with no authorizations.
func newModAuthFixture(t *testing.T) modAuthFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	f := modAuthFixture{
		ms:    sqlitestore.NewCredentialStore(conn, w),
		as:    sqlitestore.NewDoorGrantStore(conn, w),
		audit: sqlitestore.NewAuditStore(conn, w),
	}
	f.svc = service.NewDoorGrantService(f.as, f.ms, f.audit)
	seedModule(t, conn, "woodshop")
	seedModule(t, conn, "laser")
	if err := f.ms.CreateCredential(context.Background(), "target", "", testHash("target"), nil, nil); err != nil {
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

func TestDoorGrant_DuplicateRevokeRegrant(t *testing.T) {
	f := newModAuthFixture(t)
	ctx := context.Background()

	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "woodshop", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "woodshop", nil, schedule.Schedule{}); !errors.Is(err, service.ErrAuthorizationAlreadyExists) {
		t.Fatalf("duplicate grant: got %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "target", "woodshop"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "target", "woodshop"); !errors.Is(err, service.ErrAuthorizationNotFound) {
		t.Fatalf("second revoke: got %v, want ErrAuthorizationNotFound", err)
	}
	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "woodshop", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("re-grant after revoke: %v", err)
	}
}

func TestDoorGrant_GrantStoresExpiryAndGrantor(t *testing.T) {
	f := newModAuthFixture(t)
	ctx := context.Background()
	exp := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Millisecond)

	if err := f.svc.GrantAuthorization(ctx, grantActor(), " target ", " laser ", &exp, schedule.Schedule{}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	recs, err := f.svc.ListByCredential(ctx, "target")
	if err != nil || len(recs) != 1 {
		t.Fatalf("ListByCredential: %+v, %v", recs, err)
	}
	r := recs[0]
	if r.DoorID != "laser" || r.GrantedByUUID != "admin-uuid" || r.ExpiresAt == nil || !r.ExpiresAt.Equal(exp) {
		t.Fatalf("stored authorization = %+v", r)
	}
	byDoor, err := f.svc.ListByDoor(ctx, "laser")
	if err != nil || len(byDoor) != 1 || byDoor[0].CredentialID != "target" {
		t.Fatalf("ListByDoor: %+v, %v", byDoor, err)
	}
	if none, err := f.svc.ListByDoor(ctx, "woodshop"); err != nil || len(none) != 0 {
		t.Fatalf("ListByDoor(woodshop) = %+v, %v; want empty", none, err)
	}
}

func TestDoorGrant_RequiredFields(t *testing.T) {
	f := newModAuthFixture(t)
	ctx := context.Background()
	if err := f.svc.GrantAuthorization(ctx, grantActor(), " ", "woodshop", nil, schedule.Schedule{}); !errors.Is(err, service.ErrCredentialIDRequired) {
		t.Errorf("grant blank credential: %v", err)
	}
	if err := f.svc.GrantAuthorization(ctx, grantActor(), "target", "", nil, schedule.Schedule{}); !errors.Is(err, service.ErrDoorIDRequired) {
		t.Errorf("grant blank door: %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "", "woodshop"); !errors.Is(err, service.ErrCredentialIDRequired) {
		t.Errorf("revoke blank credential: %v", err)
	}
	if err := f.svc.RevokeAuthorization(ctx, grantActor(), "target", " "); !errors.Is(err, service.ErrDoorIDRequired) {
		t.Errorf("revoke blank door: %v", err)
	}
}

// Every refused grant or revoke leaves an audit row naming why, attributed to
// the acting admin. The caller only ever sees ErrGrantOutOfScope.
func TestDoorGrant_RefusalsAreAudited(t *testing.T) {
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
				return f.svc.GrantAuthorization(context.Background(), service.GrantActor{AdminUUID: "nobody"}, "target", "woodshop", nil, schedule.Schedule{})
			},
			action: "door_grant.granted", reason: "no_grant_permission",
		},
		{
			name: "revoke without permission",
			call: func(f modAuthFixture) error {
				return f.svc.RevokeAuthorization(context.Background(), service.GrantActor{AdminUUID: "nobody"}, "target", "woodshop")
			},
			action: "door_grant.revoked", reason: "no_revoke_permission",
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
func TestDoorGrant_GrantOntoRetiredDoorRefused(t *testing.T) {
	ctx := context.Background()
	conn, w := openSvcTestDB(t)
	credentials := sqlitestore.NewCredentialStore(conn, w)
	auth := sqlitestore.NewDoorGrantStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewDoorGrantService(auth, credentials, audit)
	admin := service.NewAdminService(sqlitestore.NewModuleAdminStore(conn, w), nil, nil)

	seedDoor(t, conn, "old-door")
	if err := credentials.CreateCredential(ctx, "target", "", testHash("target"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.RetireDoor(ctx, "old-door", "adm"); err != nil {
		t.Fatal(err)
	}

	if err := svc.GrantAuthorization(ctx, grantActor(), "target", "old-door", nil, schedule.Schedule{}); !errors.Is(err, service.ErrDoorRetired) {
		t.Fatalf("grant onto retired door: got %v, want ErrDoorRetired", err)
	}
	entries, err := audit.ListAuditEntries(ctx, 1)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAuditEntries: %v (n=%d)", err, len(entries))
	}
	if e := entries[0]; e.Action != "door_grant.granted" || e.Result != "failure" || e.ResourceID != "old-door" || !strings.Contains(e.Details, `"door_retired"`) {
		t.Errorf("audit = %+v", e)
	}
	if recs, _ := svc.ListByDoor(ctx, "old-door"); len(recs) != 0 {
		t.Errorf("a grant was written onto a retired door: %+v", recs)
	}

	if err := svc.GrantAuthorization(ctx, grantActor(), "target", "no-such-door", nil, schedule.Schedule{}); !errors.Is(err, service.ErrDoorNotFound) {
		t.Errorf("grant onto unknown door: got %v, want ErrDoorNotFound", err)
	}
}
