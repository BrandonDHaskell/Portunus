package httpapi_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// inactivate makes a credential inactive by a hard expiry an hour ago.
func (h *harness) inactivate(credentialID string) {
	h.t.Helper()
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	if err := h.Credentials.UpdateCredentialPolicy(ctx, credentialID, &past, nil); err != nil {
		h.t.Fatal(err)
	}
	if got, err := h.Credentials.InactivateByHardDeadline(ctx, time.Now()); err != nil || len(got) == 0 {
		h.t.Fatalf("inactivate %s: %v, %v", credentialID, got, err)
	}
}

// Over REST: an inactive credential needs a new expiry decision after a hard
// expiry, then comes back pending; an archived one comes back with its doors.
func TestAdminREST_ReactivateAndRestore(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("front")
	m := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000e1")
	h.grant(m, "front")
	h.inactivate(m)

	path := "/admin/v1/credentials/" + m + "/reactivate"
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{}, h.Admin), http.StatusBadRequest, "new_expiry_required")
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{"expires_at": "2001-01-01T00:00:00Z"}, h.Admin), http.StatusBadRequest, "expiry_in_past")
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{"expires_at": "soon"}, h.Admin), http.StatusBadRequest, "invalid_expires_at")
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{"color": "red"}, h.Admin), http.StatusBadRequest, "bad_json")
	resp := h.rest(http.MethodPost, path, map[string]any{"no_expiry": true}, h.Admin)
	expectStatus(t, resp, http.StatusOK, "")
	var got struct {
		Credential types.CredentialInfo `json:"credential"`
	}
	decodeJSON(t, resp, &got)
	if got.Credential.State != "pending_permission_assignment" || got.Credential.ExpiresAt != "" || got.Credential.InactiveReason != "" {
		t.Fatalf("reactivated credential = %+v", got.Credential)
	}
	h.requireAudit("credential.reactivate", m, h.adminUUID())
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{}, h.Admin), http.StatusConflict, "credential_not_inactive")

	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/restore", nil, h.Admin), http.StatusConflict, "credential_not_archived")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/archive", nil, h.Admin), http.StatusOK, "")
	resp = h.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/restore", nil, h.Admin)
	expectStatus(t, resp, http.StatusOK, "")
	var restored struct {
		State         string   `json:"state"`
		RestoredDoors []string `json:"restored_doors"`
	}
	decodeJSON(t, resp, &restored)
	if restored.State != "pending_permission_assignment" || len(restored.RestoredDoors) != 1 || restored.RestoredDoors[0] != "front" {
		t.Fatalf("restore = %+v", restored)
	}
	h.requireAudit("credential.restore", m, h.adminUUID())
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/credentials/no-such/restore", nil, h.Admin), http.StatusNotFound, "not_found")
}

// The credential page offers Reactivate to an inactive credential and Restore to an
// archived one, only to accounts that hold the permission, and the forms work.
func TestUICredentials_ReactivateAndRestore(t *testing.T) {
	f := newUIFixture(t)
	if err := f.AdminUsers.CreateAdminUser(context.Background(), "uuid-ui-viewer", "victor", "x", "viewer"); err != nil {
		t.Fatal(err)
	}
	m := f.credential
	f.inactivate(m)
	page := "/admin/ui/credentials/" + m

	_, body := f.getPage(page, f.Admin)
	if !strings.Contains(body, `id="reactivate"`) || !strings.Contains(body, "choose a new one, or no expiry") || strings.Contains(body, `id="restore"`) {
		t.Error("an inactive credential's page should offer Reactivate, asking for an expiry")
	}
	if _, body := f.getPage(page, f.loginAs("victor")); strings.Contains(body, `id="reactivate"`) {
		t.Error("a viewer is offered Reactivate")
	}

	f.expectFlash(page+"/reactivate", url.Values{}, page, "error", "choose a new one")
	f.expectFlash(page+"/reactivate", url.Values{"expires_at": {"2099-01-01"}}, page, "success", "reactivated")

	f.expectFlash(page+"/archive", url.Values{}, "/admin/ui/credentials", "success", "archived")
	_, body = f.getPage(page, f.Admin)
	if !strings.Contains(body, `id="restore"`) || !strings.Contains(body, "Revoked: archived") {
		t.Error("an archived credential's page should offer Restore and mark the doors archiving revoked")
	}
	if _, body := f.getPage(page, f.loginAs("olivia")); strings.Contains(body, `id="restore"`) {
		t.Error("an operator is offered Restore, which is admin only")
	}
	f.expectFlash(page+"/restore", url.Values{}, page, "success", "Credential restored with access to front")
}

// credential.reactivate is seeded for admin and operator, credential.restore for admin only.
func TestCredentialRestorePermissionsSeeded(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	for _, tt := range []struct {
		role, perm string
		want       int
	}{
		{"admin", "credential.reactivate", 1}, {"operator", "credential.reactivate", 1}, {"viewer", "credential.reactivate", 0},
		{"admin", "credential.restore", 1}, {"operator", "credential.restore", 0}, {"viewer", "credential.restore", 0},
	} {
		var n int
		if err := h.Conn.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE role_id = ? AND permission = ?`, tt.role, tt.perm).Scan(&n); err != nil || n != tt.want {
			t.Errorf("%s %s: %d, %v; want %d", tt.role, tt.perm, n, err, tt.want)
		}
	}
}
