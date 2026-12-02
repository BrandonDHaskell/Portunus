package service

import "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"

// Access decision reasons: the reason a door was opened or not, returned to
// the device and stored in access_events.decision_reason. Every reason Decide
// can produce is one of these constants or MemberStatusReason of a member
// status; TestDecisionReasons_AreTheOnlyReasons holds Decide to that, and
// DecisionReasons lists them all for the UI and the docs check.
//
// Reasons are not signed and the firmware never branches on them, but they
// must fit the Nanopb reason max_size (32 characters) in portunus.options.
const (
	ReasonCredentialAllowed = "credential_allowed" //nolint:gosec // G101: a reason code, not a secret
	ReasonAllowAll          = "allow_all"

	ReasonUnknownModule        = "unknown_module"
	ReasonModuleNotAccessPoint = "module_not_access_point"
	ReasonModuleUnassigned     = "module_unassigned"
	ReasonDoorRetired          = "door_retired"

	ReasonInvalidCredentialFormat = "invalid_credential_format" //nolint:gosec // G101: a reason code, not a secret
	ReasonCredentialNotFound      = "credential_not_found"      //nolint:gosec // G101: a reason code, not a secret

	ReasonMemberDisabled       = "member_disabled"
	ReasonMemberPending        = "member_pending"
	ReasonMemberNotProvisioned = "member_not_provisioned"

	ReasonCredentialNotAuthorized = "credential_not_authorized" //nolint:gosec // G101: a reason code, not a secret
	ReasonAuthorizationRevoked    = "authorization_revoked"
	ReasonAuthorizationExpired    = "authorization_expired"

	// Recorded when the request fails with an error instead of a decision.
	ReasonMemberLookupError    = "member_lookup_error"
	ReasonModuleLookupError    = "module_lookup_error"
	ReasonServiceMisconfigured = "service_misconfigured"

	// ReasonDenied is Decide's starting value: every path sets a specific
	// reason, but a path added later without one still records a deny.
	ReasonDenied = "denied"
)

// MemberStatusReason is the deny reason for a member whose status is not
// active, such as member_suspended.
func MemberStatusReason(status store.MemberStatus) string {
	return "member_" + string(status)
}

// DecisionReasons returns every reason Decide can produce.
func DecisionReasons() []string {
	return []string{
		ReasonCredentialAllowed,
		ReasonAllowAll,
		ReasonUnknownModule,
		ReasonModuleNotAccessPoint,
		ReasonModuleUnassigned,
		ReasonDoorRetired,
		ReasonInvalidCredentialFormat,
		ReasonCredentialNotFound,
		MemberStatusReason(store.MemberStatusSuspended),
		MemberStatusReason(store.MemberStatusExpired),
		MemberStatusReason(store.MemberStatusArchived),
		ReasonMemberDisabled,
		ReasonMemberPending,
		ReasonMemberNotProvisioned,
		ReasonCredentialNotAuthorized,
		ReasonAuthorizationRevoked,
		ReasonAuthorizationExpired,
		ReasonMemberLookupError,
		ReasonModuleLookupError,
		ReasonServiceMisconfigured,
		ReasonDenied,
	}
}
