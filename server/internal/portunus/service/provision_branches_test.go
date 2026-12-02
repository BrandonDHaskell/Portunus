package service_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// staleLookupStore never finds the member's card, the view an enrollment
// racing a concurrent enrollment of the same card would get. The sponsor is
// still found.
type staleLookupStore struct{ store.MemberAccessStore }

func (s staleLookupStore) GetMemberByCredential(ctx context.Context, h []byte) (*store.MemberAccessRecord, error) {
	if bytes.Equal(h, service.HashCredentialID(sponsorUID, testSecret)) {
		return s.MemberAccessStore.GetMemberByCredential(ctx, h)
	}
	return nil, store.ErrNotFound
}

type provFixture struct {
	conn  *sql.DB
	ms    store.MemberAccessStore
	doors store.DoorAuthorizationStore
	audit store.AuditStore
}

var (
	sponsorUID = []byte{0x04, 0x5A, 0x5A, 0x01}
	provUID    = []byte{0x04, 0x55, 0x66, 0x77}
)

const sponsorMember = "5a5a5a5a-0000-4000-8000-000000000001"

// newProvFixture has a PEU, a door "front", and an active sponsor whose card
// is sponsorUID.
func newProvFixture(t *testing.T) provFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	seedModule(t, conn, testModuleID)
	seedDoor(t, conn, "front")
	f := provFixture{
		conn:  conn,
		ms:    sqlitestore.NewMemberAccessStore(conn, w),
		doors: sqlitestore.NewDoorAuthorizationStore(conn, w),
		audit: sqlitestore.NewAuditStore(conn, w),
	}
	f.member(t, sponsorMember, sponsorUID, store.MemberStateActive)
	return f
}

