package httpapi_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// The Settings page shows the nightly start time; an admin changes it from
// the page or REST, a viewer sees it read-only, and a bad value is refused.
func TestSettings_NightlyStartTime(t *testing.T) {
	h := newHarness(t, harnessOptions{})

	_, page := h.getPage("/admin/ui/settings", h.Admin)
	if !strings.Contains(page, `name="nightly_start_time"`) || !strings.Contains(page, `value="02:00"`) || !strings.Contains(page, "No run since the server started") {
		t.Fatalf("settings page lacks the editable default start time:\n%s", page)
	}
	if !strings.Contains(page, `href="/admin/ui/settings"`) {
		t.Error("nav lacks the Settings link")
	}

	r := h.postForm("/admin/ui/settings/nightly-start-time", url.Values{"nightly_start_time": {"03:15"}}, h.Admin)
	r.Body.Close()
	if dest, msg, kind := flashOf(t, r); dest != "/admin/ui/settings" || kind != "success" {
		t.Fatalf("save: %s %q %s", dest, msg, kind)
	}
	r = h.postForm("/admin/ui/settings/nightly-start-time", url.Values{"nightly_start_time": {"25:00"}}, h.Admin)
	r.Body.Close()
	if _, _, kind := flashOf(t, r); kind != "error" {
		t.Fatalf("bad value: flash %s, want error", kind)
	}

	var got struct {
		NightlyStartTime string `json:"nightly_start_time"`
		TimeZone         string `json:"time_zone"`
	}
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/settings", nil, h.Admin), &got)
	if got.NightlyStartTime != "03:15" || got.TimeZone != "UTC" {
		t.Fatalf("GET settings = %+v", got)
	}
	if resp := h.rest(http.MethodPut, "/admin/v1/settings/nightly-start-time", map[string]string{"value": "4:00"}, h.Admin); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("REST bad value: status %d", resp.StatusCode)
	}
	if resp := h.rest(http.MethodPut, "/admin/v1/settings/nightly-start-time", map[string]string{"value": "04:00"}, h.Admin); resp.StatusCode != http.StatusOK {
		t.Fatalf("REST save: status %d", resp.StatusCode)
	}

	viewer := h.sessionWith([]string{"settings.view"}, false)
	_, page = h.getPage("/admin/ui/settings", viewer)
	if strings.Contains(page, `name="nightly_start_time"`) || !strings.Contains(page, "04:00 UTC") {
		t.Errorf("viewer page should show the time read-only:\n%s", page)
	}
}
