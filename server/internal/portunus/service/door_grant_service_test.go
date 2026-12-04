package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// newDoorGrantSvc builds a DoorGrantService against an in-memory SQLite DB.
func newDoorGrantSvc(t *testing.T) (
	*service.DoorGrantService,
	store.CredentialStore,
	store.DoorGrantStore,
) {
	t.Helper()
	dbConn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewCredentialStore(dbConn, writer)
	as := sqlitestore.NewDoorGrantStore(dbConn, writer)
	svc := service.NewDoorGrantService(as, ms, nil)

	// Grants reference doors.
	seedDoor(t, dbConn, "woodshop")
	seedDoor(t, dbConn, "laser")
	return svc, ms, as
}

// grantActor returns a GrantActor holding the grant and revoke permissions.
func grantActor() service.GrantActor {
	return service.GrantActor{
		AdminUUID: "admin-uuid",
		Perms: map[string]struct{}{
			permissions.DoorGrantGrant:  {},
			permissions.DoorGrantRevoke: {},
		},
	}
}

// seedActiveCredentialWithAuth creates a credential that holds an authorization for
// the given moduleID, and so can open it (pending_permission_assignment).
func seedActiveCredentialWithAuth(
	t *testing.T,
	ctx context.Context,
	ms store.CredentialStore,
	as store.DoorGrantStore,
	credentialID, moduleID string,
) {
	t.Helper()
	if err := ms.CreateCredential(ctx, credentialID, "", testHash(credentialID), nil, nil); err != nil {
		t.Fatalf("CreateCredential %s: %v", credentialID, err)
	}
	if _, err := as.GrantAuthorization(ctx, credentialID, moduleID, "", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("GrantAuthorization seed %s→%s: %v", credentialID, moduleID, err)
	}
}

func intPtr(n int) *int { return &n }

// ── _any actor ────────────────────────────────────────────────────────────────

func TestDoorGrantService_Grant(t *testing.T) {
	svc, ms, _ := newDoorGrantSvc(t)
	ctx := context.Background()

	target := "credential-target"
	if err := ms.CreateCredential(ctx, target, "", testHash(target), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}

	if err := svc.GrantAuthorization(ctx, grantActor(), target, "woodshop", nil, schedule.Schedule{}); err != nil {
		t.Fatalf("expected success for _any actor, got: %v", err)
	}
}

// ── _held actor: success ──────────────────────────────────────────────────────

// ── _held actor: failure cases ────────────────────────────────────────────────

// ── revoke: symmetric ─────────────────────────────────────────────────────────

func TestDoorGrantService_Revoke(t *testing.T) {
	svc, ms, as := newDoorGrantSvc(t)
	ctx := context.Background()

	target := "target-credential"
	seedActiveCredentialWithAuth(t, ctx, ms, as, target, "woodshop")

	if err := svc.RevokeAuthorization(ctx, grantActor(), target, "woodshop"); err != nil {
		t.Fatalf("expected success for _any revoke, got: %v", err)
	}
}

// ── no permission ─────────────────────────────────────────────────────────────

func TestDoorGrantService_Grant_NoPermission(t *testing.T) {
	svc, ms, _ := newDoorGrantSvc(t)
	ctx := context.Background()

	target := "target-credential"
	if err := ms.CreateCredential(ctx, target, "", testHash(target), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}

	actor := service.GrantActor{AdminUUID: "nobody", Perms: map[string]struct{}{}}
	err := svc.GrantAuthorization(ctx, actor, target, "woodshop", nil, schedule.Schedule{})
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for actor with no permissions, got: %v", err)
	}
}

func TestDoorGrantService_Revoke_NoPermission(t *testing.T) {
	svc, ms, as := newDoorGrantSvc(t)
	ctx := context.Background()

	target := "target-credential"
	seedActiveCredentialWithAuth(t, ctx, ms, as, target, "woodshop")

	actor := service.GrantActor{AdminUUID: "nobody", Perms: map[string]struct{}{}}
	err := svc.RevokeAuthorization(ctx, actor, target, "woodshop")
	if !errors.Is(err, service.ErrGrantOutOfScope) {
		t.Fatalf("expected ErrGrantOutOfScope for actor with no permissions, got: %v", err)
	}
}

