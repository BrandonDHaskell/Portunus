package service

import "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"

// Access decision reasons: the reason a door was opened or not, returned to
// the device and stored in access_events.decision_reason. Every reason Decide
// can produce is one of these constants or CredentialStateReason of a credential
// state that cannot open doors; TestDecisionReasons_AreTheOnlyReasons holds
// Decide to that, and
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

	ReasonCredentialDisabled = "credential_disabled" //nolint:gosec // G101: a reason code, not a secret

	ReasonCredentialNotAuthorized = "credential_not_authorized" //nolint:gosec // G101: a reason code, not a secret
	ReasonAuthorizationRevoked    = "authorization_revoked"
	ReasonAuthorizationExpired    = "authorization_expired"

	// The grant's schedule: it applies with no window (schedule_empty), or no
	// window covers the scan (outside_schedule).
	ReasonScheduleEmpty   = "schedule_empty"
	ReasonOutsideSchedule = "outside_schedule"

	// Recorded when the request fails with an error instead of a decision.
	ReasonCredentialLookupError = "credential_lookup_error" //nolint:gosec // G101: a reason code, not a secret
	ReasonModuleLookupError     = "module_lookup_error"
	ReasonServiceMisconfigured  = "service_misconfigured"

	// ReasonDenied is Decide's starting value: every path sets a specific
	// reason, but a path added later without one still records a deny.
	ReasonDenied = "denied"
)

// CredentialStateReason is the deny reason for a credential in a state that cannot
// open doors: credential_created, credential_inactive or credential_archived.
//
// Rows recorded before migration 0038 may also hold credential_pending,
// credential_not_provisioned, credential_suspended or credential_expired, which Decide no
// longer produces.
func CredentialStateReason(state store.CredentialState) string {
	return "credential_" + string(state)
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
		CredentialStateReason(store.CredentialStateCreated),
		CredentialStateReason(store.CredentialStateInactive),
		CredentialStateReason(store.CredentialStateArchived),
		ReasonCredentialDisabled,
		ReasonCredentialNotAuthorized,
		ReasonAuthorizationRevoked,
		ReasonScheduleEmpty,
		ReasonOutsideSchedule,
		ReasonAuthorizationExpired,
		ReasonCredentialLookupError,
		ReasonModuleLookupError,
		ReasonServiceMisconfigured,
		ReasonDenied,
	}
}
