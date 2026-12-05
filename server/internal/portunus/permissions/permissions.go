// Package permissions defines the canonical set of permission constants for
// Portunus. These strings are stored in role_permissions and checked at
// request time. New permissions must be added here — they cannot be invented
// at runtime.
package permissions

const (
	// Module management
	ModuleList     = "module.list"
	ModuleGet      = "module.get"
	ModuleRegister = "module.register"
	ModuleRevoke   = "module.revoke"
	ModuleEdit     = "module.edit"

	// Door management
	DoorList     = "door.list"
	DoorRegister = "door.register"
	DoorRetire   = "door.retire"

	// Admin user management
	AdminUserCreate  = "admin_user.create"
	AdminUserList    = "admin_user.list"
	AdminUserEdit    = "admin_user.edit"
	AdminUserArchive = "admin_user.archive" // archive and restore; replaced admin_user.disable (migration 0005)
	// AdminUserResetPassword gives another account a temporary password.
	// Seeded for admin only (migration 0006).
	AdminUserResetPassword = "admin_user.reset_password" //nolint:gosec // G101: a permission name, not a secret

	// Role management
	RoleList             = "role.list"
	RoleCreate           = "role.create"
	RoleEdit             = "role.edit"
	RoleArchive          = "role.archive" // archive and restore; roles are never deleted
	RoleAssignPermission = "role.assign_permissions"

	// Credential access management
	CredentialEnroll  = "credential.enroll"  //nolint:gosec // G101: a permission name, not a secret
	CredentialList    = "credential.list"    //nolint:gosec // G101: a permission name, not a secret
	CredentialView    = "credential.view"    //nolint:gosec // G101: a permission name, not a secret
	CredentialEdit    = "credential.edit"    //nolint:gosec // G101: a permission name, not a secret
	CredentialArchive = "credential.archive" //nolint:gosec // G101: a permission name, not a secret
	// CredentialReactivate brings an inactive credential back to
	// pending_permission_assignment with its doors; after a hard expiry it
	// also sets a new expiry.
	CredentialReactivate = "credential.reactivate" //nolint:gosec // G101: a permission name, not a secret
	// CredentialRestore brings an archived credential back with the doors its last
	// archiving revoked.
	CredentialRestore = "credential.restore" //nolint:gosec // G101: a permission name, not a secret
	// CredentialActivate makes a pending_permission_assignment credential that holds
	// a door active without waiting for its first scan, so it can sponsor.
	CredentialActivate = "credential.activate" //nolint:gosec // G101: a permission name, not a secret

	// Door authorization management. Accounts hold no credentials, so a
	// grant is never scoped to doors the account itself can open.
	DoorGrantGrant  = "door_grant.grant"
	DoorGrantRevoke = "door_grant.revoke"
	DoorGrantList   = "door_grant.list"

	// Audit log
	AuditLogList = "audit_log.list"

	// Access log: door decisions, which record where people went. Seeded for
	// admin and operator only (migration 0032).
	AccessLogList = "access_log.list"

	// Console settings (migration 0008): viewing for admin and operator,
	// changing for admin only.
	SettingsView = "settings.view"
	SettingsEdit = "settings.edit"
)

// All returns every defined permission. Used to seed the admin role and to
// render the permission-assignment checkbox grid in the UI.
func All() []string {
	return []string{
		ModuleList, ModuleGet, ModuleRegister, ModuleRevoke, ModuleEdit,
		DoorList, DoorRegister, DoorRetire,
		AdminUserCreate, AdminUserList, AdminUserEdit, AdminUserArchive, AdminUserResetPassword,
		RoleList, RoleCreate, RoleEdit, RoleArchive, RoleAssignPermission,
		CredentialEnroll, CredentialList, CredentialView, CredentialEdit, CredentialArchive,
		CredentialReactivate, CredentialRestore, CredentialActivate,
		DoorGrantGrant, DoorGrantRevoke, DoorGrantList,
		AuditLogList, AccessLogList,
		SettingsView, SettingsEdit,
	}
}

var known = func() map[string]struct{} {
	m := make(map[string]struct{}, len(All()))
	for _, p := range All() {
		m[p] = struct{}{}
	}
	return m
}()

// Known reports whether p is a permission this build defines. A retired
// permission (credential.disable, for one) stays in role_permissions as a
// record, since nothing is deleted, but grants nothing.
func Known(p string) bool {
	_, ok := known[p]
	return ok
}
