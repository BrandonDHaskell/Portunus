package httpapi

import (
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// reasonTexts maps each access decision reason (service.DecisionReasons, the
// decision_reason column of access_events) to a sentence an operator can act
// on. TestReasonTexts fails when a reason has no text here, so a new reason
// cannot reach the UI as a bare code.
var reasonTexts = map[string]string{
	service.ReasonCredentialAllowed:                      "Access granted",
	service.ReasonAllowAll:                               "Granted by the allow-all development override",
	service.ReasonUnknownModule:                          "Reader is not registered or not commissioned",
	service.ReasonModuleNotAccessPoint:                   "Reader is an enrollment console, which does not open doors",
	service.ReasonModuleUnassigned:                       "Reader is not assigned to a door",
	service.ReasonDoorRetired:                            "Door is retired",
	service.ReasonInvalidCredentialFormat:                "Card ID could not be read",
	service.ReasonCredentialNotFound:                     "Card is not enrolled",
	service.MemberStateReason(store.MemberStateCreated):  "Member has no doors yet",
	service.MemberStateReason(store.MemberStateInactive): "Member is inactive and needs reactivating",
	service.MemberStateReason(store.MemberStateArchived): "Member is archived",
	service.ReasonMemberDisabled:                         "Member is disabled",

	service.ReasonCredentialNotAuthorized: "Card not authorized for this door",
	service.ReasonAuthorizationRevoked:    "Access to this door was revoked",
	service.ReasonAuthorizationExpired:    "Access to this door has expired",
	service.ReasonMemberLookupError:       "Server error while looking up the member",
	service.ReasonModuleLookupError:       "Server error while looking up the reader",
	service.ReasonServiceMisconfigured:    "Server is misconfigured and refused the request",
	service.ReasonDenied:                  "Denied",
}

// retiredReasonTexts covers reasons recorded before the member lifecycle
// states (migration 0038). Decide no longer produces them, but old access log
// rows still hold them.
var retiredReasonTexts = map[string]string{
	"member_pending":         "Member was waiting for approval",
	"member_not_provisioned": "Member enrollment was not complete",
	"member_suspended":       "Member was suspended",
	"member_expired":         "Member had expired",
}

// reasonText returns the sentence for a reason code. An unknown code is
// returned as is, so a new reason shows up raw rather than disappearing.
func reasonText(code string) string {
	if s, ok := reasonTexts[code]; ok {
		return s
	}
	if s, ok := retiredReasonTexts[code]; ok {
		return s
	}
	return code
}
