package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type logEvent struct {
	ID           int64  `json:"id"`
	DoorID       string `json:"door_id"`
	DoorName     string `json:"door_name"`
	ModuleID     string `json:"module_id"`
	CredentialID string `json:"credential_id"`
	Granted      bool   `json:"granted"`
	Reason       string `json:"reason"`
}

type logPage struct {
	OK         bool       `json:"ok"`
	Events     []logEvent `json:"events"`
	NextBefore string     `json:"next_before"`
}

func (f uiFixture) accessLog(t *testing.T, query url.Values) logPage {
	t.Helper()
	resp := f.rest(http.MethodGet, "/admin/v1/access-events?"+query.Encode(), nil, f.Admin)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET access-events?%s: status %d: %s", query.Encode(), resp.StatusCode, b)
	}
	var p logPage
	decodeJSON(t, resp, &p)
	return p
}

func reasons(evs []logEvent) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Reason)
	}
	return out
}

// A credential's history survives a reissued card: every decision about them is
// attributed to them, granted or denied, and the old card's later use is not.
func TestAccessLog_AttributesAcrossReissue(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	// The fixture already granted f.credential at the front door and denied them
	// at the rear door, where they have no grant.
	f.enroll(f.credential, "04:BB:CC:DD") // card reissued; the old one is now nobody's
	f.decide("ac-0000000000a1", "04:BB:CC:DD")
	f.decide("ac-0000000000a1", "04:A3:2B:1C") // the old card
	if _, err := f.Credentials.ArchiveCredential(ctx, f.credential, ""); err != nil {
		t.Fatal(err)
	}
	f.decide("ac-0000000000a1", "04:BB:CC:DD")

	got := f.accessLog(t, url.Values{"credential": {f.credential}})
	want := []string{"credential_archived", "credential_allowed", "credential_not_authorized", "credential_allowed"}
	if strings.Join(reasons(got.Events), " ") != strings.Join(want, " ") {
		t.Errorf("credential's events = %v, want %v", reasons(got.Events), want)
	}
	for _, e := range got.Events {
		if e.CredentialID != f.credential {
			t.Errorf("event %d attributed to %q", e.ID, e.CredentialID)
		}
	}

	all := f.accessLog(t, url.Values{"reason": {"credential_not_found"}})
	var oldCard int
	for _, e := range all.Events {
		if e.CredentialID != "" {
			t.Errorf("an unknown card's event is attributed to %q", e.CredentialID)
		}
		if e.ModuleID == "ac-0000000000a1" {
			oldCard++
		}
	}
	if oldCard != 2 { // the fixture's unknown card and the reissued old card
		t.Errorf("%d unattributed card events at the front reader, want 2", oldCard)
	}
}

func TestAccessLog_Filters(t *testing.T) {
	f := newUIFixture(t)
	for _, tt := range []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"all", url.Values{}, []string{"credential_not_authorized", "credential_not_found", "credential_allowed"}},
		{"door", url.Values{"door": {"rear"}}, []string{"credential_not_authorized"}},
		{"module", url.Values{"module": {"ac-0000000000a1"}}, []string{"credential_not_found", "credential_allowed"}},
		{"result granted", url.Values{"result": {"granted"}}, []string{"credential_allowed"}},
		{"result denied", url.Values{"result": {"denied"}}, []string{"credential_not_authorized", "credential_not_found"}},
		{"reason", url.Values{"reason": {"credential_not_found"}}, []string{"credential_not_found"}},
		{"door and credential", url.Values{"door": {"front"}, "credential": {f.credential}}, []string{"credential_allowed"}},
		{"until before every event", url.Values{"until": {"2001-01-01"}}, nil},
		{"since long ago", url.Values{"since": {"2001-01-01"}}, []string{"credential_not_authorized", "credential_not_found", "credential_allowed"}},
	} {
		if got := reasons(f.accessLog(t, tt.query).Events); strings.Join(got, " ") != strings.Join(tt.want, " ") {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}

	e := f.accessLog(t, url.Values{"door": {"front"}, "result": {"granted"}}).Events
	if len(e) != 1 || e[0].DoorName != "Front Door" || e[0].CredentialID != f.credential {
		t.Errorf("resolved names: %+v", e)
	}
}

func TestAccessLog_BadQueries(t *testing.T) {
	f := newUIFixture(t)
	for _, q := range []string{
		"reason=not_a_reason", "result=maybe", "before=abc", "before=10.0d6b", "limit=0",
		"since=yesterday", "since=2026-12-02&until=2026-12-01", "door=" + strings.Repeat("x", 101),
	} {
		if resp := f.rest(http.MethodGet, "/admin/v1/access-events?"+q, nil, f.Admin); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("REST %s: status %d, want 400", q, resp.StatusCode)
		}
		resp, body := f.getPage("/admin/ui/access-events?"+q, f.Admin)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Invalid filter") || !strings.Contains(body, "</html>") {
			t.Errorf("UI %s: status %d, error shown=%v", q, resp.StatusCode, strings.Contains(body, "Invalid filter"))
		}
	}
}

