package httpapi_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// The first sponsor on a new database, from the console alone: create a
// credential with the card's UID, grant a door, activate it, and that card can
// sponsor at a PEU with no scan at a door first.
func TestAdminREST_ActivateBootstrapsASponsor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("front")
	h.seedPEU("pm-0000000000b1")
	m := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000a1")
	h.enroll(m, "04:5A:5A:02")
	path := "/admin/v1/credentials/" + m + "/activate"

	expectStatus(t, h.rest(http.MethodPost, path, nil, h.Admin), http.StatusConflict, "credential_not_pending")
	h.grant(m, "front")
	resp := h.rest(http.MethodPost, path, nil, h.Admin)
	expectStatus(t, resp, http.StatusOK, "")
	var got struct {
		Credential types.CredentialInfo `json:"credential"`
	}
	decodeJSON(t, resp, &got)
	if got.Credential.State != "active" || got.Credential.ActivatedAt == "" || got.Credential.LastAccessAt != "" {
		t.Fatalf("activated credential = %+v", got.Credential)
	}
	h.requireAudit("credential.activate", m, h.adminUUID())
	expectStatus(t, h.rest(http.MethodPost, path, nil, h.Admin), http.StatusConflict, "credential_not_pending")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/no-such/activate", nil, h.Admin), http.StatusNotFound, "not_found")

	presp := h.device("/v1/provision_credential", protoCT, mustProto(t, &pb.ProvisionCredentialRequest{
		ModuleId: "pm-0000000000b1", SponsorCredentialUid: []byte{0x04, 0x5A, 0x5A, 0x02}, CredentialUid: []byte{0x04, 0xA3, 0x2B, 0x1D},
	}), "")
	if presp.StatusCode != http.StatusOK {
		t.Fatalf("provision status %d", presp.StatusCode)
	}
	var prov pb.ProvisionCredentialResponse
	readProtoResp(t, presp, &prov)
	if prov.GetStatus() != pb.ProvisionStatus_PROVISION_STATUS_ENROLLED || prov.GetCredentialId() == "" {
		t.Fatalf("an activated credential could not sponsor: %+v", &prov)
	}
}

// A pending credential whose only grant has expired is refused: it has no door.
func TestAdminREST_ActivateNeedsAnActiveDoor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("front")
	m := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000a2")
	h.grant(m, "front")
	if _, err := h.Conn.Exec(`UPDATE door_grants SET expires_at_ms = 1 WHERE credential_id = ?`, m); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/activate", nil, h.Admin), http.StatusConflict, "credential_no_active_door")
}

// The credential page offers Activate to a pending credential, only to accounts that
// hold credential.activate, and the form works.
func TestUICredentials_Activate(t *testing.T) {
	f := newUIFixture(t)
	if err := f.AdminUsers.CreateAdminUser(context.Background(), "uuid-ui-viewer", "victor", "x", "viewer"); err != nil {
		t.Fatal(err)
	}
	page := "/admin/ui/credentials/" + f.pending
	if _, body := f.getPage(page, f.Admin); strings.Contains(body, `id="activate"`) {
		t.Error("a created credential (no door) is offered Activate")
	}
	f.expectFlash(page+"/activate", url.Values{}, page, "error", "waiting for its first scan")

	f.grant(f.pending, "front")
	if _, body := f.getPage(page, f.Admin); !strings.Contains(body, `id="activate"`) {
		t.Error("a pending credential's page should offer Activate")
	}
	if _, body := f.getPage(page, f.loginAs("victor")); strings.Contains(body, `id="activate"`) {
		t.Error("a viewer is offered Activate")
	}
	if _, body := f.getPage(page, f.loginAs("olivia")); !strings.Contains(body, `id="activate"`) {
		t.Error("an operator should be offered Activate")
	}
	f.expectFlash(page+"/activate", url.Values{}, page, "success", "Credential activated")
	if _, body := f.getPage(page, f.Admin); strings.Contains(body, `id="activate"`) {
		t.Error("an active credential is still offered Activate")
	}
}

// credential.activate is seeded for admin and operator, not viewer.
func TestCredentialActivatePermissionSeeded(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	for role, want := range map[string]int{"admin": 1, "operator": 1, "viewer": 0} {
		var n int
		if err := h.Conn.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE role_id = ? AND permission = 'credential.activate'`, role).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d, %v; want %d", role, n, err, want)
		}
	}
}
