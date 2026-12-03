package httpapi_test

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
)

// guardedRoute is one admin route and the permission(s) its guard requires.
// With two perms the guard accepts either one (requireEitherPermission),
// unless all is set: then it requires every one (requireAllPermissions).
type guardedRoute struct {
	pattern string // "METHOD /path/{param}" exactly as registered
	perms   []string
	all     bool
}

var restRoutes = []guardedRoute{
	{pattern: "GET /admin/v1/modules", perms: []string{permissions.ModuleList}},
	{pattern: "GET /admin/v1/modules/{module_id}", perms: []string{permissions.ModuleGet}},
	{pattern: "POST /admin/v1/modules/{module_id}/commission", perms: []string{permissions.ModuleRegister}},
	{pattern: "POST /admin/v1/modules/{module_id}/details", perms: []string{permissions.ModuleEdit}},
	{pattern: "POST /admin/v1/modules/{module_id}/revoke", perms: []string{permissions.ModuleRevoke}},
	{pattern: "GET /admin/v1/doors", perms: []string{permissions.DoorList}},
	{pattern: "POST /admin/v1/doors", perms: []string{permissions.DoorRegister}},
	{pattern: "GET /admin/v1/doors/{door_id}", perms: []string{permissions.DoorList}},
	{pattern: "POST /admin/v1/doors/{door_id}/retire", perms: []string{permissions.DoorRetire}},
	{pattern: "GET /admin/v1/members", perms: []string{permissions.MemberList}},
	{pattern: "GET /admin/v1/members/pending", perms: []string{permissions.MemberList}},
	{pattern: "GET /admin/v1/access-events", perms: []string{permissions.AccessLogList}},
	{pattern: "POST /admin/v1/modules/{module_id}/replace", perms: []string{permissions.ModuleRegister, permissions.ModuleRevoke}, all: true},
	{pattern: "GET /admin/v1/audit", perms: []string{permissions.AuditLogList}},
	{pattern: "GET /admin/v1/members/{member_uuid}", perms: []string{permissions.MemberView}},
	{pattern: "POST /admin/v1/members", perms: []string{permissions.MemberEnroll}},
	{pattern: "POST /admin/v1/members/{member_uuid}/credential", perms: []string{permissions.MemberEnroll}},
	{pattern: "POST /admin/v1/members/{member_uuid}/approve", perms: []string{permissions.MemberEnroll}},
	{pattern: "POST /admin/v1/members/{member_uuid}/reactivate", perms: []string{permissions.MemberReactivate}},
	{pattern: "POST /admin/v1/members/{member_uuid}/restore", perms: []string{permissions.MemberRestore}},
	{pattern: "POST /admin/v1/members/{member_uuid}/activate", perms: []string{permissions.MemberActivate}},
	{pattern: "POST /admin/v1/members/{member_uuid}/disable", perms: []string{permissions.MemberDisable}},
	{pattern: "POST /admin/v1/members/{member_uuid}/archive", perms: []string{permissions.MemberArchive}},
	{pattern: "GET /admin/v1/doors/{door_id}/authorizations", perms: []string{permissions.DoorAuthList}},
	{pattern: "POST /admin/v1/doors/{door_id}/authorizations", perms: []string{permissions.DoorAuthGrantHeld, permissions.DoorAuthGrantAny}},
	{pattern: "DELETE /admin/v1/doors/{door_id}/authorizations/{member_uuid}", perms: []string{permissions.DoorAuthRevokeHeld, permissions.DoorAuthRevokeAny}},
	{pattern: "GET /admin/v1/members/{member_uuid}/authorizations", perms: []string{permissions.DoorAuthList}},
}

