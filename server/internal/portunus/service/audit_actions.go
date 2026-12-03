package service

// Audit actions: the action column of audit_log. Every audit entry the
// services write names one of these constants; TestAuditActions_AreTheOnlyActions
// holds the code to that, and AuditActions lists them all for the audit log
// viewer, which must have readable text for each.
const (
	// Members
	ActionMemberCreate            = "member.create"
	ActionMemberCredentialAttach  = "member.credential_attach"
	ActionMemberApprove           = "member.approve"
	ActionMemberPolicyUpdate      = "member.policy_update"
	ActionMemberLabel             = "member.label"
	ActionMemberDisable           = "member.disable"
	ActionMemberEnable            = "member.enable"
	ActionMemberArchive           = "member.archive"
	ActionMemberCapture           = "member.capture"            // a PEU captured a new card
	ActionMemberExpire            = "member.expire"             // system: hard deadline or inactivity
	ActionMemberState             = "member.state"              // a lifecycle state change with no action of its own
	ActionMemberReactivate        = "member.reactivate"         // an inactive member back, by an account
	ActionMemberRestore           = "member.restore"            // an archived member back, by an account
	ActionMemberActivate          = "member.activate"           // a pending member made active by an account
	ActionMemberSponsorEnroll     = "member.sponsor_enroll"     // a member enrolled a new card at a PEU
	ActionMemberSponsorReactivate = "member.sponsor_reactivate" // a member brought back an inactive one at a PEU
	ActionArchiveStalePending     = "archive_stale_pending"     // system: unapproved captures past their TTL

	// Modules and doors
	ActionModuleCommission    = "module.commission"
	ActionModuleUpdateDetails = "module.update_details"
	ActionModuleRevoke        = "module.revoke"
	ActionModuleReplace       = "module.replace" // hardware swap: names both modules
	ActionDoorRegister        = "door.register"
	ActionDoorRetire          = "door.retire"

	// Door access
	ActionDoorAuthGranted = "door_auth.granted"
	ActionDoorAuthRevoked = "door_auth.revoked"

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
	ActionAdminUserEnabled        = "admin_user.enabled"
	ActionAdminUserDisabled       = "admin_user.disabled"
	ActionAdminUserExpirySet      = "admin_user.expiry_set"
	ActionAdminUserMemberLinked   = "admin_user.member_linked"
	ActionAdminUserPasswordChange = "admin_user.password_change"
	ActionAdminUserPasswordReset  = "admin_user.password_reset" // by another admin, or the host CLI
	ActionAdminUserLogout         = "admin_user.logout"
)

// AuditActions returns every action the services can record.
func AuditActions() []string {
	return []string{
		ActionMemberCreate, ActionMemberCredentialAttach, ActionMemberApprove,
		ActionMemberPolicyUpdate, ActionMemberLabel, ActionMemberDisable,
		ActionMemberEnable, ActionMemberArchive, ActionMemberCapture,
		ActionMemberExpire, ActionMemberState, ActionMemberReactivate, ActionMemberRestore, ActionMemberActivate,
		ActionMemberSponsorEnroll, ActionMemberSponsorReactivate, ActionArchiveStalePending,
		ActionModuleCommission, ActionModuleUpdateDetails, ActionModuleRevoke, ActionModuleReplace,
		ActionDoorRegister, ActionDoorRetire,
		ActionDoorAuthGranted, ActionDoorAuthRevoked,
		ActionRoleCreate, ActionRoleUpdate, ActionRoleDelete, ActionRoleArchive, ActionRoleRestore, ActionRolePermissionsSet,
		ActionAdminUserCreated, ActionAdminUserRoleAssigned, ActionAdminUserEnabled,
		ActionAdminUserDisabled, ActionAdminUserExpirySet, ActionAdminUserMemberLinked,
		ActionAdminUserPasswordChange, ActionAdminUserPasswordReset, ActionAdminUserLogout,
	}
}
