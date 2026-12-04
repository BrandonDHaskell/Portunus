package httpapi_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Every revocation, archival and disable, and every other change to a
// credential, module, door or authorization, must leave an audit row naming the
// admin who did it and where from, whether it came through the UI or REST.
func TestAuditCoverage_EveryMutationIsRecorded(t *testing.T) {
	type step struct {
		name     string
		do       func(f uiFixture)
		action   string
		resource func(f uiFixture) string
	}
	form := func(path string, v url.Values) func(f uiFixture) {
		return func(f uiFixture) {
			r := f.postForm(path, v, f.Admin)
			r.Body.Close()
		}
	}
	rest := func(method, path string, body any) func(f uiFixture) {
		return func(f uiFixture) { f.rest(method, path, body, f.Admin) }
	}
	credential := func(f uiFixture) string { return f.credential }
	fixed := func(id string) func(uiFixture) string { return func(uiFixture) string { return id } }

	steps := []step{
		// UI
		{"ui credential disable", func(f uiFixture) { form("/admin/ui/credentials/"+f.credential+"/disable", nil)(f) }, "credential.disable", credential},
		{"ui credential enable", func(f uiFixture) { form("/admin/ui/credentials/"+f.credential+"/enable", nil)(f) }, "credential.enable", credential},
		{"ui credential policy", func(f uiFixture) {
			form("/admin/ui/credentials/"+f.credential+"/edit", url.Values{"inactivity_limit_days": {"45"}})(f)
		}, "credential.policy_update", credential},
		{"ui first door (credential page)", func(f uiFixture) {
			form("/admin/ui/credentials/"+f.pending+"/grants", url.Values{"door_id": {"front"}})(f)
		}, "credential.state", func(f uiFixture) string { return f.pending }},
		{"ui revoke grant (credential page)", func(f uiFixture) {
			form("/admin/ui/credentials/"+f.credential+"/grants/front/revoke", nil)(f)
		}, "door_grant.revoked", fixed("front")},
		{"ui grant (door page)", func(f uiFixture) {
			form("/admin/ui/doors/front/grants", url.Values{"credential_id": {f.credential}})(f)
		}, "door_grant.granted", fixed("front")},
		{"ui revoke grant (door page)", func(f uiFixture) {
			form("/admin/ui/doors/front/grants/"+f.credential+"/revoke", nil)(f)
		}, "door_grant.revoked", fixed("front")},
		{"ui door create", form("/admin/ui/doors", url.Values{"door_id": {"side"}, "name": {"Side"}}), "door.register", fixed("side")},
		{"ui module commission", func(f uiFixture) {
			f.discover("ac-0000000000b1")
			form("/admin/ui/modules/ac-0000000000b1/commission", url.Values{"door_id": {"side"}})(f)
		}, "module.commission", fixed("ac-0000000000b1")},
		{"ui module details", form("/admin/ui/modules/ac-0000000000b1/details", url.Values{"display_name": {"Side reader"}}), "module.update_details", fixed("ac-0000000000b1")},
		{"ui module revoke", form("/admin/ui/modules/ac-0000000000b1/revoke", nil), "module.revoke", fixed("ac-0000000000b1")},
		{"ui door retire", form("/admin/ui/doors/side/retire", nil), "door.retire", fixed("side")},
		{"ui credential archive", func(f uiFixture) { form("/admin/ui/credentials/"+f.credential+"/archive", nil)(f) }, "credential.archive", credential},

		{"ui role update", form("/admin/ui/roles/crew", url.Values{"name": {"Crew leads"}, "description": {"renamed"}}), "role.update", fixed("crew")},
		{"ui role permissions", form("/admin/ui/roles/crew/permissions", url.Values{"permission": {"credential.list", "door.list"}}), "role.permissions_set", fixed("crew")},
		{"ui role create", form("/admin/ui/roles", url.Values{"name": {"night"}}), "role.create", fixed("night")},
		{"ui role archive", form("/admin/ui/roles/night/archive", nil), "role.archive", fixed("night")},
		{"ui role restore", form("/admin/ui/roles/night/restore", nil), "role.restore", fixed("night")},

		// REST
		{"rest door register", rest(http.MethodPost, "/admin/v1/doors", map[string]string{"door_id": "back", "name": "Back"}), "door.register", fixed("back")},
		{"rest module commission", func(f uiFixture) {
			f.discover("ac-0000000000b2")
			rest(http.MethodPost, "/admin/v1/modules/ac-0000000000b2/commission", map[string]string{"door_id": "back"})(f)
		}, "module.commission", fixed("ac-0000000000b2")},
		{"rest module details", rest(http.MethodPost, "/admin/v1/modules/ac-0000000000b2/details", map[string]string{"display_name": "Back reader"}), "module.update_details", fixed("ac-0000000000b2")},
		{"rest grant", func(f uiFixture) {
			rest(http.MethodPost, "/admin/v1/doors/back/grants", map[string]string{"credential_id": f.pending})(f)
		}, "door_grant.granted", fixed("back")},
		{"rest revoke grant", func(f uiFixture) {
			rest(http.MethodDelete, "/admin/v1/doors/back/grants/"+f.pending, nil)(f)
		}, "door_grant.revoked", fixed("back")},
		{"rest module replace", func(f uiFixture) {
			f.discover("ac-0000000000b3")
			rest(http.MethodPost, "/admin/v1/modules/ac-0000000000b2/replace", map[string]string{"new_module_id": "ac-0000000000b3"})(f)
		}, "module.replace", fixed("ac-0000000000b2")},
		{"rest module revoke", rest(http.MethodPost, "/admin/v1/modules/ac-0000000000b3/revoke", nil), "module.revoke", fixed("ac-0000000000b3")},
		{"rest door retire", rest(http.MethodPost, "/admin/v1/doors/back/retire", nil), "door.retire", fixed("back")},
	}

	f := newUIFixture(t)
	admin := f.adminUUID()
	for _, s := range steps {
		before := len(f.auditFor(s.action, s.resource(f)))
		s.do(f)
		after := f.auditFor(s.action, s.resource(f))
		if len(after) <= before {
			t.Errorf("%s: no new %s audit entry for %s", s.name, s.action, s.resource(f))
			continue
		}
		e := after[0] // newest first
		if e.ActorUUID != admin || !strings.HasPrefix(e.IPAddress, "127.0.0.1:") {
			t.Errorf("%s: audit actor=%q ip=%q, want admin %q from 127.0.0.1", s.name, e.ActorUUID, e.IPAddress, admin)
		}
	}

	// REST credential operations on a fresh credential.
	var created struct {
		Credential struct {
			UUID string `json:"credential_id"`
		} `json:"credential"`
	}
	decodeJSON(t, f.rest(http.MethodPost, "/admin/v1/credentials", map[string]any{"card_uid": "04:44:55:66"}, f.Admin), &created)
	m := created.Credential.UUID
	f.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/disable", nil, f.Admin)
	f.rest(http.MethodPost, "/admin/v1/credentials/"+m+"/archive", nil, f.Admin)
	for _, action := range []string{"credential.create", "credential.disable", "credential.archive"} {
		got := f.auditFor(action, m)
		if len(got) != 1 || got[0].ActorUUID != admin || got[0].Result != "success" {
			t.Errorf("REST %s: %d entries %+v", action, len(got), got)
		}
	}

	// Session revocations.
	c := f.loginAs("admin")
	f.rest(http.MethodPost, "/admin/v1/logout", nil, c)
	if got := f.auditFor("admin_user.logout", admin); len(got) == 0 {
		t.Error("logout not audited")
	}

	// Every action just recorded reads as text on the audit log page, with
	// its code kept in the tooltip.
	entries, err := f.Audit.ListAuditEntries(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	_, page := f.getPage("/admin/ui/audit?limit=200", f.Admin)
	seen := map[string]bool{}
	for _, e := range entries {
		if seen[e.Action] {
			continue
		}
		seen[e.Action] = true
		if !strings.Contains(page, `title="`+e.Action+`">`) || strings.Contains(page, `title="`+e.Action+`">`+e.Action+`<`) {
			t.Errorf("audit page does not show %s as readable text", e.Action)
		}
	}
	if len(seen) < 15 {
		t.Errorf("only %d distinct actions recorded; the coverage steps changed?", len(seen))
	}
}

// auditFor returns audit entries for one action and resource, newest first.
func (h *harness) auditFor(action, resourceID string) []auditRow {
	h.t.Helper()
	entries, err := h.Audit.ListAuditEntries(context.Background(), 1000)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []auditRow
	for _, e := range entries {
		if e.Action == action && e.ResourceID == resourceID {
			out = append(out, auditRow{ActorUUID: e.ActorUUID, IPAddress: e.IPAddress, Result: e.Result})
		}
	}
	return out
}

type auditRow struct{ ActorUUID, IPAddress, Result string }