var uiRoutes = []guardedRoute{
	{pattern: "GET /admin/ui/users", perms: []string{permissions.AdminUserList}},
	{pattern: "GET /admin/ui/users/new", perms: []string{permissions.AdminUserCreate}},
	{pattern: "POST /admin/ui/users", perms: []string{permissions.AdminUserCreate}},
	{pattern: "GET /admin/ui/users/{uuid}", perms: []string{permissions.AdminUserList}},
	{pattern: "POST /admin/ui/users/{uuid}/role", perms: []string{permissions.AdminUserEdit}},
	{pattern: "POST /admin/ui/users/{uuid}/disable", perms: []string{permissions.AdminUserDisable}},
	{pattern: "POST /admin/ui/users/{uuid}/enable", perms: []string{permissions.AdminUserDisable}},
	{pattern: "POST /admin/ui/users/{uuid}/expiry", perms: []string{permissions.AdminUserEdit}},
	{pattern: "POST /admin/ui/users/{uuid}/member", perms: []string{permissions.AdminUserEdit}},
	{pattern: "GET /admin/ui/roles", perms: []string{permissions.RoleList}},
	{pattern: "GET /admin/ui/roles/new", perms: []string{permissions.RoleCreate}},
	{pattern: "POST /admin/ui/roles", perms: []string{permissions.RoleCreate}},
	{pattern: "GET /admin/ui/roles/{role_id}", perms: []string{permissions.RoleList}},
	{pattern: "POST /admin/ui/roles/{role_id}", perms: []string{permissions.RoleEdit}},
	{pattern: "POST /admin/ui/roles/{role_id}/permissions", perms: []string{permissions.RoleAssignPermission}},
	{pattern: "POST /admin/ui/roles/{role_id}/archive", perms: []string{permissions.RoleArchive}},
	{pattern: "POST /admin/ui/roles/{role_id}/restore", perms: []string{permissions.RoleArchive}},
	{pattern: "GET /admin/ui/members", perms: []string{permissions.MemberList}},
	{pattern: "GET /admin/ui/members/pending", perms: []string{permissions.MemberList}},
	{pattern: "GET /admin/ui/access-events", perms: []string{permissions.AccessLogList}},
	{pattern: "GET /admin/ui/modules/{module_id}/replace", perms: []string{permissions.ModuleRegister, permissions.ModuleRevoke}, all: true},
	{pattern: "POST /admin/ui/modules/{module_id}/replace", perms: []string{permissions.ModuleRegister, permissions.ModuleRevoke}, all: true},
	{pattern: "POST /admin/ui/users/{uuid}/reset-password", perms: []string{permissions.AdminUserEdit}},
	{pattern: "GET /admin/ui/audit", perms: []string{permissions.AuditLogList}},
	{pattern: "GET /admin/ui/members/new", perms: []string{permissions.MemberEnroll}},
	{pattern: "POST /admin/ui/members", perms: []string{permissions.MemberEnroll}},
	{pattern: "GET /admin/ui/members/{member_uuid}", perms: []string{permissions.MemberView}},
	{pattern: "GET /admin/ui/members/{member_uuid}/edit", perms: []string{permissions.MemberEdit}},
	{pattern: "POST /admin/ui/members/{member_uuid}/edit", perms: []string{permissions.MemberEdit}},
	{pattern: "POST /admin/ui/members/{member_uuid}/credential", perms: []string{permissions.MemberEnroll}},
	{pattern: "POST /admin/ui/members/{member_uuid}/disable", perms: []string{permissions.MemberDisable}},
	{pattern: "POST /admin/ui/members/{member_uuid}/enable", perms: []string{permissions.MemberDisable}},
	{pattern: "POST /admin/ui/members/{member_uuid}/archive", perms: []string{permissions.MemberArchive}},
	{pattern: "POST /admin/ui/members/{member_uuid}/reactivate", perms: []string{permissions.MemberReactivate}},
	{pattern: "POST /admin/ui/members/{member_uuid}/restore", perms: []string{permissions.MemberRestore}},
	{pattern: "POST /admin/ui/members/{member_uuid}/activate", perms: []string{permissions.MemberActivate}},
	{pattern: "POST /admin/ui/members/{member_uuid}/authorizations", perms: []string{permissions.DoorAuthGrantHeld, permissions.DoorAuthGrantAny}},
	{pattern: "POST /admin/ui/members/{member_uuid}/authorizations/{door_id}/revoke", perms: []string{permissions.DoorAuthRevokeHeld, permissions.DoorAuthRevokeAny}},
	{pattern: "GET /admin/ui/modules", perms: []string{permissions.ModuleList}},
	{pattern: "GET /admin/ui/modules/{module_id}", perms: []string{permissions.ModuleGet}},
	{pattern: "POST /admin/ui/modules/{module_id}/commission", perms: []string{permissions.ModuleRegister}},
	{pattern: "POST /admin/ui/modules/{module_id}/details", perms: []string{permissions.ModuleEdit}},
	{pattern: "POST /admin/ui/modules/{module_id}/revoke", perms: []string{permissions.ModuleRevoke}},
	{pattern: "GET /admin/ui/doors", perms: []string{permissions.DoorList}},
	{pattern: "GET /admin/ui/doors/new", perms: []string{permissions.DoorRegister}},
	{pattern: "POST /admin/ui/doors", perms: []string{permissions.DoorRegister}},
	{pattern: "GET /admin/ui/doors/{door_id}", perms: []string{permissions.DoorList}},
	{pattern: "POST /admin/ui/doors/{door_id}/retire", perms: []string{permissions.DoorRetire}},
	{pattern: "POST /admin/ui/doors/{door_id}/authorizations", perms: []string{permissions.DoorAuthGrantHeld, permissions.DoorAuthGrantAny}},
	{pattern: "POST /admin/ui/doors/{door_id}/authorizations/{member_uuid}/revoke", perms: []string{permissions.DoorAuthRevokeHeld, permissions.DoorAuthRevokeAny}},
}

