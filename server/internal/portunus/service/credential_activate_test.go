package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// An account activates only a pending credential; every other state is refused,
// and every attempt is audited with the account as the actor.
func TestActivate_OnlyPending(t *testing.T) {
	for _, tc := range []struct {
		state      store.CredentialState
		want       error
		wantReason string
	}{
		{store.CredentialStateCreated, service.ErrCredentialNotPending, "credential_not_pending"},
		{store.CredentialStateActive, service.ErrCredentialNotPending, "credential_not_pending"},
		{store.CredentialStateInactive, service.ErrCredentialNotPending, "credential_not_pending"},
		{store.CredentialStateArchived, service.ErrCredentialNotPending, "credential_not_pending"},
		{store.CredentialStatePendingPermission, nil, ""},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			f := newBranchFixture(t)
			ctx := context.Background()
			svc := service.NewCredentialService(f.ma, f.audit, nil)
			f.moveTo(t, tc.state)

			err := svc.Activate(ctx, f.credential, "acct-1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("Activate: %v, want %v", err, tc.want)
			}
			got := auditFor(t, f.audit, service.ActionCredentialActivate, f.credential)
			if len(got) != 1 || got[0].ActorUUID != "acct-1" {
				t.Fatalf("audit = %+v", got)
			}
			if tc.want != nil {
				if got[0].Result != "failure" || !strings.Contains(got[0].Details, `"reason":"`+tc.wantReason+`"`) {
					t.Errorf("refusal audited as %+v", got[0])
				}
				if rec, _ := f.ma.GetCredential(ctx, f.credential); rec.State != tc.state {
					t.Errorf("a refused activation moved the credential to %s", rec.State)
				}
				return
			}
			if got[0].Result != "success" {
				t.Errorf("audit result %q", got[0].Result)
			}
			if rec, _ := f.ma.GetCredential(ctx, f.credential); rec.State != store.CredentialStateActive {
				t.Errorf("state %s, want active", rec.State)
			}
		})
	}
}

func TestActivate_UnknownCredential(t *testing.T) {
	f := newBranchFixture(t)
	svc := service.NewCredentialService(f.ma, f.audit, nil)
	if err := svc.Activate(context.Background(), "nobody", "acct-1"); !errors.Is(err, service.ErrCredentialNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if err := svc.Activate(context.Background(), " ", "acct-1"); !errors.Is(err, service.ErrCredentialIDRequired) {
		t.Errorf("blank: %v", err)
	}
}