// The cursor walks every event exactly once, newest first, across pages.
func TestAccessLog_Paging(t *testing.T) {
	f := newUIFixture(t)
	for range 5 {
		f.decide("ac-0000000000a1", "04:A3:2B:1C")
	}
	all := f.accessLog(t, url.Values{"limit": {"200"}}).Events
	if len(all) != 8 {
		t.Fatalf("%d events, want 8", len(all))
	}
	var walked []int64
	q := url.Values{"limit": {"3"}}
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("paging did not end")
		}
		p := f.accessLog(t, q)
		for _, e := range p.Events {
			walked = append(walked, e.ID)
		}
		if p.NextBefore == "" {
			break
		}
		q.Set("before", p.NextBefore)
	}
	if len(walked) != len(all) {
		t.Fatalf("walked %d events, want %d", len(walked), len(all))
	}
	for i := range all {
		if walked[i] != all[i].ID {
			t.Fatalf("page order differs at %d: %v vs %v", i, walked, all)
		}
	}

	// The UI offers Older on a full page and Newest once paged.
	_, first := f.getPage("/admin/ui/access-events?limit=3", f.Admin)
	if !strings.Contains(first, `id="log-older"`) || strings.Contains(first, "← Newest") {
		t.Error("first UI page should offer Older and not Newest")
	}
}

// The log, the panels and the nav link follow access_log.list: the viewer
// role, which lacks it, sees none of them.
func TestAccessLog_FollowsPermission(t *testing.T) {
	f := newUIFixture(t)
	if err := f.AdminUsers.CreateAdminUser(context.Background(), "uuid-ui-viewer", "victor", "x", "viewer"); err != nil {
		t.Fatal(err)
	}
	viewer, operator := f.loginAs("victor"), f.loginAs("olivia")
	pages := []string{"/admin/ui/credentials/" + f.credential, "/admin/ui/doors/front", "/admin/ui/modules/ac-0000000000a1"}

	for _, p := range pages {
		if _, body := f.getPage(p, viewer); strings.Contains(body, `id="recent-activity"`) {
			t.Errorf("viewer sees recent activity on %s", p)
		}
		_, body := f.getPage(p, operator)
		if !strings.Contains(body, `id="recent-activity"`) || !strings.Contains(body, "/admin/ui/access-events?") {
			t.Errorf("operator lacks recent activity on %s", p)
		}
	}
	if _, body := f.getPage("/admin/ui/", viewer); strings.Contains(body, `href="/admin/ui/access-events"`) {
		t.Error("viewer's nav links the access log")
	}
	if _, body := f.getPage("/admin/ui/", operator); !strings.Contains(body, `href="/admin/ui/access-events"`) {
		t.Error("operator's nav lacks the access log")
	}
	if resp := f.rest(http.MethodGet, "/admin/v1/access-events", nil, viewer); resp.StatusCode != http.StatusForbidden {
		t.Errorf("viewer REST: status %d, want 403", resp.StatusCode)
	}
}

func TestAccessLog_Panels(t *testing.T) {
	f := newUIFixture(t)
	for _, tt := range []struct{ page, logLink, want string }{
		{"/admin/ui/credentials/" + f.credential, "credential=" + f.credential, "Card not authorized for this door"},
		{"/admin/ui/doors/front", "door=front", "Card is not enrolled"},
		{"/admin/ui/modules/ac-0000000000e1", "module=ac-0000000000e1", f.credential},
	} {
		_, body := f.getPage(tt.page, f.Admin)
		panel := section(t, body, "recent-activity")
		if !strings.Contains(panel, "/admin/ui/access-events?"+tt.logLink) || !strings.Contains(panel, tt.want) {
			t.Errorf("%s panel lacks %q or %q", tt.page, tt.logLink, tt.want)
		}
	}
	// The dashboard's denials identify the credential.
	if d := section(t, dashboard(t, f, f.Admin), "recent-denials"); !strings.Contains(d, f.credential) {
		t.Error("dashboard denials do not identify the credential")
	}
}

// The REST response never carries the credential hash, whatever its name.
func TestAccessLog_NoCredentialHash(t *testing.T) {
	f := newUIFixture(t)
	resp := f.rest(http.MethodGet, "/admin/v1/access-events", nil, f.Admin)
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(strings.ToLower(string(b)), "credential_hash") || strings.Contains(string(b), "hash") {
		t.Errorf("response mentions a hash: %s", b)
	}
}
