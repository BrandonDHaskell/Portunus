package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

// section returns the part of body from the element with the given id to the
// next element with an id, so assertions about one tile cannot match another.
func section(t *testing.T, body, id string) string {
	t.Helper()
	i := strings.Index(body, `id="`+id+`"`)
	if i < 0 {
		t.Fatalf("page has no #%s", id)
	}
	rest := body[i+len(`id="`+id+`"`):]
	if j := strings.Index(rest, ` id="`); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func dashboard(t *testing.T, f uiFixture, c *http.Cookie) string {
	t.Helper()
	resp, body := f.getPage("/admin/ui/", c)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "</html>") {
		t.Fatalf("dashboard: status %d, complete=%v", resp.StatusCode, strings.Contains(body, "</html>"))
	}
	return body
}

// The fixture's stale reader, strike fault, never-seen PEU, pending credential
// and denials each show, most urgent module first.
func TestUIDashboard_ShowsWhatIsWrong(t *testing.T) {
	f := newUIFixture(t)
	body := dashboard(t, f, f.Admin)

	mods := section(t, body, "module-health")
	stale, fault, never := strings.Index(mods, "ac-0000000000e1"), strings.Index(mods, "ac-0000000000a1"), strings.Index(mods, "pm-0000000000c1")
	if stale < 0 || fault < 0 || never < 0 || stale >= fault || fault >= never {
		t.Errorf("module order: stale e1 at %d, fault a1 at %d, never-seen c1 at %d; want that order", stale, fault, never)
	}
	if strings.Contains(mods, "ac-0000000000ae") {
		t.Error("a discovered (uncommissioned) module is listed")
	}
	for _, want := range []string{">Stale<", ">Fault<", ">Never seen<", "3 need attention", "stale after 2 min", `<span class="badge badge-red">Fault</span>`, "Rear reader"} {
		if !strings.Contains(mods, want) {
			t.Errorf("module health lacks %q", want)
		}
	}
	if !strings.Contains(mods, `title="Not reported"`) {
		t.Error("unreported health flags are not shown as not reported")
	}

	if p := section(t, body, "tile-pending"); !strings.Contains(p, `<div class="stat-value">1</div>`) {
		t.Errorf("pending tile: %s", p)
	}
	if d := section(t, body, "tile-denials"); !strings.Contains(d, `<div class="stat-value">2</div>`) {
		t.Errorf("denials tile: %s", d)
	}
	denials := section(t, body, "recent-denials")
	for _, want := range []string{
		`title="credential_not_authorized">Card not authorized for this door`,
		`title="credential_not_found">Card is not enrolled`,
		`href="/admin/ui/doors/rear"`,
	} {
		if !strings.Contains(denials, want) {
			t.Errorf("recent denials lack %q", want)
		}
	}
	if strings.Contains(denials, "Access granted") {
		t.Error("a granted decision is listed among denials")
	}
	if strings.Contains(body, `id="audit-failing"`) {
		t.Error("audit banner shown while the access log is healthy")
	}
}

// Each tile follows its own permission; the page never 403s.
func TestUIDashboard_TilesFollowPermissions(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	if err := f.AdminUsers.CreateAdminUser(ctx, "uuid-ui-viewer", "victor", "x", "viewer"); err != nil {
		t.Fatal(err)
	}
	tiles := []string{`id="module-health"`, `id="tile-pending"`, `id="tile-denials"`, `id="recent-denials"`}
	for _, tt := range []struct {
		name   string
		cookie *http.Cookie
		want   map[string]bool
	}{
		// The viewer role does not hold access_log.list (migration 0032).
		{"viewer", f.loginAs("victor"), map[string]bool{tiles[0]: true, tiles[1]: true}},
		{"operator", f.loginAs("olivia"), map[string]bool{tiles[0]: true, tiles[1]: true, tiles[2]: true, tiles[3]: true}},
		{"no permissions", f.sessionWith(nil, false), map[string]bool{}},
	} {
		body := dashboard(t, f, tt.cookie)
		for _, tile := range tiles {
			if got := strings.Contains(body, tile); got != tt.want[tile] {
				t.Errorf("%s: %s shown = %v, want %v", tt.name, tile, got, tt.want[tile])
			}
		}
	}
}

// A failing access log is shown to every signed-in user, and the door still
// gets its decision (availability-first).
func TestUIDashboard_AuditFailureBanner(t *testing.T) {
	f := newUIFixture(t)
	if _, err := f.Conn.Exec(`CREATE TRIGGER fail_access_events BEFORE INSERT ON access_events BEGIN SELECT RAISE(ABORT, 'test: access log unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if resp := f.decide("ac-0000000000a1", "04:A3:2B:1C"); !resp.Granted {
		t.Errorf("decision changed when the log write failed: %+v", resp)
	}
	f.decide("ac-0000000000a1", "04:A3:2B:1C")

	for name, c := range map[string]*http.Cookie{"admin": f.Admin, "no permissions": f.sessionWith(nil, false)} {
		banner := section(t, dashboard(t, f, c), "audit-failing")
		if !strings.Contains(banner, "Door decisions are not being recorded") || !strings.Contains(banner, "The last 2 access log writes failed") {
			t.Errorf("%s: banner = %s", name, banner)
		}
	}
}

// A module whose requests fail signature checks after its last verified
// contact is flagged, ahead of every other state.
func TestUIDashboard_SignatureFailing(t *testing.T) {
	f := newUIFixture(t)
	f.DeviceAuth.RecordFailure("ac-0000000000a1", "10.0.0.7", "grpc", service.ReasonBadSignature)
	mods := section(t, dashboard(t, f, f.Admin), "module-health")
	i := strings.Index(mods, "Signature failing")
	if i < 0 || strings.Index(mods, "ac-0000000000a1") > strings.Index(mods, "ac-0000000000e1") {
		t.Errorf("signature-failing a1 not shown first: %s", mods)
	}
	if !strings.Contains(mods, "1 failed") {
		t.Error("failure count not shown")
	}
}
