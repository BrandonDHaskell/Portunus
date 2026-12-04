package httpapi

import (
	"slices"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// Every action the services record has text in the viewer, and the map
// holds nothing else.
func TestAuditActionTexts(t *testing.T) {
	actions := service.AuditActions()
	for _, a := range actions {
		if _, ok := auditActionTexts[a]; !ok {
			t.Errorf("audit action %q has no entry in auditActionTexts", a)
		}
	}
	for a := range auditActionTexts {
		if !slices.Contains(actions, a) {
			t.Errorf("auditActionTexts has %q, which is not in service.AuditActions", a)
		}
	}
}

func TestAuditDetailFields(t *testing.T) {
	// A change recorded with previous_ twins reads as old → new; a pair
	// that did not change is left out.
	fields, plain := auditDetailFields(types.AuditLogEntry{
		Details: `{"display_name":"Back reader","previous_display_name":"Rear reader","location":"","previous_location":""}`,
	})
	if plain != "" || len(fields) != 1 {
		t.Fatalf("fields %+v, plain %q", fields, plain)
	}
	if f := fields[0]; f.Key != "Display name" || !f.Changed || f.Old != "Rear reader" || f.Value != "Back reader" {
		t.Errorf("display name field = %+v", f)
	}

	// A failure reason reads as words; a credential UUID is marked for linking.
	fields, _ = auditDetailFields(types.AuditLogEntry{
		Details: `{"reason":"credential_not_approved","credential_id":"m-1"}`,
	})
	if fields[0].Key != "Credential" || fields[0].CredentialID != "m-1" || fields[1].Value != "Credential not approved" {
		t.Errorf("fields = %+v", fields)
	}

	// Older console-account entries are plain text, not JSON.
	if fields, plain := auditDetailFields(types.AuditLogEntry{Details: "olivia:operator"}); fields != nil || plain != "olivia:operator" {
		t.Errorf("plain text details: fields %+v, plain %q", fields, plain)
	}
	if fields, plain := auditDetailFields(types.AuditLogEntry{}); fields != nil || plain != "" {
		t.Errorf("empty details: %+v %q", fields, plain)
	}
	if got := detailValue(nil); got != "—" {
		t.Errorf("null = %q", got)
	}
	if got := detailValue([]any{"door.list", "credential.list"}); got != "door.list, credential.list" {
		t.Errorf("list = %q", got)
	}
	if got := detailValue([]any{}); got != "none" {
		t.Errorf("empty list = %q", got)
	}
	if got := detailValue(float64(3)); got != "3" {
		t.Errorf("number = %q", got)
	}
}
