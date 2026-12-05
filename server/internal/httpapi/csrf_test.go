package httpapi_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A REST body that is not JSON is refused: a text/plain form post is a
// request a browser sends cross-site without asking first (SRV-AUTH-03).
func TestREST_RequiresJSONBody(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	req, err := http.NewRequest(http.MethodPost, h.TS.URL+"/admin/v1/doors",
		strings.NewReader(`{"door_id":"side","name":"Side"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/plain")
	req.AddCookie(h.Admin)
	resp := do(t, req)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType || errCode(t, resp) != "unsupported_media_type" {
		t.Fatalf("text/plain body: status %d, want 415", resp.StatusCode)
	}
	if got := h.rest(http.MethodPost, "/admin/v1/doors", map[string]string{"door_id": "side", "name": "Side"}, h.Admin); got.StatusCode >= 400 {
		t.Fatalf("JSON body: status %d", got.StatusCode)
	}
}

// A browser write from another origin (another service on the same host, at
// a different port, is the same site) is refused, though it carries the
// session cookie; the same request from the console's own origin is not.
func TestCrossOriginWritesRefused(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	post := func(fetchSite string) int {
		req, err := http.NewRequest(http.MethodPost, h.TS.URL+"/admin/ui/doors",
			strings.NewReader(url.Values{"door_id": {"side"}, "name": {"Side"}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", fetchSite)
		req.AddCookie(h.Admin)
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("same-site"); code != http.StatusForbidden {
		t.Errorf("same-site (other origin) write: status %d, want 403", code)
	}
	if code := post("same-origin"); code != http.StatusSeeOther {
		t.Errorf("same-origin write: status %d, want 303", code)
	}
}
