package service_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// staleLookupStore never finds the credential's card, the view an enrollment
// racing a concurrent enrollment of the same card would get. The sponsor is
// still found.
type staleLookupStore struct{ store.CredentialStore }

func (s staleLookupStore) GetCredentialByHash(ctx context.Context, h []byte) (*store.CredentialRecord, error) {
	if bytes.Equal(h, service.HashCardUID(sponsorUID, testSecret)) {
		return s.CredentialStore.GetCredentialByHash(ctx, h)
	}
	return nil, store.ErrNotFound
}

type provFixture struct {
	conn  *sql.DB
	ms    store.CredentialStore
	doors store.DoorGrantStore
	audit store.AuditStore
}

var (
	sponsorUID = []byte{0x04, 0x5A, 0x5A, 0x01}
	provUID    = []byte{0x04, 0x55, 0x66, 0x77}
)

const sponsorCredential = "5a5a5a5a-0000-4000-8000-000000000001"

// newProvFixture has a PEU, a door "front", and an active sponsor whose card
// is sponsorUID.
func newProvFixture(t *testing.T) provFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	seedModule(t, conn, testModuleID)
	seedDoor(t, conn, "front")
	f := provFixture{
		conn:  conn,
		ms:    sqlitestore.NewCredentialStore(conn, w),
		doors: sqlitestore.NewDoorGrantStore(conn, w),
		audit: sqlitestore.NewAuditStore(conn, w),
	}
	f.credential(t, sponsorCredential, sponsorUID, store.CredentialStateActive)
	return f
}

