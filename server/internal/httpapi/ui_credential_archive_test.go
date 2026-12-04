package httpapi_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Archiving revokes the credential's door grants in the same step: no door lists
// them as having access, and each door's History records the revocation.
func TestUIArchive_RevokesGrants(t *testing.T) {
	f := newUIFixture(t)
	ctx := context.Background()
	f.grant(f.credential, "rear")

	_, page := f.getPage("/admin/ui/credentials/"+f.credential, f.Admin)
	if note := section(t, page, "archive-revokes"); !strings.Contains(note, `href="/admin/ui/doors/front"`) || !strings.Contains(note, `href="/admin/ui/doors/rear"`) {
		t.Errorf("archive note does not list both doors: %s", note)
	}

	f.expectFlash("/admin/ui/credentials/"+f.credential+"/archive", url.Values{}, "/admin/ui/credentials", "success", "access to 2 doors was revoked")

	for _, door := range []string{"front", "rear"} {
		a, err := f.DoorGrants.GetAuthorization(ctx, f.credential, door)
		if err == nil && a.RevokedAt == nil {
			t.Errorf("%s grant still active after archiving", door)
		}
		_, body := f.getPage("/admin/ui/doors/"+door, f.Admin)
		if strings.Contains(body, `action="/admin/ui/doors/`+door+`/grants/`+f.credential+`/revoke"`) {
			t.Errorf("door %s still offers to revoke the archived credential's grant", door)
		}
		if !strings.Contains(section(t, body, "history"), "Revoked door access") {
			t.Errorf("door %s History does not show the revocation", door)
		}
	}
	if resp := f.decide("ac-0000000000a1", "04:A3:2B:1C"); resp.Granted {
		t.Errorf("archived credential admitted: %+v", resp)
	}
}

func TestRESTArchive_ReportsRevokedGrants(t *testing.T) {
	f := newUIFixture(t)
	var got struct {
		RevokedGrants int      `json:"revoked_grants"`
		RevokedDoors  []string `json:"revoked_doors"`
	}
	decodeJSON(t, f.rest(http.MethodPost, "/admin/v1/credentials/"+f.credential+"/archive", nil, f.Admin), &got)
	if got.RevokedGrants != 1 || len(got.RevokedDoors) != 1 || got.RevokedDoors[0] != "front" {
		t.Errorf("archive response = %+v", got)
	}
	decodeJSON(t, f.rest(http.MethodPost, "/admin/v1/credentials/"+f.pending+"/archive", nil, f.Admin), &got)
	if got.RevokedGrants != 0 || got.RevokedDoors == nil {
		t.Errorf("archiving a credential with no grants = %+v, want 0 and an empty list", got)
	}
}
