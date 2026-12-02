package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// submit posts a UI form and returns the redirect destination, flash text and
// flash type.
func (f uiFixture) submit(path string, form url.Values) (dest, msg, kind string) {
	f.t.Helper()
	resp := f.postForm(path, form, f.Admin)
	resp.Body.Close()
	return flashOf(f.t, resp)
}

func (f uiFixture) expectFlash(path string, form url.Values, wantDest, wantKind, wantMsg string) {
	f.t.Helper()
	dest, msg, kind := f.submit(path, form)
	if dest != wantDest || kind != wantKind || !strings.Contains(msg, wantMsg) {
		f.t.Errorf("POST %s: -> %s [%s] %q; want %s [%s] containing %q", path, dest, kind, msg, wantDest, wantKind, wantMsg)
	}
}

func (f uiFixture) expect404(path string, form url.Values) {
	f.t.Helper()
	resp := f.postForm(path, form, f.Admin)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		f.t.Errorf("POST %s: status %d, want 404", path, resp.StatusCode)
	}
}

func (f uiFixture) memberRec(uuid string) *store.MemberAccessRecord {
	f.t.Helper()
	rec, err := f.Members.GetMember(context.Background(), uuid)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

// ── members ──────────────────────────────────────────────────────────────────

func TestUIMembers_ProvisionApproveEdit(t *testing.T) {
	f := newUIFixture(t)

	f.expectFlash("/admin/ui/members", url.Values{"expires_at": {"31/12/2030"}}, "/admin/ui/members/new", "error", "Invalid expiry date")
	f.expectFlash("/admin/ui/members", url.Values{"inactivity_limit_days": {"0"}}, "/admin/ui/members/new", "error", "positive number")

	dest, _, kind := f.submit("/admin/ui/members", url.Values{"inactivity_limit_days": {"30"}})
	newUUID := strings.TrimPrefix(dest, "/admin/ui/members/")
	if kind != "success" || newUUID == dest || f.memberRec(newUUID).ProvisioningStatus != store.ProvisioningStatusPendingAuthorization {
		t.Fatalf("provision -> %s [%s]", dest, kind)
	}

	approve := "/admin/ui/members/" + newUUID + "/approve"
	f.expectFlash(approve, url.Values{}, "/admin/ui/members/"+newUUID, "error", "Inactivity limit is required")
	f.expectFlash(approve, url.Values{"inactivity_limit_days": {"-3"}}, "/admin/ui/members/"+newUUID, "error", "positive number")
	f.expectFlash(approve, url.Values{"inactivity_limit_days": {"30"}, "expires_at": {"tomorrow"}}, "/admin/ui/members/"+newUUID, "error", "Invalid expiry date")
	f.expectFlash(approve, url.Values{"inactivity_limit_days": {"30"}}, "/admin/ui/members/"+newUUID, "success", "approved")
	if rec := f.memberRec(newUUID); rec.ProvisioningStatus != store.ProvisioningStatusActive || rec.ActivatedAt == nil {
		t.Fatalf("approve not stored: %+v", rec)
	}
	f.expectFlash(approve, url.Values{"inactivity_limit_days": {"30"}}, "/admin/ui/members/"+newUUID, "error", "not pending")
	f.expect404("/admin/ui/members/no-such/approve", url.Values{"inactivity_limit_days": {"30"}})

	edit := "/admin/ui/members/" + newUUID + "/edit"
	f.expectFlash(edit, url.Values{"expires_at": {"2030-13-01"}}, edit, "error", "Invalid expiry date")
	f.expectFlash(edit, url.Values{"expires_at": {"2030-06-01"}, "inactivity_limit_days": {"60"}}, "/admin/ui/members/"+newUUID, "success", "Member updated")
	rec := f.memberRec(newUUID)
	if rec.ExpiresAt == nil || rec.ExpiresAt.Format("2006-01-02") != "2030-06-01" || rec.InactivityLimitDays == nil || *rec.InactivityLimitDays != 60 {
		t.Fatalf("policy not stored: expires=%v inactivity=%v", rec.ExpiresAt, rec.InactivityLimitDays)
	}
}

func TestUIMembers_DisableEnableArchiveAtTheDoor(t *testing.T) {
	f := newUIFixture(t)
	base := "/admin/ui/members/" + f.member

	f.expectFlash(base+"/disable", nil, base, "success", "disabled")
	if d := f.decide("ac-0000000000a1", "04:A3:2B:1C"); d.Granted || d.Reason != "member_disabled" {
		t.Fatalf("after UI disable: %+v", d)
	}
	f.expectFlash(base+"/enable", nil, base, "success", "enabled")
	if d := f.decide("ac-0000000000a1", "04:A3:2B:1C"); !d.Granted {
		t.Fatalf("after UI enable: %+v", d)
	}
	f.expectFlash(base+"/archive", nil, "/admin/ui/members", "success", "archived")
	if d := f.decide("ac-0000000000a1", "04:A3:2B:1C"); d.Granted || d.Reason != "member_archived" {
		t.Fatalf("after UI archive: %+v", d)
	}
	for _, action := range []string{"disable", "enable", "archive"} {
		f.expect404("/admin/ui/members/no-such/"+action, nil)
	}
}

func TestUIMembers_GrantRevokeFromMemberPage(t *testing.T) {
	f := newUIFixture(t)
	f.seedKnownModule("side")
	base := "/admin/ui/members/" + f.member

	f.expectFlash(base+"/authorizations", url.Values{"door_id": {"side"}, "expires_at": {"soon"}}, base, "error", "Invalid expiry date")
	f.expectFlash(base+"/authorizations", url.Values{"door_id": {"nowhere"}}, base, "error", "Door not found")
	f.expectFlash(base+"/authorizations", url.Values{"door_id": {"side"}}, base, "success", "granted")
	if d := f.decide("side", "04:A3:2B:1C"); !d.Granted {
		t.Fatalf("UI grant not effective at the door: %+v", d)
	}
	f.expectFlash(base+"/authorizations", url.Values{"door_id": {"side"}}, base, "error", "already exists")

	f.expectFlash(base+"/authorizations/side/revoke", nil, base, "success", "revoked")
	if d := f.decide("side", "04:A3:2B:1C"); d.Granted {
		t.Fatalf("UI revoke not effective at the door: %+v", d)
	}
	f.expectFlash(base+"/authorizations/side/revoke", nil, base, "error", "No active authorization")
}

// ── modules and doors ────────────────────────────────────────────────────────

func TestUIModules_CommissionDetailsRevoke(t *testing.T) {
	f := newUIFixture(t)
	f.discover("ac-0000000000a9")
	f.discover("pm-0000000000c9")
	m9 := "/admin/ui/modules/ac-0000000000a9"

	f.expectFlash(m9+"/commission", url.Values{}, m9, "error", "Select a door")
	f.expectFlash(m9+"/commission", url.Values{"door_id": {"front"}, "display_name": {"Side"}}, m9, "success", "commissioned")
	f.expectFlash(m9+"/commission", url.Values{"door_id": {"front"}}, m9, "error", "already commissioned")
	f.expect404("/admin/ui/modules/ac-00000000dead/commission", url.Values{"door_id": {"front"}})
	f.discover("door-legacy")
	f.expectFlash("/admin/ui/modules/door-legacy/commission", url.Values{"door_id": {"front"}}, "/admin/ui/modules/door-legacy", "error", "chip-derived ID")

	peu := "/admin/ui/modules/pm-0000000000c9"
	// The commission form asks only what the ID's type needs: a location for
	// a PEU, a door for an access control unit. Neither asks for a type.
	_, peuForm := f.getPage(peu, f.Admin)
	if c := commissionCard(t, peuForm); !strings.Contains(c, `name="location"`) || strings.Contains(c, `name="door_id"`) || strings.Contains(c, `name="module_type"`) {
		t.Errorf("PEU commission form should ask for a location only:\n%s", c)
	}
	f.discover("ac-0000000000aa")
	_, acuForm := f.getPage("/admin/ui/modules/ac-0000000000aa", f.Admin)
	if c := commissionCard(t, acuForm); !strings.Contains(c, `name="door_id"`) || strings.Contains(c, `name="location"`) || strings.Contains(c, `name="module_type"`) {
		t.Errorf("ACU commission form should ask for a door only:\n%s", c)
	}
	f.expectFlash(peu+"/commission", url.Values{"door_id": {"front"}}, peu, "error", "has no door")
	f.expectFlash(peu+"/commission", url.Values{"module_type": {"access_control_unit"}, "door_id": {"front"}}, peu, "error", "different type")
	f.expectFlash(peu+"/commission", url.Values{}, peu, "error", "Enter where")
	f.expectFlash(peu+"/commission", url.Values{"location": {"Lobby"}}, peu, "success", "commissioned")
	f.expectFlash(peu+"/details", url.Values{"display_name": {"Console"}, "location": {"Office"}}, peu, "success", "saved")
	var name, loc string
	if err := f.Conn.QueryRow(`SELECT display_name, location FROM modules WHERE module_id = 'pm-0000000000c9'`).Scan(&name, &loc); err != nil || name != "Console" || loc != "Office" {
		t.Fatalf("PEU after details = %q, %q, %v", name, loc, err)
	}

	// m-9 shares the door with m-1: the member's door grant works on both.
	if d := f.decide("ac-0000000000a9", "04:A3:2B:1C"); !d.Granted {
		t.Fatalf("second reader on the granted door: %+v", d)
	}

	// Revoking a module takes it off the air (its taps are unknown_module)
	// and leaves the door's access untouched.
	f.expectFlash("/admin/ui/modules/ac-0000000000a1/revoke", nil, "/admin/ui/modules/ac-0000000000a1", "success", "revoked")
	if d := f.decide("ac-0000000000a1", "04:A3:2B:1C"); d.Granted || d.Reason != "unknown_module" {
		t.Fatalf("revoked module still serving: %+v", d)
	}
	if d := f.decide("ac-0000000000a9", "04:A3:2B:1C"); !d.Granted {
		t.Fatalf("revoking one module removed door access: %+v", d)
	}
	f.expectFlash("/admin/ui/modules/ac-0000000000a1/revoke", nil, "/admin/ui/modules/ac-0000000000a1", "error", "permanent")
	f.expectFlash("/admin/ui/modules/ac-0000000000a1/details", url.Values{"display_name": {"x"}}, "/admin/ui/modules/ac-0000000000a1", "error", "permanent")
	f.expect404("/admin/ui/modules/ghost/revoke", nil)
}

func TestUIDoors_GrantRevokeFromDoorPage(t *testing.T) {
	f := newUIFixture(t)
	other := f.seedActiveMember("eeeeeeee-0000-4000-8000-0000000000f9")
	f.enroll(other, "04:00:00:99")
	base := "/admin/ui/doors/front"

	f.expectFlash(base+"/authorizations", url.Values{"member_uuid": {other}, "expires_at": {"x"}}, base, "error", "Invalid expiry date")
	f.expectFlash(base+"/authorizations", url.Values{"member_uuid": {other}}, base, "success", "granted")
	if d := f.decide("ac-0000000000a1", "04:00:00:99"); !d.Granted {
		t.Fatalf("door-page grant not effective: %+v", d)
	}
	f.expectFlash(base+"/authorizations/"+other+"/revoke", nil, base, "success", "revoked")
	f.expectFlash(base+"/authorizations/"+other+"/revoke", nil, base, "error", "No active authorization")
}

func TestUIDoors_CreateRetire(t *testing.T) {
	f := newUIFixture(t)
	f.expectFlash("/admin/ui/doors", url.Values{"door_id": {"back"}}, "/admin/ui/doors/new", "error", "")
	f.expectFlash("/admin/ui/doors", url.Values{"door_id": {"back"}, "name": {"Back Door"}, "location": {"alley"}}, "/admin/ui/doors/back", "success", "registered")
	f.expectFlash("/admin/ui/doors", url.Values{"door_id": {"back"}, "name": {"Again"}}, "/admin/ui/doors/new", "error", "never reused")

	f.expectFlash("/admin/ui/doors/front/retire", nil, "/admin/ui/doors/front", "error", "Revoke this door")
	f.expectFlash("/admin/ui/doors/back/retire", nil, "/admin/ui/doors/back", "success", "retired")
	f.expectFlash("/admin/ui/doors/back/retire", nil, "/admin/ui/doors/back", "error", "already retired")
	f.expect404("/admin/ui/doors/ghost/retire", nil)
}

// Every refusal on the module and door pages reaches the admin as a specific
// message, not the generic "Failed to ..." fallback.
func TestUI_ModuleAndDoorRefusalMessages(t *testing.T) {
	f := newUIFixture(t)
	f.discover("ac-0000000000aa")
	mod := "/admin/ui/modules/ac-0000000000aa"

	f.expectFlash("/admin/ui/doors", url.Values{"door_id": {"old"}, "name": {"Old"}}, "/admin/ui/doors/old", "success", "registered")
	f.expectFlash("/admin/ui/doors/old/retire", nil, "/admin/ui/doors/old", "success", "retired")

	f.expectFlash(mod+"/commission", url.Values{"door_id": {"nowhere"}}, mod, "error", "no longer exists")
	f.expectFlash(mod+"/commission", url.Values{"door_id": {"old"}}, mod, "error", "is retired")
	f.expectFlash(mod+"/commission", url.Values{"module_type": {"toaster"}}, mod, "error", "Invalid module type")

	f.expectFlash("/admin/ui/doors/old/authorizations", url.Values{"member_uuid": {f.member}}, "/admin/ui/doors/old", "error", "That door is retired")
	front := "/admin/ui/doors/front"
	f.expectFlash(front+"/authorizations", url.Values{"member_uuid": {"no-such"}}, front, "error", "Member not found")
	f.expectFlash(front+"/authorizations", url.Values{"member_uuid": {""}}, front, "error", "Member and door are required")

	// A held-scope operator with no linked member is out of scope.
	held := f.sessionWith([]string{permissions.DoorAuthGrantHeld}, false)
	resp := f.postForm(front+"/authorizations", url.Values{"member_uuid": {f.member}}, held)
	resp.Body.Close()
	if dest, msg, kind := flashOf(t, resp); dest != front || kind != "error" || !strings.Contains(msg, "does not currently hold access") {
		t.Errorf("held grant out of scope: %s [%s] %q", dest, kind, msg)
	}
}

// ── roles ────────────────────────────────────────────────────────────────────

func TestUIRoles_Lifecycle(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()

	f.expectFlash("/admin/ui/roles", url.Values{"name": {"Night Shift"}, "description": {"after hours"}}, "/admin/ui/roles/night_shift", "success", "Role created")

	f.expectFlash("/admin/ui/roles/night_shift", url.Values{"name": {"Night Crew"}}, "/admin/ui/roles/night_shift", "success", "updated")
	f.expectFlash("/admin/ui/roles/operator", url.Values{"name": {"x"}}, "/admin/ui/roles/operator", "error", "System roles cannot be changed")

	perms := url.Values{"permission": {permissions.MemberList, permissions.MemberView}}
	f.expectFlash("/admin/ui/roles/night_shift/permissions", perms, "/admin/ui/roles/night_shift", "success", "saved")
	if got, _ := f.Roles.GetRolePermissions(ctx, "night_shift"); len(got) != 2 {
		t.Fatalf("permissions stored = %v", got)
	}
	f.expectFlash("/admin/ui/roles/admin/permissions", perms, "/admin/ui/roles/admin", "error", "cannot be modified")

	limited := f.sessionWith([]string{permissions.RoleAssignPermission}, false)
	resp := f.postForm("/admin/ui/roles/night_shift/permissions", url.Values{"permission": {permissions.AdminUserCreate}}, limited)
	resp.Body.Close()
	if _, msg, kind := flashOf(t, resp); kind != "error" || !strings.Contains(msg, "do not hold") {
		t.Errorf("limited caller granting an unheld permission: [%s] %q", kind, msg)
	}

	// Refusals show a plain sentence, never internal error text.
	resp = f.postForm("/admin/ui/roles", url.Values{"name": {"night crew"}}, f.Admin)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if body := string(b); !strings.Contains(body, "A role with that name already exists") || strings.Contains(body, "constraint") || strings.Contains(body, "CreateRole") {
		t.Errorf("duplicate create: status %d, body lacks the plain message or leaks error text", resp.StatusCode)
	}

	// Roles are archived, never deleted, and can be restored.
	f.expectFlash("/admin/ui/roles/operator/archive", nil, "/admin/ui/roles/operator", "error", "System roles cannot be changed or archived")
	if err := f.AdminUsers.CreateAdminUser(ctx, "uuid-held", "held", "x", "night_shift"); err != nil {
		t.Fatal(err)
	}
	f.expectFlash("/admin/ui/roles/night_shift/archive", nil, "/admin/ui/roles/night_shift", "error", "1 console account holds this role")
	f.expectFlash("/admin/ui/roles/crew/archive", nil, "/admin/ui/roles/crew", "success", "Role archived")
	f.expectFlash("/admin/ui/roles/crew/archive", nil, "/admin/ui/roles/crew", "error", "archived")
	f.expectFlash("/admin/ui/roles/crew", url.Values{"name": {"Crew 2"}}, "/admin/ui/roles/crew", "error", "Restore it first")
	f.expectFlash("/admin/ui/roles/crew/permissions", perms, "/admin/ui/roles/crew", "error", "Restore it first")
	if rec, err := f.Roles.GetRole(ctx, "crew"); err != nil || !rec.Archived() {
		t.Fatalf("archived role: %+v, %v", rec, err)
	}

	_, page := f.getPage("/admin/ui/roles/crew", f.Admin)
	if !strings.Contains(page, `id="role-archived"`) || !strings.Contains(page, "by admin") || strings.Contains(page, "Save Permissions") || strings.Contains(page, `id="role-archive"`) {
		t.Error("an archived role's page is not read-only with a restore offer")
	}
	for _, p := range []string{"/admin/ui/users/new", "/admin/ui/users/" + f.operatorUUID} {
		if _, page := f.getPage(p, f.Admin); strings.Contains(page, `value="crew"`) {
			t.Errorf("%s offers the archived role", p)
		}
	}
	f.expectFlash("/admin/ui/users", url.Values{"username": {"ivy"}, "password": {"a-valid-password-1"}, "role_id": {"crew"}}, "/admin/ui/users/new", "error", "archived")

	f.expectFlash("/admin/ui/roles/crew/restore", nil, "/admin/ui/roles/crew", "success", "Role restored")
	f.expectFlash("/admin/ui/roles/crew/restore", nil, "/admin/ui/roles/crew", "error", "not archived")
	if _, page := f.getPage("/admin/ui/roles/crew", f.Admin); !strings.Contains(page, "Restored ") || !strings.Contains(page, "Save Permissions") {
		t.Error("a restored role is not editable or does not say it was restored")
	}
	f.expect404("/admin/ui/roles/nope/archive", nil)
	f.expect404("/admin/ui/roles/nope/restore", nil)
}

// ── console accounts ─────────────────────────────────────────────────────────

func TestUIUsers_Lifecycle(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	op := "/admin/ui/users/" + f.operatorUUID

	f.expectFlash("/admin/ui/users", url.Values{"username": {"ivan"}, "password": {"a-valid-password-1"}, "role_id": {"crew"}}, "/admin/ui/users", "success", "created")
	if rec, err := f.AdminUsers.GetAdminUserByUsername(ctx, "ivan"); err != nil || rec.RoleID != "crew" || !rec.MustChangePW {
		t.Fatalf("created account = %+v, %v", rec, err)
	}

	f.expectFlash(op+"/role", url.Values{"role_id": {"crew"}}, op, "success", "Role updated")
	f.expectFlash(op+"/expiry", url.Values{"expires_at": {"01/02/2030"}}, op, "error", "Invalid date")
	f.expectFlash(op+"/expiry", url.Values{"expires_at": {"2030-02-01"}}, op, "success", "expiry updated")
	if rec, _ := f.AdminUsers.GetAdminUserByUUID(ctx, f.operatorUUID); rec.ExpiresAt == nil || rec.ExpiresAt.Format("2006-01-02 15:04") != "2030-02-01 23:59" {
		t.Fatalf("expiry stored = %v, want end of 2030-02-01", rec.ExpiresAt)
	}
	f.expectFlash(op+"/expiry", url.Values{"expires_at": {""}}, op, "success", "expiry cleared")
	f.expectFlash(op+"/member", url.Values{"member_uuid": {f.member}}, op, "success", "linked")

	f.expectFlash(op+"/disable", nil, "/admin/ui/users", "success", "disabled")
	f.expectFlash(op+"/enable", nil, "/admin/ui/users", "success", "enabled")
	f.expectFlash("/admin/ui/users/"+f.adminUUID()+"/disable", nil, "/admin/ui/users", "error", "your own account")
	f.expect404("/admin/ui/users/no-such/disable", nil)
}

// ── own password + logout ────────────────────────────────────────────────────

func TestUIAuth_ChangePasswordAndLogout(t *testing.T) {
	f := newUIFixture(t)
	page := func(form url.Values) (*http.Response, string) {
		resp := f.postForm("/admin/ui/change-password", form, f.Admin)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	if _, body := page(url.Values{"current_password": {testAdminPassword}, "new_password": {"a-new-valid-password"}, "confirm_password": {"different"}}); !strings.Contains(body, "do not match") {
		t.Error("mismatched confirmation not reported")
	}
	if _, body := page(url.Values{"current_password": {"wrong-password-x"}, "new_password": {"a-new-valid-password"}, "confirm_password": {"a-new-valid-password"}}); !strings.Contains(body, "Current password is incorrect") {
		t.Error("wrong current password not reported")
	}
	if _, body := page(url.Values{"current_password": {testAdminPassword}, "new_password": {"short"}, "confirm_password": {"short"}}); !strings.Contains(body, "at least 12") {
		t.Error("short password not reported")
	}
	resp, _ := page(url.Values{"current_password": {testAdminPassword}, "new_password": {"a-new-valid-password"}, "confirm_password": {"a-new-valid-password"}})
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/admin/ui/login") {
		t.Fatalf("change: status %d -> %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c := sessionCookie(resp); c == nil || c.MaxAge >= 0 {
		t.Error("change did not clear the cookie")
	}

	fresh := f.loginAs("admin")
	resp = f.postForm("/admin/ui/logout", nil, fresh)
	resp.Body.Close()
	if c := sessionCookie(resp); resp.StatusCode != http.StatusSeeOther || c == nil || c.MaxAge >= 0 {
		t.Fatalf("logout: status %d cookie %+v", resp.StatusCode, c)
	}
	if r, _ := f.getPage("/admin/ui/", fresh); r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/admin/ui/login" {
		t.Fatalf("session usable after UI logout: %d -> %s", r.StatusCode, r.Header.Get("Location"))
	}
}

// commissionCard returns a module page's Commission card. section stops at the
// next element id, and the card's own inputs carry ids.
func commissionCard(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="commission"`)
	j := strings.Index(body, `id="details"`)
	if i < 0 || j < i {
		t.Fatalf("page has no commission card before its details card")
	}
	return body[i:j]
}