// member enrolls a member with a card and moves it to state through the real
// transitions.
func (f provFixture) member(t *testing.T, id string, uid []byte, state store.MemberState) {
	t.Helper()
	ctx := context.Background()
	if err := f.ms.CreateMember(ctx, id, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.ms.AttachCredential(ctx, id, service.HashCredentialID(uid, testSecret)); err != nil {
		t.Fatal(err)
	}
	if state == store.MemberStateCreated {
		return
	}
	if _, err := f.doors.GrantAuthorization(ctx, id, "front", "", nil); err != nil {
		t.Fatal(err)
	}
	switch state {
	case store.MemberStatePendingPermission:
	case store.MemberStateActive:
		if _, err := f.ms.RecordGrantedAccess(ctx, id, time.Now()); err != nil {
			t.Fatal(err)
		}
	case store.MemberStateInactive:
		days := 1
		if err := f.ms.UpdateMemberPolicy(ctx, id, nil, &days); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ms.RecordGrantedAccess(ctx, id, time.Now().Add(-72*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got, err := f.ms.InactivateByInactivity(ctx, time.Now()); err != nil || len(got) != 1 {
			t.Fatalf("inactivate %s: %v, %v", id, got, err)
		}
	case store.MemberStateArchived:
		if _, err := f.ms.ArchiveMember(ctx, id, "", false); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("member %s: unknown state %s", id, state)
	}
}

func (f provFixture) svc(ms store.MemberAccessStore) *service.ProvisionService {
	if ms == nil {
		ms = f.ms
	}
	reg := service.NewDeviceRegistry(memory.NewDeviceStore([]string{testModuleID}))
	return service.NewProvisionService(reg, ms, memory.NewAccessEventStore(), testSecret, f.audit)
}

func (f provFixture) provision(t *testing.T, req types.ProvisionCredentialRequest) types.ProvisionCredentialResponse {
	t.Helper()
	resp, err := f.svc(nil).Provision(context.Background(), req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return resp
}

// lastAudit returns the newest audit entry and its details.
func (f provFixture) lastAudit(t *testing.T) (store.AuditEntry, map[string]any) {
	t.Helper()
	entries, err := f.audit.ListAuditEntries(context.Background(), 1)
	if err != nil || len(entries) == 0 {
		t.Fatalf("no audit entry: %v", err)
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(entries[0].Details), &d); err != nil {
		t.Fatalf("details %q: %v", entries[0].Details, err)
	}
	return entries[0], d
}

func TestProvision_Validation(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()
	if _, err := f.svc(nil).Provision(ctx, types.ProvisionCredentialRequest{ModuleID: " ", CredentialUID: provUID}); !errors.Is(err, service.ErrInvalidModuleID) {
		t.Errorf("blank module: %v", err)
	}
	if _, err := f.svc(nil).Provision(ctx, types.ProvisionCredentialRequest{ModuleID: testModuleID, SponsorUID: sponsorUID}); !errors.Is(err, service.ErrProvisionCredentialUIDRequired) {
		t.Errorf("empty uid: %v", err)
	}
	if _, err := f.svc(nil).Provision(ctx, sponsorReq(sponsorUID, make([]byte, 11))); !errors.Is(err, service.ErrProvisionCredentialUIDRequired) {
		t.Errorf("11-byte uid: %v", err)
	}
}

func TestProvision_UnknownModule_CreatesNothing(t *testing.T) {
	f := newProvFixture(t)
	resp := f.provision(t, types.ProvisionCredentialRequest{ModuleID: "ghost", SponsorUID: sponsorUID, CredentialUID: provUID})
	if resp.Known || resp.OK || resp.MemberUUID != "" {
		t.Fatalf("unknown module response = %+v", resp)
	}
	if _, err := f.ms.GetMemberByCredential(context.Background(), service.HashCredentialID(provUID, testSecret)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a member was created for an unknown module")
	}
}

// An active sponsor enrolls a new card: a member in created, with the
// canonical hash of the raw UID (hazard #1), the sponsor and the PEU
// recorded, audited with the sponsor as the actor.
func TestProvision_SponsorEnrollsNewCard(t *testing.T) {
	f := newProvFixture(t)
	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusEnrolled || resp.MemberUUID == "" {
		t.Fatalf("enroll = %+v", resp)
	}
	rec, err := f.ms.GetMember(context.Background(), resp.MemberUUID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec.CredentialHash, service.HashCredentialID(provUID, testSecret)) {
		t.Fatal("stored hash is not HashCredentialID(rawUID, secret)")
	}
	if rec.State != store.MemberStateCreated || rec.SponsoredByUUID != sponsorMember || rec.EnrolledAtModuleID != testModuleID {
		t.Fatalf("enrolled member = %+v", rec)
	}
	e, d := f.lastAudit(t)
	if e.Action != service.ActionMemberSponsorEnroll || e.ActorType != store.ActorTypeMember || e.ActorUUID != sponsorMember ||
		e.ResourceID != resp.MemberUUID || e.Result != "success" || d["module_id"] != testModuleID {
		t.Fatalf("audit entry = %+v %v", e, d)
	}
}

// A sponsor brings back a member that went inactive from no recent scans,
// with its doors; it is let in again until its next scan makes it active.
func TestProvision_SponsorReactivatesLapsedMember(t *testing.T) {
	f := newProvFixture(t)
	const lapsed = "5a5a5a5a-0000-4000-8000-0000000000a1"
	f.member(t, lapsed, provUID, store.MemberStateInactive)

	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusReactivated || resp.MemberUUID != lapsed {
		t.Fatalf("reactivate = %+v", resp)
	}
	if rec, _ := f.ms.GetMember(context.Background(), lapsed); rec.State != store.MemberStatePendingPermission || rec.InactiveReason != "" {
		t.Fatalf("after reactivation = %+v", rec)
	}
	if _, ok, _ := f.doors.HasActiveAuthorization(context.Background(), lapsed, "front"); !ok {
		t.Error("the member's door did not come back with it")
	}
	if e, _ := f.lastAudit(t); e.Action != service.ActionMemberSponsorReactivate || e.ActorUUID != sponsorMember || e.Result != "success" {
		t.Fatalf("audit entry = %+v", e)
	}
}

// Every refusal says why, changes nothing, and is audited as a failure.
func TestProvision_SponsorRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name       string
		setup      func(t *testing.T, f provFixture)
		req        types.ProvisionCredentialRequest
		wantStatus types.ProvisionStatus
		wantReason string
	}{
		{"no sponsor (old firmware)", nil, sponsorReq(nil, provUID), types.ProvisionStatusUnauthorized, "sponsor_required"},
		{"same card twice", nil, sponsorReq(sponsorUID, sponsorUID), types.ProvisionStatusUnauthorized, "same_card"},
		{"unknown sponsor", nil, sponsorReq([]byte{0x04, 0xEE}, provUID), types.ProvisionStatusSponsorNotActive, "sponsor_unknown"},
		{"pending sponsor", func(t *testing.T, f provFixture) {
			f.member(t, "s-pending", []byte{0x04, 0x01}, store.MemberStatePendingPermission)
		}, sponsorReq([]byte{0x04, 0x01}, provUID), types.ProvisionStatusSponsorNotActive, "sponsor_not_active"},
		{"disabled sponsor", func(t *testing.T, f provFixture) {
			if err := f.ms.SetEnabled(ctx, sponsorMember, false); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusSponsorNotActive, "sponsor_not_active"},
		{"member after a hard expiry", func(t *testing.T, f provFixture) {
			f.member(t, "m-hard", provUID, store.MemberStatePendingPermission)
			past := time.Now().Add(-time.Hour)
			if err := f.ms.UpdateMemberPolicy(ctx, "m-hard", &past, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := f.ms.InactivateByHardDeadline(ctx, time.Now()); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusNotReactivatable, "hard_expiry"},
		{"lapsed member whose expiry then passed", func(t *testing.T, f provFixture) {
			f.member(t, "m-exp", provUID, store.MemberStateInactive)
			past := time.Now().Add(-time.Hour)
			days := 1
			if err := f.ms.UpdateMemberPolicy(ctx, "m-exp", &past, &days); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusNotReactivatable, "expiry_passed"},
		{"disabled lapsed member", func(t *testing.T, f provFixture) {
			f.member(t, "m-off", provUID, store.MemberStateInactive)
			if err := f.ms.SetEnabled(ctx, "m-off", false); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusNotReactivatable, "member_disabled"},
		{"archived member", func(t *testing.T, f provFixture) {
			f.member(t, "m-gone", provUID, store.MemberStateArchived)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicateInactive, "duplicate_inactive"},
		{"member waiting for a door", func(t *testing.T, f provFixture) {
			f.member(t, "m-new", provUID, store.MemberStateCreated)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicatePending, "duplicate_pending"},
		{"member not scanned yet", func(t *testing.T, f provFixture) {
			f.member(t, "m-pend", provUID, store.MemberStatePendingPermission)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicatePending, "duplicate_pending"},
		{"active member", func(t *testing.T, f provFixture) {
			f.member(t, "m-act", provUID, store.MemberStateActive)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicateActive, "duplicate_active"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newProvFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			before, _ := f.ms.GetMemberByCredential(ctx, service.HashCredentialID(provUID, testSecret))
			resp := f.provision(t, tt.req)
			if resp.Status != tt.wantStatus || resp.MemberUUID != "" {
				t.Fatalf("got %+v, want %s and no member", resp, tt.wantStatus)
			}
			after, _ := f.ms.GetMemberByCredential(ctx, service.HashCredentialID(provUID, testSecret))
			if (before == nil) != (after == nil) || (before != nil && before.State != after.State) {
				t.Errorf("a refusal changed the member: %+v -> %+v", before, after)
			}
			e, d := f.lastAudit(t)
			if e.Result != "failure" || d["reason"] != tt.wantReason || e.ActorType != store.ActorTypeMember {
				t.Errorf("audit = %+v %v, want a failure for %s", e, d, tt.wantReason)
			}
		})
	}
}

// Two enrollments of one card racing each other: the loser reports a
// duplicate, and no member is left behind without its card.
func TestProvision_ConcurrentEnrollment_NoOrphan(t *testing.T) {
	f := newProvFixture(t)
	first := f.provision(t, sponsorReq(sponsorUID, provUID))
	if first.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("first enrollment: %+v", first)
	}
	resp, err := f.svc(staleLookupStore{f.ms}).Provision(context.Background(), sponsorReq(sponsorUID, provUID))
	if err != nil || resp.Status != types.ProvisionStatusDuplicatePending {
		t.Fatalf("racing enrollment = %+v, %v; want duplicate_pending", resp, err)
	}
	var n int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM member_access WHERE credential_hash IS NULL`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d members without a card, %v", n, err)
	}
}

// Hazard #1 end to end through the sponsor flow: the PEU sends raw UID bytes
// (provisioning_fsm.cpp, server_comm.cpp), the door sends the colon-formatted
// UID string; once the enrolled member is granted the door, the tap is let in.
func TestProvision_SponsorEnrolledCard_IsGrantedAtTheDoor(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()

	// ── Firmware side: the PEU's two scans, as raw bytes ──
	memberCard := []byte{0x04, 0xA3, 0x2B, 0x1C}
	resp := f.provision(t, sponsorReq(sponsorUID, memberCard))
	if resp.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("enroll = %+v", resp)
	}
	// ── End firmware side ──

	if _, err := f.doors.GrantAuthorization(ctx, resp.MemberUUID, testModuleID, "adm", nil); err != nil {
		t.Fatal(err)
	}
	access := service.NewAccessService(service.NewDeviceRegistry(memory.NewDeviceStore([]string{testModuleID})),
		service.AccessPolicy{}, memory.NewAccessEventStore())
	access.SetMemberAccessStore(f.ms)
	access.SetDoorAuthStore(f.doors)
	access.SetCredentialHashSecret(testSecret)
	if err := access.Validate(); err != nil {
		t.Fatal(err)
	}
	got, err := access.Decide(ctx, types.AccessRequest{ModuleID: testModuleID, CredentialID: "04:A3:2B:1C"})
	if err != nil || !got.Granted {
		t.Fatalf("door decision for the sponsored card = %+v, %v; want granted", got, err)
	}
}
