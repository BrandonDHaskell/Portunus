package httpapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/httpapi"
)

// The directives that make the policy worth having. Checked one by one so a
// test failure names what was weakened.
var requiredCSP = []string{
	"default-src 'none'",
	"script-src 'self'",
	"style-src 'self'",
	"form-action 'self'",
	"frame-ancestors 'none'",
	"base-uri 'none'",
}

func checkCSP(t *testing.T, where string, resp *http.Response) {
	t.Helper()
	csp := resp.Header.Get("Content-Security-Policy")
	for _, d := range requiredCSP {
		if !strings.Contains(csp, d) {
			t.Errorf("%s: Content-Security-Policy lacks %q (got %q)", where, d, csp)
		}
	}
	for _, weak := range []string{"unsafe-inline", "unsafe-eval", "*"} {
		if strings.Contains(csp, weak) {
			t.Errorf("%s: Content-Security-Policy allows %s: %q", where, weak, csp)
		}
	}
}

// Every UI response carries the policy and every rendered page complies
// with it, so nothing on the page is blocked in the browser.
func TestUI_ContentSecurityPolicy(t *testing.T) {
	f := newUIFixture(t)
	for _, p := range f.pages() {
		resp, body := f.getPage(p, f.Admin)
		checkCSP(t, p, resp)
		for _, problem := range httpapi.InlineCodeProblems(body) {
			t.Errorf("%s: %s", p, problem)
		}
	}

	others := []struct {
		name   string
		path   string
		cookie *http.Cookie
		status int
	}{
		{"login page", "/admin/ui/login", nil, http.StatusOK},
		{"redirect to login", "/admin/ui/users", nil, http.StatusSeeOther},
		{"missing record", "/admin/ui/doors/no-such-door", f.Admin, http.StatusNotFound},
		{"static script", "/admin/ui/static/ui.js", nil, http.StatusOK},
	}
	for _, o := range others {
		resp, body := f.getPage(o.path, o.cookie)
		if resp.StatusCode != o.status {
			t.Errorf("%s: status %d, want %d", o.name, resp.StatusCode, o.status)
		}
		checkCSP(t, o.name, resp)
		if strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
			for _, problem := range httpapi.InlineCodeProblems(body) {
				t.Errorf("%s: %s", o.name, problem)
			}
		}
	}

	// The policy is for pages; the JSON admin API does not get it.
	if resp, _ := f.getPage("/admin/v1/health", f.Admin); resp.Header.Get("Content-Security-Policy") != "" {
		t.Error("/admin/v1/health carries the UI's Content-Security-Policy")
	}
}