// credential enrolls a credential with a card and moves it to state through the real
// transitions.
func (f provFixture) credential(t *testing.T, id string, uid []byte, state store.CredentialState) {
	t.Helper()
	ctx := context.Background()
	if err := f.ms.CreateCredential(ctx, id, "", service.HashCardUID(uid, testSecret), nil, nil); err != nil {
		t.Fatal(err)
	}
	if state == store.CredentialStateCreated {
		return
	}
	if _, err := f.doors.GrantAuthorization(ctx, id, "front", "", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}
	switch state {
	case store.CredentialStatePendingPermission:
	case store.CredentialStateActive:
		if _, err := f.ms.RecordGrantedAccess(ctx, id, time.Now()); err != nil {
			t.Fatal(err)
		}
	case store.CredentialStateInactive:
		days := 1
		if err := f.ms.UpdateCredentialPolicy(ctx, id, nil, &days); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ms.RecordGrantedAccess(ctx, id, time.Now().Add(-72*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got, err := f.ms.InactivateByInactivity(ctx, time.Now()); err != nil || len(got) != 1 {
			t.Fatalf("inactivate %s: %v, %v", id, got, err)
		}
	case store.CredentialStateArchived:
		if _, err := f.ms.ArchiveCredential(ctx, id, ""); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("credential %s: unknown state %s", id, state)
	}
}

func (f provFixture) svc(ms store.CredentialStore) *service.ProvisionService {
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
	// Every reply must decode on the PEU (GRPC-CON-01).
	if len(resp.Detail) > service.MaxProvisionDetailLen {
		t.Errorf("detail %q is %d bytes; the PEU decodes at most %d", resp.Detail, len(resp.Detail), service.MaxProvisionDetailLen)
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
	resp := f.provision(t, types.ProvisionCredentialRequest{ModuleID: "pm-00000000dead", SponsorUID: sponsorUID, CredentialUID: provUID})
	if resp.Known || resp.OK || resp.CredentialID != "" {
		t.Fatalf("unknown module response = %+v", resp)
	}
	if _, err := f.ms.GetCredentialByHash(context.Background(), service.HashCardUID(provUID, testSecret)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a credential was created for an unknown module")
	}
}

// An active sponsor enrolls a new card: a credential with the canonical hash
// of the raw UID (hazard #1), the sponsor and the PEU recorded, and the
// sponsor's door, so it waits for its first scan; audited with the sponsor
// as the actor.
func TestProvision_SponsorEnrollsNewCard(t *testing.T) {
	f := newProvFixture(t)
	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusEnrolled || resp.CredentialID == "" {
		t.Fatalf("enroll = %+v", resp)
	}
	rec, err := f.ms.GetCredential(context.Background(), resp.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec.CredentialHash, service.HashCardUID(provUID, testSecret)) {
		t.Fatal("stored hash is not HashCardUID(rawUID, secret)")
	}
	if rec.State != store.CredentialStatePendingPermission || rec.SponsoredByCredentialID != sponsorCredential || rec.EnrolledAtModuleID != testModuleID {
		t.Fatalf("enrolled credential = %+v", rec)
	}
	e, d := f.lastAudit(t)
	if e.Action != service.ActionCredentialSponsorEnroll || e.ActorType != store.ActorTypeCredential || e.ActorUUID != sponsorCredential ||
		e.ResourceID != resp.CredentialID || e.Result != "success" || d["module_id"] != testModuleID {
		t.Fatalf("audit entry = %+v %v", e, d)
	}
}

// A sponsor brings back a credential that went inactive from no recent scans,
// with its doors; it is let in again until its next scan makes it active.
// Only an account brings back a lapsed credential (audit Q11): at a PEU an
// inactive card is refused, whatever the sponsor, and nothing changes.
func TestProvision_InactiveCredentialNeedsAnAccount(t *testing.T) {
	f := newProvFixture(t)
	const lapsed = "5a5a5a5a-0000-4000-8000-0000000000a1"
	f.credential(t, lapsed, provUID, store.CredentialStateInactive)

	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusNotReactivatable || resp.CredentialID != "" {
		t.Fatalf("inactive card at a PEU = %+v, want not_reactivatable", resp)
	}
	if rec, _ := f.ms.GetCredential(context.Background(), lapsed); rec.State != store.CredentialStateInactive {
		t.Fatalf("credential changed state at a PEU: %+v", rec)
	}
	e, d := f.lastAudit(t)
	if e.Action != service.ActionCredentialSponsorEnroll || e.ActorUUID != sponsorCredential || e.Result != "failure" || d["reason"] != "credential_inactive" {
		t.Fatalf("audit entry = %+v %v", e, d)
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
			f.credential(t, "s-pending", []byte{0x04, 0x01}, store.CredentialStatePendingPermission)
		}, sponsorReq([]byte{0x04, 0x01}, provUID), types.ProvisionStatusSponsorNotActive, "sponsor_not_active"},
		{"archived sponsor", func(t *testing.T, f provFixture) {
			if _, err := f.ms.ArchiveCredential(ctx, sponsorCredential, ""); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusSponsorNotActive, "sponsor_not_active"},
		{"credential after a hard expiry", func(t *testing.T, f provFixture) {
			f.credential(t, "m-hard", provUID, store.CredentialStatePendingPermission)
			past := time.Now().Add(-time.Hour)
			if err := f.ms.UpdateCredentialPolicy(ctx, "m-hard", &past, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := f.ms.InactivateByHardDeadline(ctx, time.Now()); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusNotReactivatable, "credential_inactive"},
		{"lapsed credential whose expiry then passed", func(t *testing.T, f provFixture) {
			f.credential(t, "m-exp", provUID, store.CredentialStateInactive)
			past := time.Now().Add(-time.Hour)
			days := 1
			if err := f.ms.UpdateCredentialPolicy(ctx, "m-exp", &past, &days); err != nil {
				t.Fatal(err)
			}
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusNotReactivatable, "credential_inactive"},
		{"archived credential", func(t *testing.T, f provFixture) {
			f.credential(t, "m-gone", provUID, store.CredentialStateArchived)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicateInactive, "duplicate_inactive"},
		{"credential waiting for a door", func(t *testing.T, f provFixture) {
			f.credential(t, "m-new", provUID, store.CredentialStateCreated)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicatePending, "duplicate_pending"},
		{"credential not scanned yet", func(t *testing.T, f provFixture) {
			f.credential(t, "m-pend", provUID, store.CredentialStatePendingPermission)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicatePending, "duplicate_pending"},
		{"active credential", func(t *testing.T, f provFixture) {
			f.credential(t, "m-act", provUID, store.CredentialStateActive)
		}, sponsorReq(sponsorUID, provUID), types.ProvisionStatusDuplicateActive, "duplicate_active"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newProvFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			before, _ := f.ms.GetCredentialByHash(ctx, service.HashCardUID(provUID, testSecret))
			resp := f.provision(t, tt.req)
			if resp.Status != tt.wantStatus || resp.CredentialID != "" {
				t.Fatalf("got %+v, want %s and no credential", resp, tt.wantStatus)
			}
			after, _ := f.ms.GetCredentialByHash(ctx, service.HashCardUID(provUID, testSecret))
			if (before == nil) != (after == nil) || (before != nil && before.State != after.State) {
				t.Errorf("a refusal changed the credential: %+v -> %+v", before, after)
			}
			e, d := f.lastAudit(t)
			if e.Result != "failure" || d["reason"] != tt.wantReason || e.ActorType != store.ActorTypeCredential {
				t.Errorf("audit = %+v %v, want a failure for %s", e, d, tt.wantReason)
			}
		})
	}
}

// Two enrollments of one card racing each other: the loser reports a
// duplicate, and no credential is left behind without its card.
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
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM credentials WHERE credential_hash IS NULL`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d credentials without a card, %v", n, err)
	}
}

// Hazard #1 end to end through the sponsor flow: the PEU sends raw UID bytes
// (provisioning_fsm.cpp, server_comm.cpp), the door sends the colon-formatted
// UID string; once the enrolled credential is granted the door, the tap is let in.
func TestProvision_SponsorEnrolledCard_IsGrantedAtTheDoor(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()

	// ── Firmware side: the PEU's two scans, as raw bytes ──
	credentialCard := []byte{0x04, 0xA3, 0x2B, 0x1C}
	resp := f.provision(t, sponsorReq(sponsorUID, credentialCard))
	if resp.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("enroll = %+v", resp)
	}
	// ── End firmware side ──

	if _, err := f.doors.GrantAuthorization(ctx, resp.CredentialID, testModuleID, "adm", nil, schedule.Schedule{}); err != nil {
		t.Fatal(err)
	}
	access := service.NewAccessService(service.NewDeviceRegistry(memory.NewDeviceStore([]string{testModuleID})),
		service.AccessPolicy{}, memory.NewAccessEventStore())
	access.SetCredentialStore(f.ms)
	access.SetDoorGrantStore(f.doors)
	access.SetTimeZone(time.UTC)
	access.SetCredentialHashSecret(testSecret)
	if err := access.Validate(); err != nil {
		t.Fatal(err)
	}
	got, err := access.Decide(ctx, types.AccessRequest{ModuleID: testModuleID, CardUID: "04:A3:2B:1C"})
	if err != nil || !got.Granted {
		t.Fatalf("door decision for the sponsored card = %+v, %v; want granted", got, err)
	}
}

// A sponsored card gets a copy of each of the sponsor's active, unexpired
// grants on a door in service, with the sponsor's schedule and expiry, and
// nothing more: a sponsor never hands out more than it holds.
func TestProvision_SponsorCopiesOnlyItsOwnLiveDoors(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()
	for _, d := range []string{"lab", "old-lab", "shop", "closet"} {
		seedDoor(t, f.conn, d)
	}
	start, dur := 18*60, 240
	evenings := schedule.Schedule{Applies: true}
	evenings.Days[2] = schedule.Day{On: true, StartMinute: &start, DurationMinutes: &dur}
	later := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Millisecond)
	past := time.Now().Add(-time.Hour)
	// The sponsor holds "front" (fixture, 24/7) and "lab" (evenings, until
	// later); its "old-lab" grant expired, "shop" was revoked, and "closet"
	// is a retired door.
	for _, g := range []struct {
		door  string
		exp   *time.Time
		sched schedule.Schedule
	}{{"lab", &later, evenings}, {"old-lab", &past, schedule.Schedule{}}, {"shop", nil, schedule.Schedule{}}, {"closet", nil, schedule.Schedule{}}} {
		if _, err := f.doors.GrantAuthorization(ctx, sponsorCredential, g.door, "adm", g.exp, g.sched); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.doors.RevokeAuthorization(ctx, sponsorCredential, "shop", "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conn.Exec(`UPDATE doors SET retired_at_ms = 1 WHERE door_id = 'closet'`); err != nil {
		t.Fatal(err)
	}

	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("enroll = %+v", resp)
	}
	grants, err := f.doors.ListByCredential(ctx, resp.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]store.DoorGrantRecord{}
	for _, g := range grants {
		got[g.DoorID] = g
	}
	if len(got) != 2 || got["front"].DoorID == "" || got["lab"].DoorID == "" {
		t.Fatalf("copied doors = %v, want front and lab only", got)
	}
	lab := got["lab"]
	if lab.Schedule.String() != evenings.String() || lab.ExpiresAt == nil || !lab.ExpiresAt.Equal(later) {
		t.Errorf("lab copy: schedule %q expiry %v; want the sponsor's %q and %v", lab.Schedule, lab.ExpiresAt, evenings, later)
	}
	if lab.GrantedByCredentialID != sponsorCredential || lab.GrantedByUUID != "" {
		t.Errorf("lab copy granted by account %q / credential %q, want the sponsor", lab.GrantedByUUID, lab.GrantedByCredentialID)
	}
	if got["front"].Schedule.Applies {
		t.Error("front copy gained a schedule the sponsor does not have")
	}

	entries := auditTrail(t, f.audit)
	var copies int
	var doors any
	for _, e := range entries {
		if e.Action == service.ActionDoorGrantGranted && e.ActorUUID == sponsorCredential {
			copies++
		}
		if e.Action == service.ActionCredentialSponsorEnroll && e.Result == "success" {
			var d map[string]any
			_ = json.Unmarshal([]byte(e.Details), &d)
			doors = d["doors"]
		}
	}
	if copies != 2 || fmt.Sprint(doors) != "[front lab]" {
		t.Errorf("audit: %d door_grant.granted by the sponsor, sponsor_enroll doors %v; want 2 and [front lab]", copies, doors)
	}
}

// A copied grant ends no later than the sponsor's grant or the sponsor's own
// credential, whichever is first (audit Q12): a sponsor never hands out access
// that outlives its own.
func TestProvision_CopiedGrantEndsWithTheSponsor(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()
	for _, d := range []string{"lab", "shop"} {
		seedDoor(t, f.conn, d)
	}
	sponsorEnds := time.Now().Add(10 * 24 * time.Hour).UTC().Truncate(time.Millisecond)
	if err := f.ms.UpdateCredentialPolicy(ctx, sponsorCredential, &sponsorEnds, nil); err != nil {
		t.Fatal(err)
	}
	labEnds := time.Now().Add(3 * 24 * time.Hour).UTC().Truncate(time.Millisecond)
	shopEnds := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Millisecond)
	for door, exp := range map[string]time.Time{"lab": labEnds, "shop": shopEnds} {
		if _, err := f.doors.GrantAuthorization(ctx, sponsorCredential, door, "adm", &exp, schedule.Schedule{}); err != nil {
			t.Fatal(err)
		}
	}

	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	if resp.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("enroll = %+v", resp)
	}
	grants, err := f.doors.ListByCredential(ctx, resp.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]time.Time{
		"front": sponsorEnds, // sponsor grant has no expiry: the sponsor's own
		"lab":   labEnds,     // the sponsor's grant ends first
		"shop":  sponsorEnds, // the sponsor ends before its grant
	}
	if len(grants) != len(want) {
		t.Fatalf("copied %d grants, want %d", len(grants), len(want))
	}
	for _, g := range grants {
		if g.ExpiresAt == nil || !g.ExpiresAt.Equal(want[g.DoorID]) {
			t.Errorf("%s copy expires %v, want %v", g.DoorID, g.ExpiresAt, want[g.DoorID])
		}
	}
	rec, _ := f.ms.GetCredential(ctx, resp.CredentialID)
	if rec.ExpiresAt != nil || rec.InactivityLimitDays != nil {
		t.Errorf("new credential's own limits = %v, %v; want unset, for an account", rec.ExpiresAt, rec.InactivityLimitDays)
	}
}
