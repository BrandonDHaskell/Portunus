package service_test

import (
	"context"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

func newMemberSvc(t *testing.T) (*service.MemberAccessService, store.MemberAccessStore) {
	t.Helper()
	conn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewMemberAccessStore(conn, writer)
	svc := service.NewMemberAccessService(maStore, nil)
	return svc, maStore
}

// A member made in the console starts in created, with the policy it was
// given, and waits among the members that need a door. There is no approval
// step: granting a door is what moves it on.
func TestProvisionMember_StartsCreatedAndWaitsForADoor(t *testing.T) {
	svc, _ := newMemberSvc(t)
	ctx := context.Background()

	days := 30
	rec, err := svc.ProvisionMember(ctx, "admin-001", nil, &days)
	if err != nil {
		t.Fatalf("ProvisionMember: %v", err)
	}
	if rec.State != store.MemberStateCreated || !rec.Enabled || rec.CreatedByUUID != "admin-001" {
		t.Errorf("new member = state %s enabled %v by %q", rec.State, rec.Enabled, rec.CreatedByUUID)
	}
	if rec.InactivityLimitDays == nil || *rec.InactivityLimitDays != 30 || rec.ActivatedAt != nil {
		t.Errorf("policy = %v, activated %v", rec.InactivityLimitDays, rec.ActivatedAt)
	}

	waiting, err := svc.ListCreated(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].UUID != rec.UUID {
		t.Errorf("ListCreated = %+v, %v; want the new member", waiting, err)
	}
}
