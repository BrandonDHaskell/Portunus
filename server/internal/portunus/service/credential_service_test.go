package service_test

import (
	"context"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

func newCredentialSvc(t *testing.T) (*service.CredentialService, store.CredentialStore) {
	t.Helper()
	conn, writer := openSvcTestDB(t)
	maStore := sqlitestore.NewCredentialStore(conn, writer)
	svc := service.NewCredentialService(maStore, nil)
	return svc, maStore
}

// A card enrolled in the console starts in created, with the policy it was
// given, and waits among the credentials that need a door. There is no approval
// step: granting a door is what moves it on.
func TestEnroll_StartsCreatedAndWaitsForADoor(t *testing.T) {
	svc, _ := newCredentialSvc(t)
	ctx := context.Background()

	days := 30
	rec, err := svc.Enroll(ctx, "admin-001", testHash("enroll"), nil, &days)
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if rec.State != store.CredentialStateCreated || !rec.Enabled || rec.CreatedByUUID != "admin-001" {
		t.Errorf("new credential = state %s enabled %v by %q", rec.State, rec.Enabled, rec.CreatedByUUID)
	}
	if rec.InactivityLimitDays == nil || *rec.InactivityLimitDays != 30 || rec.ActivatedAt != nil {
		t.Errorf("policy = %v, activated %v", rec.InactivityLimitDays, rec.ActivatedAt)
	}

	waiting, err := svc.ListCreated(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].CredentialID != rec.CredentialID {
		t.Errorf("ListCreated = %+v, %v; want the new credential", waiting, err)
	}
}
