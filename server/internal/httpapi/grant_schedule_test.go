package httpapi_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// A grant made over REST can carry a schedule, the schedule can be replaced,
// and every response shows it with its derived end and summary.
func TestAdminREST_GrantSchedule(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("lab")
	c := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000s1")
	grants := "/admin/v1/doors/lab/grants"

	night := map[string]any{"applies": true, "days": map[string]any{
		"fri": map[string]any{"on": true, "start": "22:00", "duration_minutes": 480},
	}}
	expectStatus(t, h.rest(http.MethodPost, grants, map[string]any{"credential_id": c, "schedule": night}, h.Admin), http.StatusCreated, "")

	var list types.ListDoorGrantsResponse
	decodeJSON(t, h.rest(http.MethodGet, grants, nil, h.Admin), &list)
	if len(list.Authorizations) != 1 {
		t.Fatalf("%d grants", len(list.Authorizations))
	}
	got := list.Authorizations[0].Schedule
	if !got.Applies || got.Summary != "Fri 22:00-06:00 (+1 day)" || got.Days["fri"].End != "06:00" {
		t.Fatalf("schedule = %+v", got)
	}

	path := grants + "/" + c + "/schedule"
	weekday := map[string]any{"applies": true, "days": map[string]any{
		"mon": map[string]any{"on": true, "start": "08:00", "duration_minutes": 600},
	}}
	var set struct {
		Schedule types.Schedule `json:"schedule"`
	}
	decodeJSON(t, h.rest(http.MethodPut, path, weekday, h.Admin), &set)
	if set.Schedule.Summary != "Mon 08:00-18:00" {
		t.Fatalf("after PUT: %+v", set.Schedule)
	}
	h.requireAudit("door_grant.schedule_set", "lab", h.adminUUID())

	// A typo or an out-of-range value is refused, never ignored or widened.
	for name, body := range map[string]any{
		"unknown day":   map[string]any{"applies": true, "days": map[string]any{"monday": map[string]any{"on": true}}},
		"bad start":     map[string]any{"applies": true, "days": map[string]any{"mon": map[string]any{"on": true, "start": "8am", "duration_minutes": 60}}},
		"long duration": map[string]any{"applies": true, "days": map[string]any{"mon": map[string]any{"on": true, "start": "08:00", "duration_minutes": 1441}}},
		"unknown field": map[string]any{"applies": true, "everyday": true},
	} {
		resp := h.rest(http.MethodPut, path, body, h.Admin)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, resp.StatusCode)
		}
		resp.Body.Close()
	}
	expectStatus(t, h.rest(http.MethodPut, grants+"/no-such/schedule", weekday, h.Admin), http.StatusNotFound, "not_found")
	expectStatus(t, h.rest(http.MethodPost, grants, map[string]any{"credential_id": c, "schedule": map[string]any{"applies": true, "days": map[string]any{"xyz": map[string]any{}}}}, h.Admin), http.StatusBadRequest, "invalid_schedule")
}

// The console's schedule editor shows the grant's schedule and saves a new
// one; the door page then lists it.
func TestUI_GrantScheduleEditor(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.seedDoor("lab")
	c := h.seedActiveCredential("dddddddd-0000-4000-8000-0000000000s2")
	h.grant(c, "lab")
	page := "/admin/ui/doors/lab/grants/" + c + "/schedule"

	_, body := h.getPage(page, h.Admin)
	if !strings.Contains(body, `id="schedule-summary">24/7<`) || !strings.Contains(body, `name="sun_duration"`) {
		t.Fatalf("editor page lacks the current schedule or a Sunday row")
	}

	form := url.Values{"applies": {"1"}, "tue_on": {"1"}, "tue_start": {"09:30"}, "tue_duration": {"90"}}
	resp := h.postForm(page, form, h.Admin)
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, "ft=success") {
		t.Fatalf("save: %d %s", resp.StatusCode, loc)
	}
	_, door := h.getPage("/admin/ui/doors/lab", h.Admin)
	if !strings.Contains(door, "Tue 09:30-11:00") {
		t.Error("door page does not show the saved schedule")
	}

	bad := url.Values{"applies": {"1"}, "tue_on": {"1"}, "tue_start": {"25:00"}, "tue_duration": {"90"}}
	resp = h.postForm(page, bad, h.Admin)
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "ft=error") {
		t.Errorf("bad start saved: %s", loc)
	}
	if resp, _ := h.getPage("/admin/ui/doors/lab/grants/no-such/schedule", h.Admin); resp.StatusCode != http.StatusNotFound {
		t.Errorf("editor for a missing grant: %d, want 404", resp.StatusCode)
	}
}
