package httpapi_test

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

// Hazard #1 cross-path tests for the two admin enrollment paths. Each side
// starts from the input a human or the firmware actually supplies: the admin
// types the colon-formatted UID printed by a reader, and the door later sends
// the same colon-formatted string (server_comm.cpp credential_uid_to_hex).

func TestAdminREST_AttachCredentialByUID_IsGrantedAtDoor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedKnownModule("door-rest")
	member := h.seedActiveMember("dddddddd-0000-4000-8000-000000000001")
	h.grant(member, "door-rest")

	resp := do(t, adminReq(t, http.MethodPost, h.TS.URL+"/admin/v1/members/"+member+"/credential",
		map[string]string{"credential_id": "04:A3:2B:1C"}, h.Admin))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("attach: status %d, want 200", resp.StatusCode)
	}

	got := h.decide("door-rest", "04:A3:2B:1C")
	if !got.Granted {
		t.Fatalf("REST-enrolled credential denied at door: reason=%q", got.Reason)
	}
}

func TestAdminUI_AttachCredentialByUID_IsGrantedAtDoor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedKnownModule("door-ui")
	member := h.seedActiveMember("dddddddd-0000-4000-8000-000000000002")
	h.grant(member, "door-ui")

	resp := h.postForm("/admin/ui/members/"+member+"/credential",
		url.Values{"credential_id": {"04:A3:2B:1C"}}, h.Admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("attach: status %d, want 303", resp.StatusCode)
	}

	got := h.decide("door-ui", "04:A3:2B:1C")
	if !got.Granted {
		t.Fatalf("UI-enrolled credential denied at door: reason=%q", got.Reason)
	}
}

func TestAdminREST_AttachCredential_RejectsBadInput(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	member := h.seedActiveMember("dddddddd-0000-4000-8000-000000000003")

	// A precomputed hash is no longer accepted: only the server may hash.
	precomputed := hex.EncodeToString(service.HashCredentialID([]byte{0x04, 0xA3, 0x2B, 0x1C}, testCredentialHashSecret))

	cases := []struct {
		name string
		body any
	}{
		{"malformed uid", map[string]string{"credential_id": "04-A3-2B-1C"}},
		{"empty uid", map[string]string{"credential_id": ""}},
		{"legacy precomputed hash field", map[string]string{"credential_hash": precomputed}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := do(t, adminReq(t, http.MethodPost, h.TS.URL+"/admin/v1/members/"+member+"/credential", tc.body, h.Admin))
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", resp.StatusCode)
			}
		})
	}
}

// A door grant never brings back an inactive member: REST answers 409
// member_inactive and the UI flashes the way forward, and no row is written.
func TestGrantToInactiveMember_RefusedOverRESTAndUI(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	ctx := context.Background()
	h.seedKnownModule("door-p")
	h.seedDoor("door-q")
	const member = "dddddddd-0000-4000-8000-0000000000aa"
	if err := h.Members.CreateMember(ctx, member, "", nil, nil); err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	h.grant(member, "door-q")
	past := time.Now().Add(-time.Hour)
	if err := h.Members.UpdateMemberPolicy(ctx, member, &past, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Members.InactivateByHardDeadline(ctx, time.Now()); err != nil || len(got) != 1 {
		t.Fatalf("inactivate: %v, %v", got, err)
	}

	resp := h.rest(http.MethodPost, "/admin/v1/doors/door-p/authorizations", map[string]string{"member_uuid": member}, h.Admin)
	expectStatus(t, resp, http.StatusConflict, "member_inactive")

	for _, path := range []string{
		"/admin/ui/members/" + member + "/authorizations",
		"/admin/ui/doors/door-p/authorizations",
	} {
		resp := h.postForm(path, url.Values{"door_id": {"door-p"}, "member_uuid": {member}}, h.Admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "Reactivate") {
			t.Errorf("UI grant %s: status %d location %q, want 303 with a reactivation flash", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	if _, err := h.DoorAuths.GetAuthorization(ctx, member, "door-p"); err == nil {
		t.Fatal("an authorization was written for an inactive member")
	}
}