// sessionOnlyRoutes need a session but no specific permission.
var sessionOnlyRoutes = []string{
	"POST /admin/v1/logout",
	"POST /admin/v1/change-password",
	"GET /admin/v1/health",
	"POST /admin/ui/logout",
	"GET /admin/ui/change-password",
	"POST /admin/ui/change-password",
	"GET /admin/ui/",
}

// publicRoutes are reachable without a session by design.
var publicRoutes = []string{
	"POST /admin/v1/login",
	"GET /admin/ui/login",
	"POST /admin/ui/login",
	"GET /admin/ui/static/",
}

var pathParam = regexp.MustCompile(`\{[a-z_]+\}`)

func (h *harness) hit(pattern string, cookie *http.Cookie) *http.Response {
	h.t.Helper()
	method, path, _ := strings.Cut(pattern, " ")
	path = pathParam.ReplaceAllString(path, "x-test-id")
	req, err := http.NewRequest(method, h.TS.URL+path, strings.NewReader("{}"))
	if err != nil {
		h.t.Fatal(err)
	}
	if strings.HasPrefix(path, "/admin/ui/") {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// restGuardRejection returns the guard's error code, or "" when the request
// reached the handler. Handlers may return 403 themselves (for example
// grant_out_of_scope from the service scope check); that is not the guard.
func restGuardRejection(t *testing.T, resp *http.Response) string {
	t.Helper()
	switch code := errCode(t, resp); code {
	case "unauthenticated", "forbidden", "password_change_required":
		return code
	}
	return ""
}

func allPermsExcept(excluded ...string) []string {
	skip := map[string]bool{}
	for _, p := range excluded {
		skip[p] = true
	}
	var out []string
	for _, p := range permissions.All() {
		if !skip[p] {
			out = append(out, p)
		}
	}
	return out
}

// uiGuardRejection classifies a UI response: "" when the guard let it through.
func uiGuardRejection(resp *http.Response) string {
	if resp.StatusCode != http.StatusSeeOther {
		return ""
	}
	loc := resp.Header.Get("Location")
	switch {
	case loc == "/admin/ui/login":
		return "login"
	case loc == "/admin/ui/change-password":
		return "change-password"
	case strings.Contains(loc, "Insufficient+permissions"):
		return "forbidden"
	}
	return ""
}

func TestRoutePermissionMatrix_REST(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	for _, rt := range restRoutes {
		t.Run(rt.pattern, func(t *testing.T) {
			if resp := h.hit(rt.pattern, nil); resp.StatusCode != http.StatusUnauthorized || restGuardRejection(t, resp) != "unauthenticated" {
				t.Errorf("no session: %d, want 401 unauthenticated", resp.StatusCode)
			}
			if resp := h.hit(rt.pattern, h.sessionWith(permissions.All(), true)); resp.StatusCode != http.StatusForbidden || restGuardRejection(t, resp) != "password_change_required" {
				t.Errorf("must-change-pw: %d, want 403 password_change_required", resp.StatusCode)
			}
			if resp := h.hit(rt.pattern, h.sessionWith(allPermsExcept(rt.perms...), false)); resp.StatusCode != http.StatusForbidden || restGuardRejection(t, resp) != "forbidden" {
				t.Errorf("missing %v: %d, want 403 forbidden", rt.perms, resp.StatusCode)
			}
			if rt.all {
				for _, p := range rt.perms {
					if got := restGuardRejection(t, h.hit(rt.pattern, h.sessionWith(allPermsExcept(p), false))); got != "forbidden" {
						t.Errorf("all but %s: guard %q, want forbidden", p, got)
					}
				}
				if got := restGuardRejection(t, h.hit(rt.pattern, h.sessionWith(rt.perms, false))); got != "" {
					t.Errorf("all of %v: guard rejected (%s), should admit it", rt.perms, got)
				}
				return
			}
			for _, p := range rt.perms {
				if got := restGuardRejection(t, h.hit(rt.pattern, h.sessionWith([]string{p}, false))); got != "" {
					t.Errorf("only %s: guard rejected (%s), should admit it", p, got)
				}
			}
		})
	}
}

func TestRoutePermissionMatrix_UI(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	for _, rt := range uiRoutes {
		t.Run(rt.pattern, func(t *testing.T) {
			if got := uiGuardRejection(h.hit(rt.pattern, nil)); got != "login" {
				t.Errorf("no session: rejection %q, want login", got)
			}
			if got := uiGuardRejection(h.hit(rt.pattern, h.sessionWith(permissions.All(), true))); got != "change-password" {
				t.Errorf("must-change-pw: rejection %q, want change-password", got)
			}
			if got := uiGuardRejection(h.hit(rt.pattern, h.sessionWith(allPermsExcept(rt.perms...), false))); got != "forbidden" {
				t.Errorf("missing %v: rejection %q, want forbidden", rt.perms, got)
			}
			if rt.all {
				for _, p := range rt.perms {
					if got := uiGuardRejection(h.hit(rt.pattern, h.sessionWith(allPermsExcept(p), false))); got != "forbidden" {
						t.Errorf("all but %s: rejection %q, want forbidden", p, got)
					}
				}
				if got := uiGuardRejection(h.hit(rt.pattern, h.sessionWith(rt.perms, false))); got != "" {
					t.Errorf("all of %v: rejected (%s), guard should admit it", rt.perms, got)
				}
				return
			}
			for _, p := range rt.perms {
				if got := uiGuardRejection(h.hit(rt.pattern, h.sessionWith([]string{p}, false))); got != "" {
					t.Errorf("only %s: rejected (%s), guard should admit it", p, got)
				}
			}
		})
	}
}

func TestRoutePermissionMatrix_SessionOnly(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	for _, pattern := range sessionOnlyRoutes {
		t.Run(pattern, func(t *testing.T) {
			resp := h.hit(pattern, nil)
			if strings.Contains(pattern, "/admin/ui/") {
				if got := uiGuardRejection(resp); got != "login" {
					t.Errorf("no session: rejection %q, want login", got)
				}
			} else if resp.StatusCode != http.StatusUnauthorized || restGuardRejection(t, resp) != "unauthenticated" {
				t.Errorf("no session: %d, want 401 unauthenticated", resp.StatusCode)
			}
		})
	}
}

// Every /admin/ route registered in the package must appear in one of the
// tables above. A route added without a guard entry fails here, before it can
// ship unreviewed.
func TestRoutePermissionMatrix_CoversEveryAdminRoute(t *testing.T) {
	known := map[string]bool{}
	for _, rt := range append(append([]guardedRoute{}, restRoutes...), uiRoutes...) {
		known[rt.pattern] = true
	}
	for _, p := range append(append([]string{}, sessionOnlyRoutes...), publicRoutes...) {
		known[p] = true
	}

	reg := regexp.MustCompile(`\.Handle(?:Func)?\(\s*"([A-Z]+ /admin/[^"]*)"`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range reg.FindAllStringSubmatch(string(src), -1) {
			if !known[m[1]] {
				missing = append(missing, m[1]+" ("+f+")")
			}
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("admin route not in the permission matrix: %s", m)
	}
}
