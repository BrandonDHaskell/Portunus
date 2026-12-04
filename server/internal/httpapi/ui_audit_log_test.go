package httpapi_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

type auditEntryJSON struct {
	ID            string `json:"id"`
	ActorUsername string `json:"actor_username"`
	ActorType     string `json:"actor_type"`
	Action        string `json:"action"`
	ResourceType  string `json:"resource_type"`
	ResourceID    string `json:"resource_id"`
	ResourceName  string `json:"resource_name"`
	CredentialID  string `json:"credential_id"`
	Result        string `json:"result"`
}

type auditPageJSON struct {
	Entries    []auditEntryJSON `json:"entries"`
	NextBefore string           `json:"next_before"`
}

func (f uiFixture) auditLog(t *testing.T, q url.Values) auditPageJSON {
	t.Helper()
	resp := f.rest(http.MethodGet, "/admin/v1/audit?"+q.Encode(), nil, f.Admin)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET audit?%s: %d %s", q.Encode(), resp.StatusCode, b)
	}
	var p auditPageJSON
	decodeJSON(t, resp, &p)
	return p
}

// auditedFixture adds audited changes the fixture's direct store writes do
// not make: a grant of the rear door to the credential (recorded against the
// door), a rename of the front reader, and a refused grant (to an archived
// credential).
func auditedFixture(t *testing.T) uiFixture {
	t.Helper()
	f := newUIFixture(t)
	const archived = "eeeeeeee-0000-4000-8000-0000000000f8"
	if err := f.Credentials.CreateCredential(context.Background(), archived, "", testHash(archived), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Credentials.ArchiveCredential(context.Background(), archived, ""); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		path string
		form url.Values
	}{
		{"/admin/ui/doors/rear/grants", url.Values{"credential_id": {f.credential}}},
		{"/admin/ui/modules/ac-0000000000a1/details", url.Values{"display_name": {"Main entrance"}, "location": {""}}},
		{"/admin/ui/doors/rear/grants", url.Values{"credential_id": {archived}}}, // refused: archived
	} {
		r := f.postForm(step.path, step.form, f.Admin)
		r.Body.Close()
	}
	return f
}

func TestAuditLog_HistoryPanels(t *testing.T) {
	f := auditedFixture(t)

	// The credential's History includes the grant, though it is recorded
	// against the door.
	_, body := f.getPage("/admin/ui/credentials/"+f.credential, f.Admin)
	h := section(t, body, "history")
	if !strings.Contains(h, `title="door_grant.granted">Granted door access`) || !strings.Contains(h, `href="/admin/ui/doors/rear"`) {
		t.Errorf("credential History lacks the rear door grant: %s", h)
	}
	if !strings.Contains(h, "subject=credential&amp;subject_id="+f.credential) {
		t.Error("credential History does not link to the full filtered log")
	}

	// The door's History shows both grants on it, the refused one too.
	_, body = f.getPage("/admin/ui/doors/rear", f.Admin)
	h = section(t, body, "history")
	if strings.Count(h, `title="door_grant.granted"`) != 2 || !strings.Contains(h, "Refused") || !strings.Contains(h, "Credential archived") {
		t.Errorf("rear door History: %s", h)
	}
	if !strings.Contains(h, ">"+f.credential+"</span></a>") {
		t.Error("rear door History does not link the granted credential by ID")
	}

	// The module's History shows the rename as old → new.
	_, body = f.getPage("/admin/ui/modules/ac-0000000000a1", f.Admin)
	h = section(t, body, "history")
	if !strings.Contains(h, "Front reader → Main entrance") {
		t.Errorf("module History lacks the rename: %s", h)
	}

	for _, p := range []string{"/admin/ui/users/" + f.operatorUUID, "/admin/ui/roles/crew"} {
		if _, body := f.getPage(p, f.Admin); !strings.Contains(body, `id="history"`) {
			t.Errorf("%s has no History panel", p)
		}
	}

	// The subject's full log carries the same selection.
	_, full := f.getPage("/admin/ui/audit?subject=credential&subject_id="+f.credential, f.Admin)
	if !strings.Contains(full, "History of credential "+f.credential) || !strings.Contains(full, "Granted door access") {
		t.Error("the subject's audit log page does not show its History")
	}
}

func TestAuditLog_Filters(t *testing.T) {
	f := auditedFixture(t)
	q := func(v url.Values) []auditEntryJSON { return f.auditLog(t, v).Entries }

	grants := q(url.Values{"action": {"door_grant.granted"}})
	if len(grants) != 2 || grants[0].Result != "failure" || grants[1].CredentialID != f.credential || grants[1].ResourceName != "rear" {
		t.Errorf("grants = %+v", grants)
	}
	if got := q(url.Values{"result": {"failure"}}); len(got) != 1 || got[0].Action != "door_grant.granted" {
		t.Errorf("failures = %+v", got)
	}
	if got := q(url.Values{"resource_type": {"module"}, "resource": {"ac-0000000000a1"}}); len(got) != 1 || got[0].ResourceName != "Main entrance" || got[0].ActorUsername != "admin" {
		t.Errorf("module entries = %+v", got)
	}
	// The fixture's three steps, and the admin's sign-in.
	if got := q(url.Values{"actor": {f.adminUUID()}}); len(got) != 4 {
		t.Errorf("admin's entries = %d, want 4", len(got))
	}
	if got := q(url.Values{"until": {"2001-01-01"}}); len(got) != 0 {
		t.Errorf("entries before 2001 = %+v", got)
	}

	for _, bad := range []string{
		"action=not.an.action", "resource_type=planet", "result=maybe", "before=12345", "before=x.y",
		"subject=credential", "subject=planet&subject_id=x", "actor=" + strings.Repeat("x", 101),
	} {
		if resp := f.rest(http.MethodGet, "/admin/v1/audit?"+bad, nil, f.Admin); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("REST %s: status %d, want 400", bad, resp.StatusCode)
		}
		resp, body := f.getPage("/admin/ui/audit?"+bad, f.Admin)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "Invalid filter") {
			t.Errorf("UI %s: status %d", bad, resp.StatusCode)
		}
	}
}

