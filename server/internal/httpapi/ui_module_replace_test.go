package httpapi_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Replacing the front reader's hardware keeps everyone's access: the credential
// granted on the door opens it through the new module with no new grant, and
// the old module is no longer trusted.
func TestUIReplaceModule_KeepsDoorAccess(t *testing.T) {
	f := newUIFixture(t)
	if resp := f.decide("ac-0000000000a1", "04:A3:2B:1C"); !resp.Granted {
		t.Fatalf("before: %+v", resp)
	}

	_, form := f.getPage("/admin/ui/modules/ac-0000000000a1/replace", f.Admin)
	if !strings.Contains(form, `<option value="ac-0000000000ae">`) {
		t.Error("the discovered module is not offered")
	}
	for _, not := range []string{"pm-0000000000c1", "ac-0000000000e1", `<option value="ac-0000000000a1"`} {
		if strings.Contains(section(t, form, "replace-form"), not) {
			t.Errorf("a commissioned module (%s) is offered as the replacement", not)
		}
	}
	// A discovered PEU cannot take over a door, so it is not offered either.
	f.discover("pm-0000000000c3")
	if _, form := f.getPage("/admin/ui/modules/ac-0000000000a1/replace", f.Admin); strings.Contains(form, `<option value="pm-0000000000c3"`) {
		t.Error("a discovered PEU is offered as an access control unit's replacement")
	}

	f.expectFlash("/admin/ui/modules/ac-0000000000a1/replace", url.Values{"new_module_id": {"ac-0000000000ae"}},
		"/admin/ui/modules/ac-0000000000ae", "success", "access to the door is unchanged")

	if resp := f.decide("ac-0000000000ae", "04:A3:2B:1C"); !resp.Granted || resp.Reason != "credential_allowed" {
		t.Errorf("through the new module: %+v, want granted with no re-grant", resp)
	}
	if resp := f.decide("ac-0000000000a1", "04:A3:2B:1C"); resp.Granted || resp.Reason != "unknown_module" {
		t.Errorf("through the old module: %+v, want unknown_module", resp)
	}
	_, door := f.getPage("/admin/ui/doors/front", f.Admin)
	if !strings.Contains(door, `href="/admin/ui/modules/ac-0000000000ae"`) {
		t.Error("the door does not list its new module")
	}
	_, newPage := f.getPage("/admin/ui/modules/ac-0000000000ae", f.Admin)
	if !strings.Contains(newPage, `value="Front reader"`) {
		t.Error("the replacement did not take the old module's display name")
	}
}

func TestUIReplaceModule_Refusals(t *testing.T) {
	f := newUIFixture(t)
	path := "/admin/ui/modules/ac-0000000000a1/replace"
	f.expectFlash(path, url.Values{"new_module_id": {""}}, path, "error", "Choose the new module")
	f.expectFlash(path, url.Values{"new_module_id": {"ac-0000000000e1"}}, path, "error", "never been commissioned")
	// A provisioning console's replacement keeps its location.
	f.discover("pm-0000000000c2")
	f.expectFlash("/admin/ui/modules/pm-0000000000c1/replace", url.Values{"new_module_id": {"pm-0000000000c2"}},
		"/admin/ui/modules/pm-0000000000c2", "success", "Replaced")
	_, c2 := f.getPage("/admin/ui/modules/pm-0000000000c2", f.Admin)
	if !strings.Contains(c2, `value="Front desk"`) {
		t.Error("the console's replacement did not keep its location")
	}
	// The old one is revoked: no further replacement from its page.
	if resp := f.postForm("/admin/ui/modules/pm-0000000000c1/replace", url.Values{"new_module_id": {"ac-0000000000ae"}}, f.Admin); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("replacing a revoked module: status %d", resp.StatusCode)
	} else if dest, _, kind := flashOf(t, resp); dest != "/admin/ui/modules/pm-0000000000c1" || kind != "error" {
		t.Errorf("replacing a revoked module: %s %s", dest, kind)
	}
}

func TestRESTReplaceModule(t *testing.T) {
	f := newUIFixture(t)
	for _, tt := range []struct {
		newID string
		code  int
		err   string
	}{
		{"ac-0000000000e1", http.StatusConflict, "replacement_not_discovered"},
		{"ac-0000000000a1", http.StatusBadRequest, "same_module"},
		{"door-legacy", http.StatusBadRequest, "invalid_module_id"},
		{"ac-0000000000ff", http.StatusNotFound, "not_found"},
	} {
		resp := f.rest(http.MethodPost, "/admin/v1/modules/ac-0000000000a1/replace", map[string]string{"new_module_id": tt.newID}, f.Admin)
		if resp.StatusCode != tt.code || errCode(t, resp) != tt.err {
			t.Errorf("%s: status %d", tt.newID, resp.StatusCode)
		}
	}
	resp := f.rest(http.MethodPost, "/admin/v1/modules/ac-0000000000a1/replace", map[string]string{"new_module_id": "ac-0000000000ae"}, f.Admin)
	var got struct {
		Replaced string `json:"replaced_module_id"`
		Module   struct {
			ModuleID string `json:"module_id"`
			DoorID   string `json:"door_id"`
		} `json:"module"`
	}
	decodeJSON(t, resp, &got)
	if got.Replaced != "ac-0000000000a1" || got.Module.ModuleID != "ac-0000000000ae" || got.Module.DoorID != "front" {
		t.Errorf("REST replace = %+v", got)
	}
}
