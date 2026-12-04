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

func TestAdminREST_EnrollByUID_IsGrantedAtDoor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedKnownModule("door-rest")

	resp := do(t, adminReq(t, http.MethodPost, h.TS.URL+"/admin/v1/credentials",
		map[string]string{"card_uid": "04:A3:2B:1C"}, h.Admin))
	if resp.StatusCode != http.StatusCreated {
		resp.Body.Close()
		t.Fatalf("enroll: status %d, want 201", resp.StatusCode)
	}
	var created struct {
		Credential struct {
			UUID string `json:"credential_id"`
		} `json:"credential"`
	}
	decodeJSON(t, resp, &created)
	h.grant(created.Credential.UUID, "door-rest")

	got := h.decide("door-rest", "04:A3:2B:1C")
	if !got.Granted {
		t.Fatalf("REST-enrolled credential denied at door: reason=%q", got.Reason)
	}
}

func TestAdminUI_EnrollByUID_IsGrantedAtDoor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedKnownModule("door-ui")

	resp := h.postForm("/admin/ui/credentials", url.Values{"card_uid": {"04:A3:2B:1C"}}, h.Admin)
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/admin/ui/credentials/") || strings.Contains(loc, "ft=error") {
		t.Fatalf("enroll: status %d location %q, want 303 to the new credential", resp.StatusCode, loc)
	}
	credential := strings.SplitN(strings.TrimPrefix(loc, "/admin/ui/credentials/"), "?", 2)[0]
	h.grant(credential, "door-ui")

	got := h.decide("door-ui", "04:A3:2B:1C")
	if !got.Granted {
		t.Fatalf("UI-enrolled credential denied at door: reason=%q", got.Reason)
	}
}

func TestAdminREST_Enroll_RejectsBadInput(t *testing.T) {
	h := newHarness(t, harnessOptions{})

	// A precomputed hash is never accepted: only the server may hash.
	precomputed := hex.EncodeToString(service.HashCardUID([]byte{0x04, 0xA3, 0x2B, 0x1C}, testCredentialHashSecret))

	cases := []struct {
		name string
		body any
	}{
		{"malformed uid", map[string]string{"card_uid": "04-A3-2B-1C"}},
		{"empty uid", map[string]string{"card_uid": ""}},
		{"precomputed hash field", map[string]string{"credential_hash": precomputed}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := do(t, adminReq(t, http.MethodPost, h.TS.URL+"/admin/v1/credentials", tc.body, h.Admin))
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status %d, want 400", resp.StatusCode)
			}
		})
	}
}

// A door grant never brings back an inactive credential: REST answers 409
// credential_inactive and the UI flashes the way forward, and no row is written.
func TestGrantToInactiveCredential_RefusedOverRESTAndUI(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	ctx := context.Background()
	h.seedKnownModule("door-p")
	h.seedDoor("door-q")
	const credential = "dddddddd-0000-4000-8000-0000000000aa"
	if err := h.Credentials.CreateCredential(ctx, credential, "", testHash(credential), nil, nil); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	h.grant(credential, "door-q")
	past := time.Now().Add(-time.Hour)
	if err := h.Credentials.UpdateCredentialPolicy(ctx, credential, &past, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Credentials.InactivateByHardDeadline(ctx, time.Now()); err != nil || len(got) != 1 {
		t.Fatalf("inactivate: %v, %v", got, err)
	}

	resp := h.rest(http.MethodPost, "/admin/v1/doors/door-p/grants", map[string]string{"credential_id": credential}, h.Admin)
	expectStatus(t, resp, http.StatusConflict, "credential_inactive")

	for _, path := range []string{
		"/admin/ui/credentials/" + credential + "/grants",
		"/admin/ui/doors/door-p/grants",
	} {
		resp := h.postForm(path, url.Values{"door_id": {"door-p"}, "credential_id": {credential}}, h.Admin)
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "Reactivate") {
			t.Errorf("UI grant %s: status %d location %q, want 303 with a reactivation flash", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	if _, err := h.DoorGrants.GetAuthorization(ctx, credential, "door-p"); err == nil {
		t.Fatal("an authorization was written for an inactive credential")
	}
}
