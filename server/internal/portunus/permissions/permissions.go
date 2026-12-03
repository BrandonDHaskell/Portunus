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
	AdminUserDisable = "admin_user.disable"

	// Role management
	RoleList             = "role.list"
	RoleCreate           = "role.create"
	RoleEdit             = "role.edit"
	RoleArchive          = "role.archive" // archive and restore; roles are never deleted
	RoleAssignPermission = "role.assign_permissions"

	// Member access management
	MemberEnroll  = "member.enroll"
	MemberList    = "member.list"
	MemberView    = "member.view"
	MemberEdit    = "member.edit"
	MemberDisable = "member.disable"
	MemberArchive = "member.archive"
	// MemberReactivate brings an inactive member back to
	// pending_permission_assignment with its doors; after a hard expiry it
	// also sets a new expiry.
	MemberReactivate = "member.reactivate"
	// MemberRestore brings an archived member back with the doors its last
	// archiving revoked.
	MemberRestore = "member.restore"
	// MemberActivate makes a pending_permission_assignment member that holds
	// a door active without waiting for its first scan, so it can sponsor.
	MemberActivate = "member.activate"

	// Door authorization management
	// _held: actor may only grant/revoke modules their linked member currently holds.
	// _any:  unscoped; seeded to the admin role.
	DoorAuthGrantHeld  = "door_auth.grant_held"
	DoorAuthGrantAny   = "door_auth.grant_any"
	DoorAuthRevokeHeld = "door_auth.revoke_held"
	DoorAuthRevokeAny  = "door_auth.revoke_any"
	DoorAuthList       = "door_auth.list"

	// Audit log
	AuditLogList = "audit_log.list"

	// Access log: door decisions, which record where people went. Seeded for
	// admin and operator only (migration 0032).
	AccessLogList = "access_log.list"
)

// All returns every defined permission. Used to seed the admin role and to
// render the permission-assignment checkbox grid in the UI.
func All() []string {
	return []string{
		ModuleList, ModuleGet, ModuleRegister, ModuleRevoke, ModuleEdit,
		DoorList, DoorRegister, DoorRetire,
		AdminUserCreate, AdminUserList, AdminUserEdit, AdminUserDisable,
		RoleList, RoleCreate, RoleEdit, RoleArchive, RoleAssignPermission,
		MemberEnroll, MemberList, MemberView, MemberEdit, MemberDisable, MemberArchive,
		MemberReactivate, MemberRestore, MemberActivate,
		DoorAuthGrantHeld, DoorAuthGrantAny, DoorAuthRevokeHeld, DoorAuthRevokeAny, DoorAuthList,
		AuditLogList, AccessLogList,
	}
}
