package service

// Audit actions: the action column of audit_log. Every audit entry the
// services write names one of these constants; TestAuditActions_AreTheOnlyActions
// holds the code to that, and AuditActions lists them all for the audit log
// viewer, which must have readable text for each.
const (
	// Credentials
	ActionCredentialCreate            = "credential.create"             //nolint:gosec // G101: an audit action name, not a secret
	ActionCredentialPolicyUpdate      = "credential.policy_update"      //nolint:gosec // G101: an audit action name, not a secret
	ActionCredentialDisable           = "credential.disable"            //nolint:gosec // G101: an audit action name, not a secret; older entries only: archived is the hold now
	ActionCredentialEnable            = "credential.enable"             //nolint:gosec // G101: an audit action name, not a secret; older entries only
	ActionCredentialArchive           = "credential.archive"            //nolint:gosec // G101: an audit action name, not a secret
	ActionCredentialCapture           = "credential.capture"            //nolint:gosec // G101: an audit action name, not a secret; a PEU captured a new card
	ActionCredentialExpire            = "credential.expire"             //nolint:gosec // G101: an audit action name, not a secret; system: hard deadline or inactivity
	ActionCredentialState             = "credential.state"              //nolint:gosec // G101: an audit action name, not a secret; a lifecycle state change with no action of its own
	ActionCredentialReactivate        = "credential.reactivate"         //nolint:gosec // G101: an audit action name, not a secret; an inactive credential back, by an account
	ActionCredentialRestore           = "credential.restore"            //nolint:gosec // G101: an audit action name, not a secret; an archived credential back, by an account
	ActionCredentialActivate          = "credential.activate"           //nolint:gosec // G101: an audit action name, not a secret; a pending credential made active by an account
	ActionCredentialSponsorEnroll     = "credential.sponsor_enroll"     //nolint:gosec // G101: an audit action name, not a secret; a credential enrolled a new card at a PEU
	ActionCredentialSponsorReactivate = "credential.sponsor_reactivate" //nolint:gosec // G101: an audit action name, not a secret; older entries only: a PEU no longer reactivates (audit Q11)
	ActionArchiveStalePending         = "archive_stale_pending"         // system: unapproved captures past their TTL

	// Modules and doors
	ActionModuleCommission    = "module.commission"
	ActionModuleUpdateDetails = "module.update_details"
	ActionModuleRevoke        = "module.revoke"
	ActionModuleReplace       = "module.replace" // hardware swap: names both modules
	ActionDoorRegister        = "door.register"
	ActionDoorRetire          = "door.retire"

	// Door access
	ActionDoorGrantGranted     = "door_grant.granted"
	ActionDoorGrantRevoked     = "door_grant.revoked"
	ActionDoorGrantScheduleSet = "door_grant.schedule_set"

	// Roles
	ActionRoleCreate         = "role.create"
	ActionRoleUpdate         = "role.update"
	ActionRoleDelete         = "role.delete" // older entries only: roles are archived now
	ActionRoleArchive        = "role.archive"
	ActionRoleRestore        = "role.restore"
	ActionRolePermissionsSet = "role.permissions_set"

	// Console accounts
	ActionAdminUserCreated        = "admin_user.created"
	ActionAdminUserRoleAssigned   = "admin_user.role_assigned"
	ActionAdminUserEnabled        = "admin_user.enabled"  // older entries only: accounts are archived now
	ActionAdminUserDisabled       = "admin_user.disabled" // older entries only
	ActionAdminUserArchived       = "admin_user.archived"
	ActionAdminUserRestored       = "admin_user.restored"
	ActionAdminUserExpirySet      = "admin_user.expiry_set"
	ActionAdminUserPasswordChange = "admin_user.password_change"
	ActionAdminUserPasswordReset  = "admin_user.password_reset" // by another admin, or the host CLI
	ActionAdminUserLogout         = "admin_user.logout"
	ActionAdminUserLogin          = "admin_user.login"
	ActionAdminUserLoginFailed    = "admin_user.login_failed" // includes lockouts

	// Requests
	ActionRequestForbidden = "request.forbidden" // a change the route guard refused

	// System
	ActionSystemStart    = "system.start"    // with the configuration it started with
	ActionSettingsUpdate = "settings.update" // a console setting, with old and new values
)

// AuditActions returns every action the services can record.
func AuditActions() []string {
	return []string{
		ActionCredentialCreate,
		ActionCredentialPolicyUpdate, ActionCredentialDisable,
		ActionCredentialEnable, ActionCredentialArchive, ActionCredentialCapture,
		ActionCredentialExpire, ActionCredentialState, ActionCredentialReactivate, ActionCredentialRestore, ActionCredentialActivate,
		ActionCredentialSponsorEnroll, ActionCredentialSponsorReactivate, ActionArchiveStalePending,
		ActionModuleCommission, ActionModuleUpdateDetails, ActionModuleRevoke, ActionModuleReplace,
		ActionDoorRegister, ActionDoorRetire,
		ActionDoorGrantGranted, ActionDoorGrantRevoked, ActionDoorGrantScheduleSet,
		ActionRoleCreate, ActionRoleUpdate, ActionRoleDelete, ActionRoleArchive, ActionRoleRestore, ActionRolePermissionsSet,
		ActionAdminUserCreated, ActionAdminUserRoleAssigned, ActionAdminUserEnabled,
		ActionAdminUserDisabled, ActionAdminUserArchived, ActionAdminUserRestored, ActionAdminUserExpirySet,
		ActionAdminUserPasswordChange, ActionAdminUserPasswordReset, ActionAdminUserLogout,
		ActionAdminUserLogin, ActionAdminUserLoginFailed,
		ActionRequestForbidden, ActionSystemStart, ActionSettingsUpdate, ActionLogArchive, ActionLogRestore,
	}
}
