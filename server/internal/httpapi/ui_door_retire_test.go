package httpapi_test

import (
	"net/http"
	"strings"
	"testing"
)

// The Retire card names the modules that block retiring, before anyone
// presses the button, and says how many grants retiring would revoke.
func TestUIRetireDoor_ShowsBlockers(t *testing.T) {
	f := newUIFixture(t)
	_, body := f.getPage("/admin/ui/doors/front", f.Admin)
	// section() stops at the next id, so the blockers box is its own section.
	if !strings.Contains(body, `id="retire-blockers"`) {
		t.Fatal("front's active module is not listed as a blocker")
	}
	blockers := section(t, body, "retire-blockers")
	if !strings.Contains(blockers, `href="/admin/ui/modules/ac-0000000000a1"`) || !strings.Contains(blockers, "Front reader") {
		t.Errorf("blockers = %s", blockers)
	}
	if !strings.Contains(blockers, `type="button" disabled>Retire permanently`) || strings.Contains(blockers, `action="/admin/ui/doors/front/retire"`) {
		t.Error("the retire button is not disabled while modules block it")
	}

	// Once its module is revoked, the door can be retired.
	resp := f.postForm("/admin/ui/modules/ac-0000000000a1/revoke", nil, f.Admin)
	resp.Body.Close()
	_, body = f.getPage("/admin/ui/doors/front", f.Admin)
	card := section(t, body, "retire")
	if strings.Contains(body, `id="retire-blockers"`) || !strings.Contains(card, `action="/admin/ui/doors/front/retire"`) {
		t.Errorf("retire card after revoking the module: %s", card)
	}
	if !strings.Contains(card, "Retiring revokes <strong>1</strong> active grant.") {
		t.Errorf("grant count missing: %s", card)
	}
	if resp := f.postForm("/admin/ui/doors/front/retire", nil, f.Admin); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("retire: status %d", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
}
