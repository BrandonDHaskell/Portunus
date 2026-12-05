package httpapi_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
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

// The Settings page, health and the log pages show what the log archive
// does: its thresholds, how many rows wait to move, and that older records
// are not on the live pages.
func TestSettings_LogArchiveShown(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	old := time.Now().AddDate(0, 0, -200).UnixMilli()
	h.seedKnownModule("front")
	if _, err := h.Conn.Exec(`INSERT INTO access_events(module_id, door_id, received_at_ms, decision_granted, decision_reason, decided_at_ms)
		VALUES (?, 'front', ?, 0, 'credential_not_found', ?)`, chipID("front"), old, old); err != nil {
		t.Fatal(err)
	}

	_, page := h.getPage("/admin/ui/settings", h.Admin)
	if !strings.Contains(page, `id="log-archive"`) || !strings.Contains(page, `<td id="access-backlog">1</td>`) {
		t.Errorf("settings page lacks the archive backlog:\n%s", page)
	}
	_, page = h.getPage("/admin/ui/access-events", h.Admin)
	if !strings.Contains(page, `id="archive-notice"`) || !strings.Contains(page, "older than 90 days") {
		t.Error("access log lacks the archive notice")
	}
	var health struct {
		LogArchive struct {
			AccessLogAfterDays int   `json:"access_log_after_days"`
			AccessLogBacklog   int64 `json:"access_log_backlog"`
		} `json:"log_archive"`
	}
	decodeJSON(t, h.rest(http.MethodGet, "/admin/v1/health", nil, h.Admin), &health)
	if health.LogArchive.AccessLogAfterDays != 90 || health.LogArchive.AccessLogBacklog != 1 {
		t.Errorf("health log_archive = %+v", health.LogArchive)
	}
}
