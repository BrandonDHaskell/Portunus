package httpapi_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/devicesig"
)

// A PEU's door list over HTTP is signed over exactly the names it carries,
// so the PEU can refuse a list it did not get from the server; a picked
// enrollment then copies only the chosen door.
func TestHTTPSponsorDoors_SignedAndPicked(t *testing.T) {
	h := newHarness(t, harnessOptions{HMACSecret: deviceSecret, ReplayWindow: time.Minute})
	const peu = "pm-000000000001"
	h.seedPEU(peu)
	sponsor := h.seedActiveSponsor("04:5A:5A:01")
	h.seedDoor("annex")
	h.grant(sponsor, "annex")

	nonce := []byte("0123456789abcdef")
	body, _ := json.Marshal(map[string]any{
		"module_id": peu, "sponsor_credential_uid": base64.StdEncoding.EncodeToString([]byte{0x04, 0x5A, 0x5A, 0x01}),
		"nonce": base64.StdEncoding.EncodeToString(nonce), "requested_at": time.Now().UTC().Format(time.RFC3339),
	})
	resp := h.device("/v1/sponsor_doors", "application/json", body, signBody(deviceSecret, body))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var got struct {
		Status      string   `json:"status"`
		DoorNames   []string `json:"door_names"`
		DoorsDigest []byte   `json:"doors_digest"`
		Truncated   bool     `json:"truncated"`
	}
	decodeJSON(t, resp, &got)
	if got.Status != "ok" || len(got.DoorNames) != 2 || got.DoorNames[0] != "annex" {
		t.Fatalf("list = %+v", got)
	}
	want := devicesig.SponsorDoorsResponseSig(deviceSecret, peu, nonce, int32(pb.SponsorDoorsStatus_SPONSOR_DOORS_STATUS_OK),
		got.DoorsDigest, got.Truncated, got.DoorNames)
	if sig := resp.Header.Get("X-Portunus-Sig"); sig == "" || sig != want {
		t.Fatalf("X-Portunus-Sig = %q, want %q", sig, want)
	}

	pick, _ := json.Marshal(map[string]any{
		"module_id": peu, "sponsor_credential_uid": base64.StdEncoding.EncodeToString([]byte{0x04, 0x5A, 0x5A, 0x01}),
		"credential_uid": base64.StdEncoding.EncodeToString([]byte{0x04, 0xA3, 0x2B, 0x1C}),
		"nonce":          base64.StdEncoding.EncodeToString([]byte("fedcba9876543210")),
		"requested_at":   time.Now().UTC().Format(time.RFC3339),
		"door_mask":      1, "doors_digest": base64.StdEncoding.EncodeToString(got.DoorsDigest),
	})
	presp := h.device("/v1/provision_credential", "application/json", pick, signBody(deviceSecret, pick))
	var prov struct {
		Status       string `json:"status"`
		CredentialID string `json:"credential_id"`
	}
	decodeJSON(t, presp, &prov)
	if prov.Status != "enrolled" {
		t.Fatalf("picked enrollment = %+v", prov)
	}
	grants, err := h.DoorGrants.ListByCredential(t.Context(), prov.CredentialID)
	if err != nil || len(grants) != 1 || grants[0].DoorID != "annex" {
		t.Fatalf("copied grants = %+v, %v; want only annex", grants, err)
	}
}