// ── grants to unapproved credentials ──────────────────────────────────────────────

// An inactive credential is reactivated, and an archived one restored, before it
// gets a door: a grant is refused, writes no row, and is audited.
func TestDoorGrantService_Grant_InactiveOrArchivedCredentialRefused(t *testing.T) {
	dbConn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewCredentialStore(dbConn, writer)
	as := sqlitestore.NewDoorGrantStore(dbConn, writer)
	audit := sqlitestore.NewAuditStore(dbConn, writer)
	svc := service.NewDoorGrantService(as, ms, audit)
	ctx := context.Background()
	seedModule(t, dbConn, "woodshop")
	seedDoor(t, dbConn, "lab")

	seedActiveCredentialWithAuth(t, ctx, ms, as, "lapsed-1", "lab")
	past := time.Now().Add(-time.Hour)
	if err := ms.UpdateCredentialPolicy(ctx, "lapsed-1", &past, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.InactivateByHardDeadline(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := ms.CreateCredential(ctx, "gone-1", "", testHash("gone-1"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ms.ArchiveCredential(ctx, "gone-1", ""); err != nil {
		t.Fatal(err)
	}

	for credential, want := range map[string]error{"lapsed-1": service.ErrCredentialInactive, "gone-1": service.ErrCredentialArchived} {
		if err := svc.GrantAuthorization(ctx, grantActor(), credential, "woodshop", nil, schedule.Schedule{}); !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", credential, err, want)
		}
		if _, err := as.GetAuthorization(ctx, credential, "woodshop"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: authorization row written (err=%v)", credential, err)
		}
	}
	requireAuditEntry(t, audit, "door_grant.granted", "woodshop")
}

// A credential's first door moves it from created to pending_permission_assignment,
// and losing its last door before it ever scanned moves it back; each change is
// audited as credential.state by the acting account.
func TestDoorGrantService_GrantAndRevokeAuditStateChanges(t *testing.T) {
	dbConn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewCredentialStore(dbConn, writer)
	as := sqlitestore.NewDoorGrantStore(dbConn, writer)
	audit := sqlitestore.NewAuditStore(dbConn, writer)
	svc := service.NewDoorGrantService(as, ms, audit)
	ctx := context.Background()
	seedModule(t, dbConn, "woodshop")

	if err := ms.CreateCredential(ctx, "new-1", "", testHash("new-1"), nil, nil); err != nil {
		t.Fatal(err)
	}
	actor := grantActor()
	if err := svc.GrantAuthorization(ctx, actor, "new-1", "woodshop", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := ms.GetCredential(ctx, "new-1"); rec.State != store.CredentialStatePendingPermission {
		t.Fatalf("after grant: %s", rec.State)
	}
	if err := svc.RevokeAuthorization(ctx, actor, "new-1", "woodshop"); err != nil {
		t.Fatal(err)
	}
	if rec, _ := ms.GetCredential(ctx, "new-1"); rec.State != store.CredentialStateCreated {
		t.Fatalf("after revoke: %s", rec.State)
	}
	rows, err := dbConn.Query(`SELECT details, COALESCE(actor_uuid,'') FROM audit_log WHERE action = 'credential.state' AND resource_id = 'new-1' ORDER BY occurred_at_ms, rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var d, by string
		if err := rows.Scan(&d, &by); err != nil {
			t.Fatal(err)
		}
		if by != actor.AdminUUID {
			t.Errorf("credential.state by %q, want the acting account %q", by, actor.AdminUUID)
		}
		got = append(got, d)
	}
	if len(got) != 2 || !strings.Contains(got[0], `"to":"pending_permission_assignment"`) || !strings.Contains(got[1], `"to":"created"`) {
		t.Errorf("credential.state entries = %v", got)
	}
}

func TestDoorGrantService_Grant_UnknownCredential(t *testing.T) {
	svc, _, _ := newDoorGrantSvc(t)
	err := svc.GrantAuthorization(context.Background(), grantActor(), "no-such-credential", "woodshop", nil, schedule.Schedule{})
	if !errors.Is(err, service.ErrCredentialNotFound) {
		t.Fatalf("got %v, want ErrCredentialNotFound", err)
	}
}
