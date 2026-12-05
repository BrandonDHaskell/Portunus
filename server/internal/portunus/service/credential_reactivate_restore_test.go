package service_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
)

// auditFor returns the entries for one action and resource, newest first.
func auditFor(t *testing.T, as store.AuditStore, action, resourceID string) []store.AuditEntry {
	t.Helper()
	all, err := as.ListAuditEntries(context.Background(), 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []store.AuditEntry
	for _, e := range all {
		if e.Action == action && e.ResourceID == resourceID {
			out = append(out, e)
		}
	}
	return out
}

// After a hard expiry an account must decide the credential's expiry again: a
// future date, or none. Once reactivated the credential is let in at its door,
// and that scan makes it active.
func TestReactivate_AfterHardExpiry(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	svc := service.NewCredentialService(f.ma, f.audit, nil)
	f.moveTo(t, store.CredentialStateInactive) // a hard expiry an hour ago

	future := time.Now().Add(30 * 24 * time.Hour)
	past := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name     string
		expiry   *time.Time
		noExpiry bool
		want     error
	}{
		{"no decision", nil, false, service.ErrNewExpiryRequired},
		{"past date", &past, false, service.ErrExpiryInPast},
		{"both", &future, true, service.ErrExpiryConflict},
	} {
		if err := svc.Reactivate(ctx, f.credential, "adm", tc.expiry, tc.noExpiry); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if rec, _ := f.ma.GetCredential(ctx, f.credential); rec.State != store.CredentialStateInactive {
		t.Fatalf("a refused reactivation changed the credential: %s", rec.State)
	}
	if got := auditFor(t, f.audit, service.ActionCredentialReactivate, f.credential); len(got) != 3 || got[0].Result != "failure" {
		t.Errorf("refusals audited = %+v", got)
	}

	if err := svc.Reactivate(ctx, f.credential, "adm", &future, false); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	rec, _ := f.ma.GetCredential(ctx, f.credential)
	if rec.State != store.CredentialStatePendingPermission || rec.InactiveReason != "" || rec.ExpiresAt == nil {
		t.Fatalf("after reactivate = %+v", rec)
	}
	if e := auditFor(t, f.audit, service.ActionCredentialReactivate, f.credential)[0]; e.Result != "success" ||
		!strings.Contains(e.Details, `"inactive_reason":"hard_expiry"`) || e.ActorUUID != "adm" {
		t.Errorf("reactivate entry = %+v", e)
	}

	resp, err := f.svc(nil, nil, nil, memory.NewAccessEventStore()).Decide(ctx, tapDoor1)
	if err != nil || !resp.Granted {
		t.Fatalf("reactivated credential at its door: %+v, %v", resp, err)
	}
	if rec, _ := f.ma.GetCredential(ctx, f.credential); rec.State != store.CredentialStateActive {
		t.Errorf("after the first scan: %s, want active", rec.State)
	}
}

// After an inactivity lapse no new date is needed; the clock restarts, so
// the next sweep does not make the credential inactive again at once.
func TestReactivate_AfterInactivityRestartsTheClock(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	svc := service.NewCredentialService(f.ma, f.audit, nil)
	days := 10
	if err := f.ma.UpdateCredentialPolicy(ctx, f.credential, nil, &days); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-30 * 24 * time.Hour)
	if _, err := f.ma.RecordGrantedAccess(ctx, f.credential, long); err != nil {
		t.Fatal(err)
	}
	if got, err := f.ma.InactivateByInactivity(ctx, time.Now()); err != nil || len(got) != 1 {
		t.Fatalf("inactivate: %v, %v", got, err)
	}

	if err := svc.Reactivate(ctx, f.credential, "adm", nil, false); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	if got, _ := f.ma.InactivateByInactivity(ctx, time.Now()); len(got) != 0 {
		t.Errorf("the next sweep made the credential inactive again: %v", got)
	}
	if rec, _ := f.ma.GetCredential(ctx, f.credential); rec.State != store.CredentialStatePendingPermission || rec.ExpiresAt != nil {
		t.Errorf("after reactivate = state %s expiry %v", rec.State, rec.ExpiresAt)
	}
}

func TestReactivate_OnlyInactiveCredentials(t *testing.T) {
	f := newBranchFixture(t)
	svc := service.NewCredentialService(f.ma, f.audit, nil)
	if err := svc.Reactivate(context.Background(), f.credential, "adm", nil, false); !errors.Is(err, service.ErrCredentialNotInactive) {
		t.Errorf("pending credential: %v, want ErrCredentialNotInactive", err)
	}
	if err := svc.Reactivate(context.Background(), "nobody", "adm", nil, false); !errors.Is(err, service.ErrCredentialNotFound) {
		t.Errorf("unknown credential: %v, want ErrCredentialNotFound", err)
	}
}

// Restoring gives the credential back its doors and records the restore, and
// each door given back against that door; the credential then opens it.
func TestRestore_GivesBackDoorsAndIsAudited(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	svc := service.NewCredentialService(f.ma, f.audit, nil)
	if _, err := svc.Archive(ctx, f.credential, "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Restore(ctx, "nobody", "adm"); !errors.Is(err, service.ErrCredentialNotFound) {
		t.Errorf("unknown credential: %v", err)
	}

	res, err := svc.Restore(ctx, f.credential, "adm-2")
	if err != nil || res.State != store.CredentialStatePendingPermission || !slices.Equal(res.Restored, []string{"ac-0000000001d1"}) {
		t.Fatalf("Restore = %+v, %v", res, err)
	}
	if e := auditFor(t, f.audit, service.ActionCredentialRestore, f.credential); len(e) != 1 || e[0].ActorUUID != "adm-2" ||
		!strings.Contains(e[0].Details, `"restored_doors":["ac-0000000001d1"]`) {
		t.Errorf("restore entry = %+v", e)
	}
	granted := auditFor(t, f.audit, service.ActionDoorGrantGranted, "ac-0000000001d1")
	if len(granted) != 1 || !strings.Contains(granted[0].Details, `"via":"restore"`) {
		t.Errorf("door grant entries = %+v", granted)
	}
	resp, err := f.svc(nil, nil, nil, memory.NewAccessEventStore()).Decide(ctx, tapDoor1)
	if err != nil || !resp.Granted {
		t.Errorf("restored credential at its door: %+v, %v", resp, err)
	}

	if _, err := svc.Restore(ctx, f.credential, "adm"); !errors.Is(err, service.ErrCredentialNotArchived) {
		t.Errorf("restoring again: %v, want ErrCredentialNotArchived", err)
	}
}
