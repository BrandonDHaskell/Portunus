package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var tempPasswordRe = regexp.MustCompile(`id="temp-password" type="text" class="font-mono grow" value="([0-9a-f]+)"`)

func TestUIResetPassword(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	old := f.loginAs("olivia") // an operator with a session to end

	// The button is offered on another account's page, not on one's own.
	if _, body := f.getPage("/admin/ui/users/"+f.operatorUUID, f.Admin); !strings.Contains(body, `id="reset-password"`) {
		t.Error("no Reset password on another account's page")
	}
	if _, body := f.getPage("/admin/ui/users/"+f.adminUUID(), f.Admin); strings.Contains(body, `id="reset-password"`) {
		t.Error("Reset password offered on the admin's own page")
	}

	resp := f.postForm("/admin/ui/users/"+f.operatorUUID+"/reset-password", nil, f.Admin)
	defer resp.Body.Close()
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Location") != "" {
		t.Fatalf("reset: status %d, Location %q; want 200 with the page, no redirect", resp.StatusCode, resp.Header.Get("Location"))
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", cc)
	}
	m := tempPasswordRe.FindStringSubmatch(body)
	if m == nil || len(m[1]) < 32 {
		t.Fatalf("no temporary password on the page: %.300s", body)
	}
	pw := m[1]

	if r, _ := f.getPage("/admin/ui/", old); r.StatusCode != http.StatusSeeOther {
		t.Errorf("the operator's old session still works: status %d", r.StatusCode)
	}
	if strings.Contains(f.Logs.String(), pw) {
		t.Error("the temporary password was logged")
	}
	entries, _ := f.Audit.ListAuditEntries(ctx, 100)
	for _, e := range entries {
		if strings.Contains(e.Details, pw) {
			t.Errorf("the temporary password is in the %s audit entry", e.Action)
		}
	}
	if got := f.auditFor("admin_user.password_reset", f.operatorUUID); len(got) != 1 || got[0].Result != "success" {
		t.Errorf("reset audit = %+v", got)
	}

	// The temporary password signs in and forces a change.
	if resp := f.restLogin("olivia", pw); resp.StatusCode != http.StatusOK {
		t.Errorf("sign-in with the temporary password: status %d", resp.StatusCode)
	}
	rec, _ := f.AdminUsers.GetAdminUserByUUID(ctx, f.operatorUUID)
	if !rec.MustChangePW {
		t.Error("the reset account is not forced to change its password")
	}
}

func TestUIResetPassword_Refused(t *testing.T) {
	f := newUIFixture(t)
	own := "/admin/ui/users/" + f.adminUUID() + "/reset-password"
	f.expectFlash(own, url.Values{}, "/admin/ui/users/"+f.adminUUID(), "error", "Change Password")

	// A role that can reset passwords but holds fewer permissions than admin.
	editor := f.sessionWith([]string{"admin_user.reset_password", "admin_user.list"}, false)
	resp := f.postForm("/admin/ui/users/"+f.adminUUID()+"/reset-password", nil, editor)
	resp.Body.Close()
	if dest, msg, kind := flashOf(t, resp); dest != "/admin/ui/users/"+f.adminUUID() || kind != "error" || !strings.Contains(msg, "holds permissions you do not") {
		t.Errorf("outranked reset: %s %q %s", dest, msg, kind)
	}
	if resp := f.restLogin("admin", testAdminPassword); resp.StatusCode != http.StatusOK {
		t.Errorf("a refused reset changed the admin's password: status %d", resp.StatusCode)
	}
}

// Editing accounts does not include resetting their passwords (Q13): a
// role with admin_user.edit alone neither sees the reset form nor can post it.
func TestUIResetPassword_NeedsItsOwnPermission(t *testing.T) {
	f := newUIFixture(t)
	editor := f.sessionWith([]string{"admin_user.edit", "admin_user.list"}, false)
	if _, body := f.getPage("/admin/ui/users/"+f.operatorUUID, editor); strings.Contains(body, `id="reset-password"`) {
		t.Error("the reset form shows without admin_user.reset_password")
	}
	resp := f.postForm("/admin/ui/users/"+f.operatorUUID+"/reset-password", nil, editor)
	resp.Body.Close()
	if dest, msg, _ := flashOf(t, resp); dest != "/admin/ui/" || !strings.Contains(msg, "Insufficient permissions") {
		t.Errorf("reset with admin_user.edit only: %s %q", dest, msg)
	}
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
