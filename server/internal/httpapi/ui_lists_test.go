package httpapi_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var olderLinkRe = regexp.MustCompile(`href="([^"]+)" id="list-older"`)

// walkList follows a list's Older links from path and returns every row
// link matching rowRe, in order, and how many pages it took.
func walkList(t *testing.T, f uiFixture, path string, rowRe *regexp.Regexp) (rows []string, pages int) {
	t.Helper()
	for path != "" {
		pages++
		if pages > 20 {
			t.Fatal("paging did not end")
		}
		resp, body := f.getPage(path, f.Admin)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
		if pages > 1 && !strings.Contains(body, "← Newest") {
			t.Errorf("%s: a later page offers no way back to the newest", path)
		}
		for _, m := range rowRe.FindAllStringSubmatch(body, -1) {
			rows = append(rows, m[1])
		}
		path = ""
		if m := olderLinkRe.FindStringSubmatch(body); m != nil {
			path = html.UnescapeString(m[1])
		}
	}
	return rows, pages
}

// Each list pages through more rows than one page holds, every row once.
func TestUILists_Paginate(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	for i := range 5 {
		id := fmt.Sprintf("eeeeeeee-0000-4000-8000-0000000001%02d", i)
		f.seedActiveCredential(id)
		f.seedDoor(fmt.Sprintf("door-%d", i))
		f.discover(fmt.Sprintf("pm-0000000001%02d", i))
		if err := f.AdminUsers.CreateAdminUser(ctx, "uuid-extra-"+fmt.Sprint(i), fmt.Sprintf("user%d", i), "x", "viewer"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		path string
		row  *regexp.Regexp
		want int
	}{
		{"/admin/ui/credentials?limit=2", regexp.MustCompile(`href="/admin/ui/credentials/([^"/]+)">View`), 7},
		{"/admin/ui/modules?limit=2", regexp.MustCompile(`href="/admin/ui/modules/([^"/]+)">View`), 9},
		{"/admin/ui/doors?limit=2", regexp.MustCompile(`href="/admin/ui/doors/([^"/]+)">View`), 7},
		{"/admin/ui/users?limit=2", regexp.MustCompile(`href="/admin/ui/users/([^"/]+)">Edit`), 7},
	} {
		rows, pages := walkList(t, f, tt.path, tt.row)
		seen := map[string]bool{}
		for _, r := range rows {
			if seen[r] {
				t.Errorf("%s: %s listed twice", tt.path, r)
			}
			seen[r] = true
		}
		if len(rows) != tt.want || pages < 3 {
			t.Errorf("%s: %d rows over %d pages, want %d rows over several pages", tt.path, len(rows), pages, tt.want)
		}
	}
}

func TestUILists_Filters(t *testing.T) {
	f := newUIFixture(t)
	if _, err := f.Conn.Exec(`INSERT INTO modules(module_id, enabled, commissioned_at_ms, revoked_at_ms, door_id, created_at_ms, updated_at_ms) VALUES ('ac-0000000000dd',0,1,2,'front',0,0)`); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		path      string
		want, not []string
	}{
		{"/admin/ui/credentials?q=" + strings.ToUpper(f.credential), []string{f.credential}, []string{f.pending}},
		{"/admin/ui/credentials?state=created", []string{f.pending}, []string{f.credential}},
		{"/admin/ui/credentials?state=active", []string{f.credential}, []string{f.pending}},
		{"/admin/ui/credentials?state=archived", nil, []string{f.credential, f.pending}},
		{"/admin/ui/modules", []string{"ac-0000000000a1", "ac-0000000000ae"}, []string{"ac-0000000000dd"}},
		{"/admin/ui/modules?all=1", []string{"ac-0000000000dd"}, nil}, // the old "Show revoked" link
		{"/admin/ui/modules?state=discovered", []string{"ac-0000000000ae"}, []string{"ac-0000000000a1"}},
		{"/admin/ui/modules?state=stale", []string{"ac-0000000000e1"}, []string{"ac-0000000000a1"}},
		{"/admin/ui/modules?type=provisioning_enrollment_unit", []string{"pm-0000000000c1"}, []string{"ac-0000000000a1"}},
		{"/admin/ui/modules?q=front+reader", []string{"ac-0000000000a1"}, []string{"ac-0000000000e1"}},
		{"/admin/ui/doors?q=rear", []string{`href="/admin/ui/doors/rear">View`}, []string{`href="/admin/ui/doors/front">View`}},
		{"/admin/ui/users?role=operator", []string{"olivia"}, []string{">admin<"}},
		{"/admin/ui/users?q=oliv&enabled=yes", []string{"olivia"}, nil},
	} {
		_, body := f.getPage(tt.path, f.Admin)
		results := section(t, body, "list-results")
		for _, w := range tt.want {
			if !strings.Contains(results, w) {
				t.Errorf("%s: lacks %s", tt.path, w)
			}
		}
		for _, n := range tt.not {
			if strings.Contains(results, n) {
				t.Errorf("%s: shows %s", tt.path, n)
			}
		}
	}

	// The stale module is marked in the list.
	_, body := f.getPage("/admin/ui/modules", f.Admin)
	if !strings.Contains(body, `title="Not heard from within the stale threshold">Stale`) {
		t.Error("the stale module is not highlighted")
	}
}

func TestUILists_BadFilters(t *testing.T) {
	f := newUIFixture(t)
	for _, p := range []string{
		"/admin/ui/credentials?state=bogus", "/admin/ui/credentials?state=pending_authorization",
		"/admin/ui/modules?state=bogus", "/admin/ui/modules?type=x",
		"/admin/ui/doors?state=x", "/admin/ui/users?archived=maybe",
		"/admin/ui/credentials?before=123", "/admin/ui/doors?q=" + strings.Repeat("x", 101),
		"/admin/ui/users?limit=0",
	} {
		resp, body := f.getPage(p, f.Admin)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Invalid filter") || !strings.Contains(body, "</html>") {
			t.Errorf("%s: status %d", p, resp.StatusCode)
		}
	}
}

// The pending badge counts captures waiting for approval, for sessions that
// may list credentials.
func TestUINav_PendingBadge(t *testing.T) {
	f := newUIFixture(t)
	if _, body := f.getPage("/admin/ui/doors", f.Admin); !strings.Contains(body, `id="nav-pending" title="Captures waiting for approval">1<`) {
		t.Error("admin's nav lacks the pending badge")
	}
	noCredentials := f.sessionWith([]string{"door.list"}, false)
	if _, body := f.getPage("/admin/ui/doors", noCredentials); strings.Contains(body, `id="nav-pending"`) {
		t.Error("a session without credential.list sees the pending badge")
	}
	if _, err := f.Credentials.ArchiveCredential(context.Background(), f.pending, ""); err != nil {
		t.Fatal(err)
	}
	if _, body := f.getPage("/admin/ui/doors", f.Admin); strings.Contains(body, `id="nav-pending"`) {
		t.Error("the badge shows with nothing pending")
	}
}
