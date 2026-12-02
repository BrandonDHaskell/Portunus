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

// inactivate makes a member inactive by a hard expiry an hour ago.
func (h *harness) inactivate(memberUUID string) {
	h.t.Helper()
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	if err := h.Members.UpdateMemberPolicy(ctx, memberUUID, &past, nil); err != nil {
		h.t.Fatal(err)
	}
	if got, err := h.Members.InactivateByHardDeadline(ctx, time.Now()); err != nil || len(got) == 0 {
		h.t.Fatalf("inactivate %s: %v, %v", memberUUID, got, err)
	}
}

// Over REST: an inactive member needs a new expiry decision after a hard
// expiry, then comes back pending; an archived one comes back with its doors.
func TestAdminREST_ReactivateAndRestore(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("front")
	m := h.seedActiveMember("dddddddd-0000-4000-8000-0000000000e1")
	h.grant(m, "front")
	h.inactivate(m)

	path := "/admin/v1/members/" + m + "/reactivate"
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{}, h.Admin), http.StatusBadRequest, "new_expiry_required")
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{"expires_at": "2001-01-01T00:00:00Z"}, h.Admin), http.StatusBadRequest, "expiry_in_past")
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{"expires_at": "soon"}, h.Admin), http.StatusBadRequest, "invalid_expires_at")
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{"color": "red"}, h.Admin), http.StatusBadRequest, "bad_json")
	resp := h.rest(http.MethodPost, path, map[string]any{"no_expiry": true}, h.Admin)
	expectStatus(t, resp, http.StatusOK, "")
	var got struct {
		Member types.MemberInfo `json:"member"`
	}
	decodeJSON(t, resp, &got)
	if got.Member.State != "pending_permission_assignment" || got.Member.ExpiresAt != "" || got.Member.InactiveReason != "" {
		t.Fatalf("reactivated member = %+v", got.Member)
	}
	h.requireAudit("member.reactivate", m, h.adminUUID())
	expectStatus(t, h.rest(http.MethodPost, path, map[string]any{}, h.Admin), http.StatusConflict, "member_not_inactive")

	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/members/"+m+"/restore", nil, h.Admin), http.StatusConflict, "member_not_archived")
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/members/"+m+"/archive", nil, h.Admin), http.StatusOK, "")
	resp = h.rest(http.MethodPost, "/admin/v1/members/"+m+"/restore", nil, h.Admin)
	expectStatus(t, resp, http.StatusOK, "")
	var restored struct {
		State         string   `json:"state"`
		RestoredDoors []string `json:"restored_doors"`
	}
	decodeJSON(t, resp, &restored)
	if restored.State != "pending_permission_assignment" || len(restored.RestoredDoors) != 1 || restored.RestoredDoors[0] != "front" {
		t.Fatalf("restore = %+v", restored)
	}
	h.requireAudit("member.restore", m, h.adminUUID())
	expectStatus(t, h.rest(http.MethodPost, "/admin/v1/members/no-such/restore", nil, h.Admin), http.StatusNotFound, "not_found")
}

// The member page offers Reactivate to an inactive member and Restore to an
// archived one, only to accounts that hold the permission, and the forms work.
func TestUIMembers_ReactivateAndRestore(t *testing.T) {
	f := newUIFixture(t)
	if err := f.AdminUsers.CreateAdminUser(context.Background(), "uuid-ui-viewer", "victor", "x", "viewer"); err != nil {
		t.Fatal(err)
	}
	m := f.member
	f.inactivate(m)
	page := "/admin/ui/members/" + m

	_, body := f.getPage(page, f.Admin)
	if !strings.Contains(body, `id="reactivate"`) || !strings.Contains(body, "choose a new one, or no expiry") || strings.Contains(body, `id="restore"`) {
		t.Error("an inactive member's page should offer Reactivate, asking for an expiry")
	}
	if _, body := f.getPage(page, f.loginAs("victor")); strings.Contains(body, `id="reactivate"`) {
		t.Error("a viewer is offered Reactivate")
	}

	f.expectFlash(page+"/reactivate", url.Values{}, page, "error", "choose a new one")
	f.expectFlash(page+"/reactivate", url.Values{"expires_at": {"2099-01-01"}}, page, "success", "reactivated")

	f.expectFlash(page+"/archive", url.Values{}, "/admin/ui/members", "success", "archived")
	_, body = f.getPage(page, f.Admin)
	if !strings.Contains(body, `id="restore"`) || !strings.Contains(body, "Revoked: archived") {
		t.Error("an archived member's page should offer Restore and mark the doors archiving revoked")
	}
	if _, body := f.getPage(page, f.loginAs("olivia")); strings.Contains(body, `id="restore"`) {
		t.Error("an operator is offered Restore, which is admin only")
	}
	f.expectFlash(page+"/restore", url.Values{}, page, "success", "Member restored with access to front")
}

// member.reactivate is seeded for admin and operator, member.restore for admin only.
func TestMemberRestorePermissionsSeeded(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	for _, tt := range []struct {
		role, perm string
		want       int
	}{
		{"admin", "member.reactivate", 1}, {"operator", "member.reactivate", 1}, {"viewer", "member.reactivate", 0},
		{"admin", "member.restore", 1}, {"operator", "member.restore", 0}, {"viewer", "member.restore", 0},
	} {
		var n int
		if err := h.Conn.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE role_id = ? AND permission = ?`, tt.role, tt.perm).Scan(&n); err != nil || n != tt.want {
			t.Errorf("%s %s: %d, %v; want %d", tt.role, tt.perm, n, err, tt.want)
		}
	}
}
