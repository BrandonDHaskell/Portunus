package service_test

import (
	"context"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// Every recorded decision names the credential whose credential matched, denied
// as well as granted, so the access log can say who was turned away. When no
// credential matched, none is recorded. The decision itself is unchanged.
func TestDecide_RecordsMatchedCredential(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name           string
		setup          func(t *testing.T, f branchFixture)
		req            types.AccessRequest
		wantReason     string
		wantCredential bool
	}{
		{"granted", nil, tapDoor1, service.ReasonCredentialAllowed, true},
		{"credential archived", func(t *testing.T, f branchFixture) {
			if _, err := f.ma.ArchiveCredential(ctx, f.credential, ""); err != nil {
				t.Fatal(err)
			}
		}, tapDoor1, service.CredentialStateReason(store.CredentialStateArchived), true},
		{"credential inactive", func(t *testing.T, f branchFixture) {
			f.moveTo(t, store.CredentialStateInactive)
		}, tapDoor1, service.CredentialStateReason(store.CredentialStateInactive), true},
		{"grant revoked", func(t *testing.T, f branchFixture) {
			// An active credential keeps its state when it loses its door.
			f.moveTo(t, store.CredentialStateActive)
			if _, err := f.mo.RevokeAuthorization(ctx, f.credential, "ac-0000000001d1", ""); err != nil {
				t.Fatal(err)
			}
		}, tapDoor1, service.ReasonAuthorizationRevoked, true},
		{"unknown card", nil, types.AccessRequest{ModuleID: "ac-0000000001d1", CardUID: "04:00:00:99"}, service.ReasonCredentialNotFound, false},
		{"unreadable card", nil, types.AccessRequest{ModuleID: "ac-0000000001d1", CardUID: "nope"}, service.ReasonInvalidCredentialFormat, false},
		{"unknown module", nil, types.AccessRequest{ModuleID: "ac-0000000001d9", CardUID: "04:AA:BB:CC"}, service.ReasonUnknownModule, false},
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
			if tt.wantCredential {
				want = f.credential
			}
			if got[0].CredentialID != want {
				t.Errorf("recorded credential %q, want %q", got[0].CredentialID, want)
			}
		})
	}
}
