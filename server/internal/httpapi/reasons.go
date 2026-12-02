package httpapi

// reasonTexts maps each access decision reason code (the decision_reason
// column of access_events, documented in docs/database.md) to a sentence an
// operator can act on. TestReasonTexts fails when the docs list a code that
// is missing here, and docs:check fails when the code produces one the docs
// do not list, so a new reason cannot reach the UI without text.
var reasonTexts = map[string]string{ //nolint:gosec // G101: reason codes that mention "credential", not secrets
	"credential_allowed":        "Access granted",
	"allow_all":                 "Granted by the allow-all development override",
	"unknown_module":            "Reader is not registered or not commissioned",
	"module_not_access_point":   "Reader is an enrollment console, which does not open doors",
	"module_unassigned":         "Reader is not assigned to a door",
	"door_retired":              "Door is retired",
	"invalid_credential_format": "Card ID could not be read",
	"credential_not_found":      "Card is not enrolled",
	"member_suspended":          "Member is suspended",
	"member_expired":            "Member has expired",
	"member_archived":           "Member is archived",
	"member_disabled":           "Member is disabled",
	"member_pending":            "Member is waiting for approval",
	"member_not_provisioned":    "Member enrollment is not complete",
	"credential_not_authorized": "Card not authorized for this door",
	"authorization_revoked":     "Access to this door was revoked",
	"authorization_expired":     "Access to this door has expired",
	"member_lookup_error":       "Server error while looking up the member",
	"module_lookup_error":       "Server error while looking up the reader",
	"service_misconfigured":     "Server is misconfigured and refused the request",
}

// reasonText returns the sentence for a reason code. An unknown code is
// returned as is, so a new reason shows up raw rather than disappearing.
func reasonText(code string) string {
	if s, ok := reasonTexts[code]; ok {
		return s
	}
	return code
}