func TestAuditLog_Paging(t *testing.T) {
	f := auditedFixture(t)
	all := f.auditLog(t, url.Values{"limit": {"200"}}).Entries
	if len(all) < 3 { // pages of 2 cross at least one boundary
		t.Fatalf("only %d entries", len(all))
	}
	var walked []string
	v := url.Values{"limit": {"2"}}
	for range 50 {
		p := f.auditLog(t, v)
		for _, e := range p.Entries {
			walked = append(walked, e.ID)
		}
		if p.NextBefore == "" {
			break
		}
		v.Set("before", p.NextBefore)
	}
	if len(walked) != len(all) {
		t.Fatalf("walked %d entries, want %d", len(walked), len(all))
	}
	for i := range all {
		if walked[i] != all[i].ID {
			t.Fatalf("order differs at %d", i)
		}
	}
	_, first := f.getPage("/admin/ui/audit?limit=2", f.Admin)
	if !strings.Contains(first, `id="audit-older"`) {
		t.Error("first UI page lacks Older")
	}
}

// The History panels and the nav link follow audit_log.list.
func TestAuditLog_FollowsPermission(t *testing.T) {
	f := auditedFixture(t)
	none := f.sessionWith([]string{"credential.view", "door.list", "module.get"}, false)
	for _, p := range []string{"/admin/ui/credentials/" + f.credential, "/admin/ui/doors/rear", "/admin/ui/modules/ac-0000000000a1"} {
		resp, body := f.getPage(p, none)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", p, resp.StatusCode)
		}
		if strings.Contains(body, `id="history"`) {
			t.Errorf("%s shows History without audit_log.list", p)
		}
		if strings.Contains(body, `href="/admin/ui/audit"`) {
			t.Errorf("%s links the audit log without audit_log.list", p)
		}
	}
	if resp := f.rest(http.MethodGet, "/admin/v1/audit", nil, none); resp.StatusCode != http.StatusForbidden {
		t.Errorf("REST without audit_log.list: status %d", resp.StatusCode)
	}
}

// A role's History shows its changes, renames as old → new.
func TestAuditLog_RoleHistory(t *testing.T) {
	f := newUIFixture(t)
	for _, step := range []struct {
		path string
		form url.Values
	}{
		{"/admin/ui/roles/crew", url.Values{"name": {"Crew leads"}, "description": {"test role"}}},
		{"/admin/ui/roles/crew/permissions", url.Values{"permission": {"credential.list"}}},
	} {
		r := f.postForm(step.path, step.form, f.Admin)
		r.Body.Close()
	}
	_, body := f.getPage("/admin/ui/roles/crew", f.Admin)
	h := section(t, body, "history")
	for _, want := range []string{"Crew → Crew leads", "Changed role permissions", "credential.list"} {
		if !strings.Contains(h, want) {
			t.Errorf("role History lacks %q: %s", want, h)
		}
	}
}

// A change request refused for a missing permission is audited, from the UI
// and REST alike; a page a role cannot read is not (SRV-ARCH-03).
func TestAuditLog_ForbiddenChangesRecorded(t *testing.T) {
	f := newUIFixture(t)
	viewer := f.sessionWith([]string{"door.list"}, false)

	r := f.postForm("/admin/ui/doors/rear/retire", url.Values{}, viewer)
	r.Body.Close()
	if resp := f.rest(http.MethodPost, "/admin/v1/doors/rear/retire", nil, viewer); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("REST retire: status %d, want 403", resp.StatusCode)
	}
	if resp := f.rest(http.MethodGet, "/admin/v1/audit", nil, viewer); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("REST audit read: status %d, want 403", resp.StatusCode)
	}

	entries, err := f.Audit.ListAuditEntries(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, e := range entries {
		if e.Action != "request.forbidden" {
			continue
		}
		if e.Result != "failure" || !strings.Contains(e.Details, `"permission":"door.retire"`) {
			t.Errorf("entry = %+v", e)
		}
		routes = append(routes, e.ResourceID)
	}
	slices.Sort(routes)
	want := []string{"POST /admin/ui/doors/{door_id}/retire", "POST /admin/v1/doors/{door_id}/retire"}
	if !slices.Equal(routes, want) {
		t.Fatalf("forbidden routes recorded = %v, want %v", routes, want)
	}
}
