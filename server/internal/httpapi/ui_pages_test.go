package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// uiFixture seeds one of everything the UI pages display: a door with a
// module, an active member with a credential and an authorization (so detail
// pages render their history and grant tables), a member waiting for a door
// (f.pending, in the created state), a custom
// role and a second console account. For the dashboard and log pages it also
// seeds module health, a stale module, a never-seen module and denials with
// different reasons (see TestUIFixture_SeedsOperationalData).
type uiFixture struct {
	*harness
	member, pending, operatorUUID string
}

func newUIFixture(t *testing.T) uiFixture {
	t.Helper()
	h := newHarness(t, harnessOptions{})
	ctx := context.Background()
	if _, err := h.Conn.Exec(`INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES ('front','Front Door',0,0)`); err != nil {
		t.Fatalf("seed door: %v", err)
	}
	if _, err := h.Conn.Exec(`INSERT INTO modules(module_id, door_id, display_name, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES ('ac-0000000000a1','front','Front reader',1,1,0,0)`); err != nil {
		t.Fatalf("seed module: %v", err)
	}
	h.discover("ac-0000000000ae")
	if _, err := h.Conn.Exec(`INSERT INTO modules(module_id, location, module_type, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES ('pm-0000000000c1','Front desk','provisioning_enrollment_unit',1,1,0,0)`); err != nil {
		t.Fatalf("seed PEU: %v", err)
	}
	f := uiFixture{harness: h, member: "eeeeeeee-0000-4000-8000-0000000000f1", pending: "eeeeeeee-0000-4000-8000-0000000000f2"}
	h.seedActiveMember(f.member)
	if err := h.Members.SetMemberLabel(ctx, f.member, "Alice Example"); err != nil {
		t.Fatal(err)
	}
	h.enroll(f.member, "04:A3:2B:1C")
	h.grant(f.member, "front")
	h.decide("ac-0000000000a1", "04:A3:2B:1C") // one access event for the history table

	// Module health and denials for the dashboard and the log pages. The front
	// reader reports a strike fault; the rear reader runs older firmware (no
	// health fields, so NULL, not false) and was last heard two days ago; the
	// PEU has never been seen.
	yes, no := true, false
	h.heartbeat(types.HeartbeatRequest{ModuleID: "ac-0000000000a1", FirmwareVersion: "1.4.0", Sequence: 1,
		ReaderOK: &yes, StrikeOK: &no, DoorClosed: &yes, DroppedEvents: 3})
	h.seedDoor("rear")
	if _, err := h.Conn.Exec(`INSERT INTO modules(module_id, door_id, display_name, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES ('ac-0000000000e1','rear','Rear reader',1,1,0,0)`); err != nil {
		t.Fatalf("seed rear module: %v", err)
	}
	h.heartbeat(types.HeartbeatRequest{ModuleID: "ac-0000000000e1", FirmwareVersion: "1.2.0", Sequence: 1})
	h.decide("ac-0000000000a1", "04:00:00:99") // credential_not_found
	h.decide("ac-0000000000e1", "04:A3:2B:1C") // credential_not_authorized: no grant on the rear door
	// Age the rear reader last: Decide refreshes a module's last-seen time.
	twoDays := (48 * time.Hour).Milliseconds()
	for _, q := range []string{
		`UPDATE module_heartbeats SET received_at_ms = received_at_ms - ? WHERE module_id = 'ac-0000000000e1'`,
		`UPDATE modules SET last_seen_at_ms = last_seen_at_ms - ? WHERE module_id = 'ac-0000000000e1'`,
	} {
		if _, err := h.Conn.Exec(q, twoDays); err != nil {
			t.Fatalf("age rear module: %v", err)
		}
	}

	if err := h.Members.CreateMember(ctx, f.pending, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.Roles.CreateRole(ctx, "crew", "Crew", "test role"); err != nil {
		t.Fatal(err)
	}
	f.operatorUUID = "uuid-ui-operator"
	if err := h.AdminUsers.CreateAdminUser(ctx, f.operatorUUID, "olivia", "x", "operator"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (h *harness) getPage(path string, c *http.Cookie) (*http.Response, string) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, h.TS.URL+path, nil)
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// pages lists every admin UI page the fixture can render, one per template
// state the fixture seeds.
func (f uiFixture) pages() []string {
	return []string{
		"/admin/ui/",
		"/admin/ui/change-password",
		"/admin/ui/users",
		"/admin/ui/users/new",
		"/admin/ui/users/" + f.operatorUUID,
		"/admin/ui/roles",
		"/admin/ui/roles/new",
		"/admin/ui/roles/crew",
		"/admin/ui/roles/admin",
		"/admin/ui/members",
		"/admin/ui/members/pending",
		"/admin/ui/members/new",
		"/admin/ui/members/" + f.member,
		"/admin/ui/members/" + f.pending,
		"/admin/ui/members/" + f.member + "/edit",
		"/admin/ui/modules",
		"/admin/ui/modules?all=1",
		"/admin/ui/modules?state=stale",
		"/admin/ui/members?q=alice&status=active",
		"/admin/ui/users?role=operator",
		"/admin/ui/doors?state=retired",
		"/admin/ui/modules/ac-0000000000a1",
		"/admin/ui/modules/ac-0000000000ae",
		"/admin/ui/modules/pm-0000000000c1",
		"/admin/ui/doors",
		"/admin/ui/doors?all=1",
		"/admin/ui/doors/new",
		"/admin/ui/doors/front",
		"/admin/ui/doors/rear",
		"/admin/ui/modules/ac-0000000000e1",
		"/admin/ui/modules/ac-0000000000a1/replace",
		"/admin/ui/access-events",
		"/admin/ui/access-events?result=denied&member=" + f.member,
		"/admin/ui/access-events?until=2001-01-01",
		"/admin/ui/audit",
		"/admin/ui/audit?subject=member&subject_id=" + f.member,
		"/admin/ui/audit?result=failure&until=2001-01-01",
	}
}

// Every page must render completely. Template execution errors are dropped
// after the 200 header is sent, so a broken page shows up as a document that
// never reaches </html>.
func TestUI_EveryPageRenders(t *testing.T) {
	f := newUIFixture(t)
	pages := f.pages()
	for _, p := range pages {
		t.Run(p, func(t *testing.T) {
			resp, body := f.getPage(p, f.Admin)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d: %.200s", resp.StatusCode, body)
			}
			if !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
				t.Errorf("Content-Type %q", resp.Header.Get("Content-Type"))
			}
			if !strings.Contains(body, "</html>") {
				t.Fatalf("page truncated (template execution error?): ...%s", tail(body, 300))
			}
		})
	}

	t.Run("login page (anonymous)", func(t *testing.T) {
		resp, body := f.getPage("/admin/ui/login?flash=Session+expired", nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "</html>") || !strings.Contains(body, "Session expired") {
			t.Fatalf("login page: status %d, flash shown=%v", resp.StatusCode, strings.Contains(body, "Session expired"))
		}
	})
}

