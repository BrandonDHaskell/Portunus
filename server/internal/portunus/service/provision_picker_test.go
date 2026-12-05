package service_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// pickerFixture is the provisioning fixture with the sponsor holding three
// doors: front (from the fixture), "Workshop" and "Annex".
func pickerFixture(t *testing.T) provFixture {
	t.Helper()
	f := newProvFixture(t)
	ctx := context.Background()
	for _, d := range []struct{ id, name string }{{"workshop", "Workshop"}, {"annex", "Annex"}} {
		mustExecSvc(t, f.conn, `INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES (?, ?, 0, 0)`, d.id, d.name)
		if _, err := f.doors.GrantAuthorization(ctx, sponsorCredential, d.id, "", nil, schedule.Schedule{}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f provFixture) list(t *testing.T) types.SponsorDoorsResponse {
	t.Helper()
	resp, err := f.svc(nil).SponsorDoors(context.Background(), types.SponsorDoorsRequest{ModuleID: testModuleID, SponsorUID: sponsorUID})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// The picker lists the sponsor's live doors by name, with a digest of the
// list; the names the PEU shows are what the mask refers to.
func TestSponsorDoors_ListsByName(t *testing.T) {
	f := pickerFixture(t)
	resp := f.list(t)
	if !resp.Known || resp.Status != types.SponsorDoorsOK || len(resp.DoorsDigest) != 16 || resp.Truncated {
		t.Fatalf("resp = %+v", resp)
	}
	// seedDoor names a door after its ID: "front".
	if got := strings.Join(resp.DoorNames, ","); got != "Annex,Workshop,front" {
		t.Fatalf("names = %s, want Annex,Workshop,front (by name)", got)
	}
}

// Only a commissioned PEU and an active sponsor get a list.
func TestSponsorDoors_Refusals(t *testing.T) {
	f := pickerFixture(t)
	svc := f.svc(nil)
	ctx := context.Background()
	if r, err := svc.SponsorDoors(ctx, types.SponsorDoorsRequest{ModuleID: "pm-0000000000ff", SponsorUID: sponsorUID}); err != nil || r.Known {
		t.Errorf("unknown PEU: %+v, %v", r, err)
	}
	if r, err := svc.SponsorDoors(ctx, types.SponsorDoorsRequest{ModuleID: testModuleID, SponsorUID: provUID}); err != nil || r.Status != types.SponsorDoorsSponsorNotActive || len(r.DoorNames) != 0 {
		t.Errorf("unknown sponsor card: %+v, %v", r, err)
	}
	if _, err := svc.SponsorDoors(ctx, types.SponsorDoorsRequest{ModuleID: "door-001", SponsorUID: sponsorUID}); err == nil {
		t.Error("a non-chip module ID got a list")
	}
}

// A name longer than the PEU can show is cut on a UTF-8 boundary.
func TestSponsorDoors_LongNamesCut(t *testing.T) {
	f := newProvFixture(t)
	long := strings.Repeat("é", 20) // 40 bytes
	mustExecSvc(t, f.conn, `UPDATE doors SET name = ? WHERE door_id = 'front'`, long)
	names := f.list(t).DoorNames
	if len(names) != 1 || len(names[0]) > service.MaxSponsorDoorNameLen || !strings.HasPrefix(long, names[0]) || len(names[0])%2 != 0 {
		t.Fatalf("names = %q", names)
	}
}

func (f provFixture) pickReq(mask uint32, digest []byte) types.ProvisionCredentialRequest {
	r := sponsorReq(sponsorUID, provUID)
	r.DoorMask, r.DoorsDigest = mask, digest
	return r
}

// The new card gets exactly the picked doors (audit Q12).
func TestProvision_PickedDoorsOnly(t *testing.T) {
	f := pickerFixture(t)
	list := f.list(t)
	resp := f.provision(t, f.pickReq(0b101, list.DoorsDigest)) // Annex and front
	if resp.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("status = %s (%s)", resp.Status, resp.Detail)
	}
	grants, err := f.doors.ListByCredential(context.Background(), resp.CredentialID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range grants {
		got = append(got, g.DoorID)
	}
	if strings.Join(got, ",") != "annex,front" && strings.Join(got, ",") != "front,annex" {
		t.Fatalf("copied doors = %v, want annex and front", got)
	}
	e, d := f.lastAudit(t)
	if e.Action != service.ActionCredentialSponsorEnroll || d["picked"] != true {
		t.Fatalf("enroll entry = %+v %v", e, d)
	}
}

// A list that changed since the PEU showed it refuses the enrollment and
// creates nothing, so the sponsor never hands on a door they did not see.
func TestProvision_PickRefusedWhenDoorsChanged(t *testing.T) {
	f := pickerFixture(t)
	list := f.list(t)
	if _, err := f.doors.RevokeAuthorization(context.Background(), sponsorCredential, "workshop", ""); err != nil {
		t.Fatal(err)
	}
	if resp := f.provision(t, f.pickReq(0b001, list.DoorsDigest)); resp.Status != types.ProvisionStatusDoorsChanged || resp.CredentialID != "" {
		t.Fatalf("after a revoke: %+v", resp)
	}
	if _, err := f.ms.GetCredentialByHash(context.Background(), service.HashCardUID(provUID, testSecret)); err == nil {
		t.Fatal("a credential was created from a stale list")
	}
	fresh := f.list(t)
	if resp := f.provision(t, f.pickReq(0b01, fresh.DoorsDigest)); resp.Status != types.ProvisionStatusEnrolled {
		t.Fatalf("with a fresh list: %+v", resp)
	}
}

// A pick that chooses nothing, or a row past the list, is refused.
func TestProvision_InvalidPicks(t *testing.T) {
	f := pickerFixture(t)
	digest := f.list(t).DoorsDigest
	for _, mask := range []uint32{0, 1 << 3, 1 << 31} {
		if resp := f.provision(t, f.pickReq(mask, digest)); resp.Status != types.ProvisionStatusUnauthorized {
			t.Errorf("mask %b: %+v", mask, resp)
		}
	}
	if _, err := f.ms.GetCredentialByHash(context.Background(), service.HashCardUID(provUID, testSecret)); err == nil {
		t.Fatal("an invalid pick created a credential")
	}
}

// Without a pick, every door is still copied, as for a PEU with no screen.
func TestProvision_NoPickCopiesAll(t *testing.T) {
	f := pickerFixture(t)
	resp := f.provision(t, sponsorReq(sponsorUID, provUID))
	grants, err := f.doors.ListByCredential(context.Background(), resp.CredentialID)
	if err != nil || len(grants) != 3 {
		t.Fatalf("copied %d doors, err %v; want all 3", len(grants), err)
	}
}

// More doors than a mask can address: the first 32 are listed and marked
// truncated, and a door rename changes the digest.
func TestSponsorDoors_TruncatedAndRename(t *testing.T) {
	f := newProvFixture(t)
	ctx := context.Background()
	for i := 0; i < store.MaxSponsorDoors; i++ {
		id := fmt.Sprintf("d%02d", i)
		mustExecSvc(t, f.conn, `INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES (?, ?, 0, 0)`, id, id)
		if _, err := f.doors.GrantAuthorization(ctx, sponsorCredential, id, "", nil, schedule.Schedule{}); err != nil {
			t.Fatal(err)
		}
	}
	resp := f.list(t)
	if len(resp.DoorNames) != store.MaxSponsorDoors || !resp.Truncated {
		t.Fatalf("%d names, truncated %v; want %d and true", len(resp.DoorNames), resp.Truncated, store.MaxSponsorDoors)
	}
	mustExecSvc(t, f.conn, `UPDATE doors SET name = 'd00-renamed' WHERE door_id = 'd00'`)
	if again := f.list(t); string(again.DoorsDigest) == string(resp.DoorsDigest) {
		t.Fatal("a rename left the digest unchanged")
	}
}
