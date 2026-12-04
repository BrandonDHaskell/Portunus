package service_test

// CredentialService lifecycle operations, each checked at the door: the
// point of disabling or archiving a credential is that the card stops working.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
)

func (f branchFixture) door(t *testing.T) doorDecision {
	t.Helper()
	resp, err := f.svc(nil, nil, nil, memory.NewAccessEventStore()).Decide(context.Background(), tapDoor1)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	return doorDecision{resp.Granted, resp.Reason}
}

type doorDecision struct {
	granted bool
	reason  string
}

func TestCredentialLifecycle_DisableEnable(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewCredentialService(f.ma, nil)
	ctx := context.Background()

	if err := ms.Disable(ctx, f.credential, "test-admin"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if d := f.door(t); d.granted || d.reason != "credential_disabled" {
		t.Fatalf("disabled credential at door: %+v", d)
	}
	if err := ms.Enable(ctx, f.credential, "test-admin"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if d := f.door(t); !d.granted {
		t.Fatalf("re-enabled credential denied: %+v", d)
	}
}

func TestCredentialLifecycle_ArchiveIsPermanentAtTheDoor(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewCredentialService(f.ma, nil)
	ctx := context.Background()

	if _, err := ms.Archive(ctx, f.credential, "admin-1"); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	rec, err := ms.GetCredential(ctx, f.credential)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != store.CredentialStateArchived || rec.ArchivedAt == nil || rec.ArchivedByUUID != "admin-1" {
		t.Fatalf("archive not recorded: %+v", rec)
	}
	if d := f.door(t); d.granted || d.reason != "credential_archived" {
		t.Fatalf("archived credential at door: %+v", d)
	}

	// Neither enabling nor a policy edit brings an archived credential back.
	if err := ms.Enable(ctx, f.credential, "test-admin"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	if err := ms.UpdateCredentialPolicy(ctx, f.credential, nil, intPtr(365), "test-admin"); err != nil {
		t.Fatalf("UpdateCredentialPolicy: %v", err)
	}
	if d := f.door(t); d.granted {
		t.Fatalf("archived credential granted after enable/policy edit: %+v", d)
	}
}

func TestCredentialLifecycle_UpdateCredentialPolicy(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewCredentialService(f.ma, nil)
	ctx := context.Background()

	exp := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Millisecond)
	if err := ms.UpdateCredentialPolicy(ctx, f.credential, &exp, intPtr(14), "test-admin"); err != nil {
		t.Fatalf("UpdateCredentialPolicy: %v", err)
	}
	rec, _ := ms.GetCredential(ctx, f.credential)
	if rec.ExpiresAt == nil || !rec.ExpiresAt.Equal(exp) || rec.InactivityLimitDays == nil || *rec.InactivityLimitDays != 14 {
		t.Fatalf("policy not stored: expires=%v inactivity=%v", rec.ExpiresAt, rec.InactivityLimitDays)
	}

	if err := ms.UpdateCredentialPolicy(ctx, f.credential, nil, nil, "test-admin"); err != nil {
		t.Fatalf("clear policy: %v", err)
	}
	rec, _ = ms.GetCredential(ctx, f.credential)
	if rec.ExpiresAt != nil || rec.InactivityLimitDays != nil {
		t.Fatalf("policy not cleared: expires=%v inactivity=%v", rec.ExpiresAt, rec.InactivityLimitDays)
	}
}

func TestCredentialLifecycle_ErrorMapping(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewCredentialService(f.ma, nil)
	ctx := context.Background()

	calls := map[string]func(uuid string) error{
		"Disable": func(u string) error { return ms.Disable(ctx, u, "test-admin") },
		"Enable":  func(u string) error { return ms.Enable(ctx, u, "test-admin") },
		"Archive": func(u string) error { _, err := ms.Archive(ctx, u, ""); return err },
		"UpdateCredentialPolicy": func(u string) error {
			return ms.UpdateCredentialPolicy(ctx, u, nil, nil, "test-admin")
		},
	}
	for name, call := range calls {
		if err := call("  "); !errors.Is(err, service.ErrCredentialIDRequired) {
			t.Errorf("%s(blank): got %v, want ErrCredentialIDRequired", name, err)
		}
		if err := call("no-such-credential"); !errors.Is(err, service.ErrCredentialNotFound) {
			t.Errorf("%s(unknown): got %v, want ErrCredentialNotFound", name, err)
		}
	}

	if _, err := ms.GetCredential(ctx, "no-such-credential"); !errors.Is(err, service.ErrCredentialNotFound) {
		t.Errorf("GetCredential(unknown): got %v", err)
	}
	if _, err := ms.Enroll(ctx, "test-admin", nil, nil, nil); !errors.Is(err, service.ErrCredentialHashRequired) {
		t.Errorf("Enroll(nil hash): got %v", err)
	}
}

func TestCredentialLifecycle_ProvisionAndLists(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewCredentialService(f.ma, nil)
	ctx := context.Background()

	rec, err := ms.Enroll(ctx, "admin-1", testHash("enroll"), nil, intPtr(30))
	if err != nil {
		t.Fatalf("Enroll: %v", err)
	}
	if rec.State != store.CredentialStateCreated || rec.CreatedByUUID != "admin-1" || len(rec.CredentialID) != 36 {
		t.Fatalf("provisioned credential = %+v", rec)
	}

	all, err := ms.ListCredentials(ctx)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListCredentials: %d credentials, err %v; want 2", len(all), err)
	}
	waiting, err := ms.ListCreated(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].CredentialID != rec.CredentialID {
		t.Fatalf("ListCreated = %+v, err %v; want only the new credential (the fixture's has a door)", waiting, err)
	}
}

// A door grant never brings an archived credential back: it is refused, and the
// credential stays archived.
func TestCredentialLifecycle_GrantRefusesArchived(t *testing.T) {
	f := newBranchFixture(t)
	ms := service.NewCredentialService(f.ma, nil)
	auth := service.NewDoorGrantService(f.mo, f.ma, nil)
	ctx := context.Background()

	if _, err := ms.Archive(ctx, f.credential, "admin-1"); err != nil {
		t.Fatal(err)
	}
	if err := auth.GrantAuthorization(ctx, grantActor(), f.credential, "door-1", nil, schedule.Schedule{}); !errors.Is(err, service.ErrCredentialArchived) {
		t.Fatalf("granting an archived credential: got %v, want ErrCredentialArchived", err)
	}
	if rec, _ := ms.GetCredential(ctx, f.credential); rec.State != store.CredentialStateArchived {
		t.Fatalf("archived credential's state became %q", rec.State)
	}
}
