package service_test

import (
	"context"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// Every recorded decision names the member whose credential matched, denied
// as well as granted, so the access log can say who was turned away. When no
// member matched, none is recorded. The decision itself is unchanged.
func TestDecide_RecordsMatchedMember(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name       string
		setup      func(t *testing.T, f branchFixture)
		req        types.AccessRequest
		wantReason string
		wantMember bool
	}{
		{"granted", nil, tapDoor1, service.ReasonCredentialAllowed, true},
		{"member disabled", func(t *testing.T, f branchFixture) {
			if err := f.ma.SetEnabled(ctx, f.member, false); err != nil {
				t.Fatal(err)
			}
		}, tapDoor1, service.ReasonMemberDisabled, true},
		{"member inactive", func(t *testing.T, f branchFixture) {
			f.moveTo(t, store.MemberStateInactive)
		}, tapDoor1, service.MemberStateReason(store.MemberStateInactive), true},
		{"grant revoked", func(t *testing.T, f branchFixture) {
			// An active member keeps its state when it loses its door.
			f.moveTo(t, store.MemberStateActive)
			if _, err := f.mo.RevokeAuthorization(ctx, f.member, "door-1", ""); err != nil {
				t.Fatal(err)
			}
		}, tapDoor1, service.ReasonAuthorizationRevoked, true},
		{"unknown card", nil, types.AccessRequest{ModuleID: "door-1", CredentialID: "04:00:00:99"}, service.ReasonCredentialNotFound, false},
		{"unreadable card", nil, types.AccessRequest{ModuleID: "door-1", CredentialID: "nope"}, service.ReasonInvalidCredentialFormat, false},
		{"unknown module", nil, types.AccessRequest{ModuleID: "door-9", CredentialID: "04:AA:BB:CC"}, service.ReasonUnknownModule, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newBranchFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			events := memory.NewAccessEventStore()
			resp, err := f.svc(nil, nil, nil, events).Decide(ctx, tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.Reason != tt.wantReason || resp.Granted != (tt.wantReason == service.ReasonCredentialAllowed) {
				t.Fatalf("decision = %v %s, want %s", resp.Granted, resp.Reason, tt.wantReason)
			}
			got := events.Events()
			if len(got) != 1 {
				t.Fatalf("%d events recorded, want 1", len(got))
			}
			want := ""
			if tt.wantMember {
				want = f.member
			}
			if got[0].MemberUUID != want {
				t.Errorf("recorded member %q, want %q", got[0].MemberUUID, want)
			}
		})
	}
}
