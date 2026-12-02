package httpapi_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func (f uiFixture) memberLabel(uuid string) string {
	f.t.Helper()
	rec, err := f.Members.GetMember(context.Background(), uuid)
	if err != nil {
		f.t.Fatal(err)
	}
	return rec.Label
}

// The fixture member's label shows wherever the member is listed.
func TestUIMemberLabel_Shown(t *testing.T) {
	f := newUIFixture(t)
	for _, tt := range []struct{ page, want string }{
		{"/admin/ui/members/" + f.member, `<div class="mt-xs" id="member-label">Alice Example</div>`},
		{"/admin/ui/members", `<div>Alice Example</div><div class="font-mono text-xs text-muted">` + f.member},
		{"/admin/ui/doors/front", `<div>Alice Example</div><a class="font-mono text-xs" href="/admin/ui/members/` + f.member},
		{"/admin/ui/doors/front", `<option value="` + f.member + `">Alice Example · ` + f.member},
		{"/admin/ui/members/" + f.member + "/edit", `name="label" type="text" maxlength="100" value="Alice Example"`},
	} {
		if _, body := f.getPage(tt.page, f.Admin); !strings.Contains(body, tt.want) {
			t.Errorf("%s lacks %s", tt.page, tt.want)
		}
	}
	// A label is HTML-escaped like any other text.
	if err := f.Members.SetMemberLabel(context.Background(), f.member, `<script>x</script>`); err != nil {
		t.Fatal(err)
	}
	if _, body := f.getPage("/admin/ui/members", f.Admin); strings.Contains(body, "<script>x") || !strings.Contains(body, "&lt;script&gt;x") {
		t.Error("label not escaped on the member list")
	}
}

func TestUIMemberLabel_Edit(t *testing.T) {
	f := newUIFixture(t)
	edit := "/admin/ui/members/" + f.member + "/edit"
	dest := "/admin/ui/members/" + f.member

	f.expectFlash(edit, url.Values{"label": {"  Bob Builder "}, "inactivity_limit_days": {"30"}}, dest, "success", "Member updated")
	if got := f.memberLabel(f.member); got != "Bob Builder" {
		t.Errorf("label = %q, want Bob Builder", got)
	}
	if n := len(f.auditFor("member.label", f.member)); n != 1 {
		t.Errorf("%d member.label audit entries after one change, want 1", n)
	}

	// Saving the form without changing the label writes no label entry.
	f.expectFlash(edit, url.Values{"label": {"Bob Builder"}, "inactivity_limit_days": {"30"}}, dest, "success", "Member updated")
	if n := len(f.auditFor("member.label", f.member)); n != 1 {
		t.Errorf("%d member.label audit entries after an unchanged save, want 1", n)
	}

	// An invalid label rejects the whole form: the policy is not saved either.
	f.expectFlash(edit, url.Values{"label": {"Bob\x1bBuilder"}, "expires_at": {"2031-01-01"}}, edit, "error", "at most 100 characters")
	rec, _ := f.Members.GetMember(context.Background(), f.member)
	if rec.Label != "Bob Builder" || rec.ExpiresAt != nil {
		t.Errorf("after a rejected form: label %q, expires %v; want both unchanged", rec.Label, rec.ExpiresAt)
	}

	// An empty field clears the label.
	f.expectFlash(edit, url.Values{"label": {""}}, dest, "success", "Member updated")
	if got := f.memberLabel(f.member); got != "" {
		t.Errorf("label after clearing = %q", got)
	}
}

func TestUIMemberLabel_ArchiveClears(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	if _, body := f.getPage("/admin/ui/members/"+f.member, f.Admin); !strings.Contains(body, `name="clear_label" value="1" checked`) {
		t.Error("archive form lacks the checked clear-label box")
	}
	if err := f.Members.SetMemberLabel(ctx, f.pending, "Carol Capture"); err != nil {
		t.Fatal(err)
	}

	f.expectFlash("/admin/ui/members/"+f.member+"/archive", url.Values{"clear_label": {"1"}}, "/admin/ui/members", "success", "archived")
	if got := f.memberLabel(f.member); got != "" {
		t.Errorf("label after archive with clearing = %q", got)
	}
	// Box unticked: the label stays.
	f.expectFlash("/admin/ui/members/"+f.pending+"/archive", url.Values{}, "/admin/ui/members", "success", "archived")
	if got := f.memberLabel(f.pending); got != "Carol Capture" {
		t.Errorf("label after archive without clearing = %q", got)
	}
}

func TestRESTMemberLabel(t *testing.T) {
	f := newUIFixture(t)
	var got struct {
		Member struct {
			Label string `json:"label"`
		} `json:"member"`
	}
	decodeJSON(t, f.rest(http.MethodGet, "/admin/v1/members/"+f.member, nil, f.Admin), &got)
	if got.Member.Label != "Alice Example" {
		t.Errorf("REST member label = %q", got.Member.Label)
	}

	archive := "/admin/v1/members/" + f.member + "/archive"
	if resp := f.rest(http.MethodPost, archive+"?clear_label=yes", nil, f.Admin); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("clear_label=yes: status %d, want 400", resp.StatusCode)
	}
	if got := f.memberLabel(f.member); got != "Alice Example" {
		t.Fatalf("a rejected archive changed the label to %q", got)
	}
	if resp := f.rest(http.MethodPost, archive+"?clear_label=true", nil, f.Admin); resp.StatusCode != http.StatusOK {
		t.Fatalf("archive: status %d", resp.StatusCode)
	}
	if got := f.memberLabel(f.member); got != "" {
		t.Errorf("label after REST archive with clear_label=true = %q", got)
	}
}