// The fixture data later pages depend on must actually be there: a seeding
// step that silently did nothing would leave their tests rendering empty
// tables.
func TestUIFixture_SeedsOperationalData(t *testing.T) {
	f := newUIFixture(t)
	rows, err := f.Conn.Query(`SELECT decision_reason FROM access_events ORDER BY access_event_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		reasons = append(reasons, r)
	}
	if want := "credential_allowed credential_not_found credential_not_authorized"; strings.Join(reasons, " ") != want {
		t.Errorf("access event reasons = %v, want %s", reasons, want)
	}

	var strike, reader, doorClosed, dropped *int
	if err := f.Conn.QueryRow(`SELECT strike_ok, reader_ok, door_closed, dropped_events FROM module_heartbeats WHERE module_id = 'ac-0000000000a1'`).
		Scan(&strike, &reader, &doorClosed, &dropped); err != nil {
		t.Fatal(err)
	}
	if strike == nil || *strike != 0 || reader == nil || *reader != 1 || doorClosed == nil || *doorClosed != 1 || dropped == nil || *dropped != 3 {
		t.Errorf("front reader health not recorded as reported")
	}
	if err := f.Conn.QueryRow(`SELECT strike_ok, reader_ok FROM module_heartbeats WHERE module_id = 'ac-0000000000e1'`).Scan(&strike, &reader); err != nil {
		t.Fatal(err)
	}
	if strike != nil || reader != nil {
		t.Errorf("rear reader health should be NULL (not reported), got strike=%v reader=%v", strike, reader)
	}

	ages := map[string]*int64{}
	for _, id := range []string{"ac-0000000000a1", "ac-0000000000e1", "pm-0000000000c1"} {
		var ms *int64
		if err := f.Conn.QueryRow(`SELECT last_seen_at_ms FROM modules WHERE module_id = ?`, id).Scan(&ms); err != nil {
			t.Fatal(err)
		}
		ages[id] = ms
	}
	now := time.Now().UnixMilli()
	if ms := ages["ac-0000000000a1"]; ms == nil || now-*ms > time.Minute.Milliseconds() {
		t.Errorf("front reader should be freshly seen, last_seen_at_ms = %v", ms)
	}
	if ms := ages["ac-0000000000e1"]; ms == nil || now-*ms < (47*time.Hour).Milliseconds() {
		t.Errorf("rear reader should be two days stale, last_seen_at_ms = %v", ms)
	}
	if ms := ages["pm-0000000000c1"]; ms != nil {
		t.Errorf("PEU should never have been seen, last_seen_at_ms = %v", *ms)
	}
}

// No page nests a form: HTML drops the inner <form> tag, so the inner
// form's button would submit the outer form to the wrong action.
func TestUI_NoNestedForms(t *testing.T) {
	f := newUIFixture(t)
	tagRe := regexp.MustCompile(`(?i)<(/?)form\b`)
	for _, p := range f.pages() {
		_, body := f.getPage(p, f.Admin)
		depth := 0
		for _, m := range tagRe.FindAllStringSubmatch(body, -1) {
			if m[1] == "/" {
				depth--
				continue
			}
			if depth > 0 {
				t.Errorf("%s: a <form> opens inside another form", p)
				break
			}
			depth++
		}
	}
}

func TestUI_DetailPagesForMissingRecords(t *testing.T) {
	f := newUIFixture(t)
	for _, p := range []string{
		"/admin/ui/users/no-such-user",
		"/admin/ui/roles/no-such-role",
		"/admin/ui/members/no-such-member",
		"/admin/ui/modules/no-such-module",
		"/admin/ui/doors/no-such-door",
	} {
		if resp, _ := f.getPage(p, f.Admin); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", p, resp.StatusCode)
		}
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// flashOf extracts the flash message and type from a redirect.
func flashOf(t testing.TB, resp *http.Response) (dest, msg, kind string) {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d, want 303", resp.StatusCode)
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u.Path, u.Query().Get("flash"), u.Query().Get("ft")
}

// Flash messages containing non-ASCII text must survive the redirect intact.
func TestUI_FlashPreservesUnicode(t *testing.T) {
	f := newUIFixture(t)
	resp := f.postForm("/admin/ui/members/"+f.member+"/credential", url.Values{"credential_id": {"bad"}}, f.Admin)
	resp.Body.Close()
	_, msg, kind := flashOf(t, resp)
	if kind != "error" || !strings.Contains(msg, "Invalid credential UID — use colon-separated hex") {
		t.Fatalf("flash = %q (%s)", msg, kind)
	}
}

// The authorization tables must offer Revoke on active grants and the door
// page must offer its grant form. Both were silently cut off by template
// errors before.
func TestUI_DetailPagesOfferRevokeAndGrant(t *testing.T) {
	f := newUIFixture(t)
	_, member := f.getPage("/admin/ui/members/"+f.member, f.Admin)
	if !strings.Contains(member, `action="/admin/ui/members/`+f.member+`/authorizations/front/revoke"`) {
		t.Error("member page has no Revoke form for its active grant")
	}
	_, door := f.getPage("/admin/ui/doors/front", f.Admin)
	if !strings.Contains(door, `action="/admin/ui/doors/front/authorizations/`+f.member+`/revoke"`) {
		t.Error("door page has no Revoke form for its active grant")
	}
	// Members that can be given a door are offered; an archived one is not.
	for _, m := range []string{f.member, f.pending} {
		if !strings.Contains(door, `<option value="`+m+`">`) {
			t.Errorf("door page grant form does not list member %s", m)
		}
	}
	const gone = "eeeeeeee-0000-4000-8000-0000000000f9"
	if err := f.Members.CreateMember(context.Background(), gone, "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Members.ArchiveMember(context.Background(), gone, "", false); err != nil {
		t.Fatal(err)
	}
	if _, door := f.getPage("/admin/ui/doors/front", f.Admin); strings.Contains(door, `<option value="`+gone+`">`) {
		t.Error("door page grant form lists an archived member")
	}
	if !strings.Contains(door, `href="/admin/ui/modules/ac-0000000000a1"`) {
		t.Error("door page does not list its module")
	}
}

// A commissioned module's page offers no way to change its door or type, and
// a discovered module's page offers commissioning.
func TestUI_ModulePageBindingIsFixed(t *testing.T) {
	f := newUIFixture(t)
	_, active := f.getPage("/admin/ui/modules/ac-0000000000a1", f.Admin)
	for _, forbidden := range []string{`/commission"`, `name="door_id"`, `name="module_type"`, `/delete"`} {
		if strings.Contains(active, forbidden) {
			t.Errorf("commissioned module page contains %s", forbidden)
		}
	}
	if !strings.Contains(active, `action="/admin/ui/modules/ac-0000000000a1/details"`) || !strings.Contains(active, `action="/admin/ui/modules/ac-0000000000a1/revoke"`) {
		t.Error("commissioned module page lacks the details or revoke form")
	}
	_, discovered := f.getPage("/admin/ui/modules/ac-0000000000ae", f.Admin)
	if !strings.Contains(discovered, `action="/admin/ui/modules/ac-0000000000ae/commission"`) {
		t.Error("discovered module page lacks the commission form")
	}
}

// Render the pages again in the other states their templates branch on.
func TestUI_PagesRenderInEveryState(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()

	if _, err := f.DoorAuths.RevokeAuthorization(ctx, f.member, "front", ""); err != nil {
		t.Fatal(err)
	}
	link := f.member
	if err := f.AdminUsers.SetAdminUserMemberLink(ctx, f.operatorUUID, &link); err != nil {
		t.Fatal(err)
	}
	exp := mustTime(t, "2030-01-01T00:00:00Z")
	if err := f.AdminUsers.SetAdminUserExpiry(ctx, f.operatorUUID, &exp); err != nil {
		t.Fatal(err)
	}
	if err := f.Members.UpdateMemberPolicy(ctx, f.member, &exp, intp(30)); err != nil {
		t.Fatal(err)
	}
	pages := []string{"/admin/ui/members/" + f.member, "/admin/ui/modules/ac-0000000000a1", "/admin/ui/doors/front", "/admin/ui/users/" + f.operatorUUID, "/admin/ui/users", "/admin/ui/members/" + f.member + "/edit"}

	render := func(state string) {
		for _, p := range pages {
			resp, body := f.getPage(p, f.Admin)
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, "</html>") {
				t.Errorf("%s, %s: status %d, complete=%v", state, p, resp.StatusCode, strings.Contains(body, "</html>"))
			}
		}
	}
	render("revoked grant, linked and expiring account")

	if _, err := f.Members.ArchiveMember(ctx, f.member, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Conn.Exec(`UPDATE modules SET revoked_at_ms = 1, enabled = 0 WHERE module_id = 'ac-0000000000a1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Conn.Exec(`UPDATE doors SET retired_at_ms = 1 WHERE door_id = 'front'`); err != nil {
		t.Fatal(err)
	}
	render("archived member, revoked module, retired door")
}

func intp(n int) *int { return &n }

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
