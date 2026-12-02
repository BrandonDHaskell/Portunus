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

// After a hard expiry an account must decide the member's expiry again: a
// future date, or none. Once reactivated the member is let in at its door,
// and that scan makes it active.
func TestReactivate_AfterHardExpiry(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	svc := service.NewMemberAccessService(f.ma, f.audit)
	f.moveTo(t, store.MemberStateInactive) // a hard expiry an hour ago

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
		if err := svc.Reactivate(ctx, f.member, "adm", tc.expiry, tc.noExpiry); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if rec, _ := f.ma.GetMember(ctx, f.member); rec.State != store.MemberStateInactive {
		t.Fatalf("a refused reactivation changed the member: %s", rec.State)
	}
	if got := auditFor(t, f.audit, service.ActionMemberReactivate, f.member); len(got) != 3 || got[0].Result != "failure" {
		t.Errorf("refusals audited = %+v", got)
	}

	if err := svc.Reactivate(ctx, f.member, "adm", &future, false); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	rec, _ := f.ma.GetMember(ctx, f.member)
	if rec.State != store.MemberStatePendingPermission || rec.InactiveReason != "" || rec.ExpiresAt == nil {
		t.Fatalf("after reactivate = %+v", rec)
	}
	if e := auditFor(t, f.audit, service.ActionMemberReactivate, f.member)[0]; e.Result != "success" ||
		!strings.Contains(e.Details, `"inactive_reason":"hard_expiry"`) || e.ActorUUID != "adm" {
		t.Errorf("reactivate entry = %+v", e)
	}

	resp, err := f.svc(nil, nil, nil, memory.NewAccessEventStore()).Decide(ctx, tapDoor1)
	if err != nil || !resp.Granted {
		t.Fatalf("reactivated member at its door: %+v, %v", resp, err)
	}
	if rec, _ := f.ma.GetMember(ctx, f.member); rec.State != store.MemberStateActive {
		t.Errorf("after the first scan: %s, want active", rec.State)
	}
}

// After an inactivity lapse no new date is needed; the clock restarts, so
// the next sweep does not make the member inactive again at once.
func TestReactivate_AfterInactivityRestartsTheClock(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	svc := service.NewMemberAccessService(f.ma, f.audit)
	days := 10
	if err := f.ma.UpdateMemberPolicy(ctx, f.member, nil, &days); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-30 * 24 * time.Hour)
	if _, err := f.ma.RecordGrantedAccess(ctx, f.member, long); err != nil {
		t.Fatal(err)
	}
	if got, err := f.ma.InactivateByInactivity(ctx, time.Now()); err != nil || len(got) != 1 {
		t.Fatalf("inactivate: %v, %v", got, err)
	}

	if err := svc.Reactivate(ctx, f.member, "adm", nil, false); err != nil {
		t.Fatalf("Reactivate: %v", err)
	}
	if got, _ := f.ma.InactivateByInactivity(ctx, time.Now()); len(got) != 0 {
		t.Errorf("the next sweep made the member inactive again: %v", got)
	}
	if rec, _ := f.ma.GetMember(ctx, f.member); rec.State != store.MemberStatePendingPermission || rec.ExpiresAt != nil {
		t.Errorf("after reactivate = state %s expiry %v", rec.State, rec.ExpiresAt)
	}
}

func TestReactivate_OnlyInactiveMembers(t *testing.T) {
	f := newBranchFixture(t)
	svc := service.NewMemberAccessService(f.ma, f.audit)
	if err := svc.Reactivate(context.Background(), f.member, "adm", nil, false); !errors.Is(err, service.ErrMemberNotInactive) {
		t.Errorf("pending member: %v, want ErrMemberNotInactive", err)
	}
	if err := svc.Reactivate(context.Background(), "nobody", "adm", nil, false); !errors.Is(err, service.ErrMemberNotFound) {
		t.Errorf("unknown member: %v, want ErrMemberNotFound", err)
	}
}

// Restoring gives the member back its doors and records the restore, and
// each door given back against that door; the member then opens it.
func TestRestore_GivesBackDoorsAndIsAudited(t *testing.T) {
	f := newBranchFixture(t)
	ctx := context.Background()
	svc := service.NewMemberAccessService(f.ma, f.audit)
	if _, err := svc.Archive(ctx, f.member, "adm", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Restore(ctx, "nobody", "adm"); !errors.Is(err, service.ErrMemberNotFound) {
		t.Errorf("unknown member: %v", err)
	}

	res, err := svc.Restore(ctx, f.member, "adm-2")
	if err != nil || res.State != store.MemberStatePendingPermission || !slices.Equal(res.Restored, []string{"door-1"}) {
		t.Fatalf("Restore = %+v, %v", res, err)
	}
	if e := auditFor(t, f.audit, service.ActionMemberRestore, f.member); len(e) != 1 || e[0].ActorUUID != "adm-2" ||
		!strings.Contains(e[0].Details, `"restored_doors":["door-1"]`) {
		t.Errorf("restore entry = %+v", e)
	}
	granted := auditFor(t, f.audit, service.ActionDoorAuthGranted, "door-1")
	if len(granted) != 1 || !strings.Contains(granted[0].Details, `"via":"restore"`) {
		t.Errorf("door grant entries = %+v", granted)
	}
	resp, err := f.svc(nil, nil, nil, memory.NewAccessEventStore()).Decide(ctx, tapDoor1)
	if err != nil || !resp.Granted {
		t.Errorf("restored member at its door: %+v, %v", resp, err)
	}

	if _, err := svc.Restore(ctx, f.member, "adm"); !errors.Is(err, service.ErrMemberNotArchived) {
		t.Errorf("restoring again: %v, want ErrMemberNotArchived", err)
	}
}
