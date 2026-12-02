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
	service.ReasonCredentialAllowed:                         "Access granted",
	service.ReasonAllowAll:                                  "Granted by the allow-all development override",
	service.ReasonUnknownModule:                             "Reader is not registered or not commissioned",
	service.ReasonModuleNotAccessPoint:                      "Reader is an enrollment console, which does not open doors",
	service.ReasonModuleUnassigned:                          "Reader is not assigned to a door",
	service.ReasonDoorRetired:                               "Door is retired",
	service.ReasonInvalidCredentialFormat:                   "Card ID could not be read",
	service.ReasonCredentialNotFound:                        "Card is not enrolled",
	service.MemberStatusReason(store.MemberStatusSuspended): "Member is suspended",
	service.MemberStatusReason(store.MemberStatusExpired):   "Member has expired",
	service.MemberStatusReason(store.MemberStatusArchived):  "Member is archived",
	service.ReasonMemberDisabled:                            "Member is disabled",
	service.ReasonMemberPending:                             "Member is waiting for approval",
	service.ReasonMemberNotProvisioned:                      "Member enrollment is not complete",
	service.ReasonCredentialNotAuthorized:                   "Card not authorized for this door",
	service.ReasonAuthorizationRevoked:                      "Access to this door was revoked",
	service.ReasonAuthorizationExpired:                      "Access to this door has expired",
	service.ReasonMemberLookupError:                         "Server error while looking up the member",
	service.ReasonModuleLookupError:                         "Server error while looking up the reader",
	service.ReasonServiceMisconfigured:                      "Server is misconfigured and refused the request",
	service.ReasonDenied:                                    "Denied",
}

// reasonText returns the sentence for a reason code. An unknown code is
// returned as is, so a new reason shows up raw rather than disappearing.
func reasonText(code string) string {
	if s, ok := reasonTexts[code]; ok {
		return s
	}
	return code
}
