package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

var (
	ErrAdminUserNotFound         = errors.New("admin user not found")
	ErrCannotSelfArchive         = errors.New("cannot archive your own account")
	ErrLastAdmin                 = errors.New("at least one active admin account must keep the admin role")
	ErrAdminUserAlreadyArchived  = errors.New("the account is already archived")
	ErrAdminUserNotArchived      = errors.New("the account is not archived")
	ErrPermissionSubsetViolation = errors.New("cannot grant a permission you do not hold")
	// ErrTargetOutranksCaller wraps ErrPermissionSubsetViolation: the target
	// account's role holds a permission the caller lacks.
	ErrTargetOutranksCaller = fmt.Errorf("%w: target account holds permissions you do not", ErrPermissionSubsetViolation)
)

// AdminUserInfo is the view type for admin user management pages.
type AdminUserInfo struct {
	UUID         string
	Username     string
	RoleID       string
	Archived     bool
	IsExpired    bool
	MustChangePW bool
	ExpiresAt    string // RFC3339; empty = no expiry
	CreatedAt    string
	LastLoginAt  string
}

// AdminUserService manages server operator accounts (create, list, edit,
// disable, assign role).  Auth operations (login/session) stay in AuthService.
type AdminUserService struct {
	users      store.AdminUserStore
	roles      store.RoleStore
	sessions   SessionRevoker
	auditStore store.AuditStore // may be nil; writes are best-effort
}

// SessionRevoker ends every session of one console account.
type SessionRevoker interface {
	DeleteSessionsForAdmin(ctx context.Context, adminUUID string) error
}

// NewAdminUserService wires the console account service. sessions is
// required: a password reset must end the account's sessions.
func NewAdminUserService(users store.AdminUserStore, roles store.RoleStore, sessions SessionRevoker, audit store.AuditStore) *AdminUserService {
	return &AdminUserService{users: users, roles: roles, sessions: sessions, auditStore: audit}
}

// CreateUser creates a new admin user with the given role.
// The new account starts with must_change_pw = 1 so the operator must set a
// personal password on first login.
// The role's permissions must be a subset of callerPerms (F-7): a caller may
// not mint an account more privileged than themselves.
func (s *AdminUserService) CreateUser(ctx context.Context, callerUUID string, callerPerms map[string]struct{}, username, password, roleID string) (*AdminUserInfo, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, fmt.Errorf("username is required")
	}
	if len(password) < 12 {
		return nil, fmt.Errorf("%w: password must be at least 12 characters", ErrPasswordChangeFailed)
	}
	if len(password) > bcryptMaxLen {
		return nil, fmt.Errorf("%w: password must not exceed %d characters", ErrPasswordChangeFailed, bcryptMaxLen)
	}
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return nil, fmt.Errorf("role_id is required")
	}

	// Hash before the write: bcrypt is slow, and the write holds the only
	// writer.
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("create user: hash password: %w", err)
	}
	uuid, err := generateUUID()
	if err != nil {
		return nil, fmt.Errorf("create user: generate uuid: %w", err)
	}

	err = audited(ctx, s.auditStore, func(ctx context.Context) error {
		if err := s.assignableRole(ctx, roleID, callerPerms); err != nil {
			return err
		}
		return s.users.CreateAdminUser(ctx, uuid, username, string(hash), roleID)
	}, func(err error) []store.AuditEntry {
		id := uuid
		if err != nil {
			id = "" // no account was created
		}
		return []store.AuditEntry{accountEntry(callerUUID, ActionAdminUserCreated, id, err,
			map[string]any{"username": username, "role_id": roleID})}
	})
	if err != nil {
		return nil, err
	}
	return &AdminUserInfo{
		UUID:         uuid,
		Username:     username,
		RoleID:       roleID,
		MustChangePW: true,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// assignableRole refuses a role that does not exist, is archived, or holds a
// permission the caller lacks (F-7: no account more privileged than its
// maker).
func (s *AdminUserService) assignableRole(ctx context.Context, roleID string, callerPerms map[string]struct{}) error {
	role, err := s.roles.GetRole(ctx, roleID)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("role %q: %w", roleID, ErrRoleNotFound)
	}
	if err != nil {
		return fmt.Errorf("verify role: %w", err)
	}
	if role.Archived() {
		return fmt.Errorf("role %q: %w", roleID, store.ErrRoleArchived)
	}
	perms, err := s.roles.GetRolePermissions(ctx, roleID)
	if err != nil {
		return fmt.Errorf("load role permissions: %w", err)
	}
	for _, p := range perms {
		if _, ok := callerPerms[p]; !ok {
			return ErrPermissionSubsetViolation
		}
	}
	return nil
}

// ListUsers returns all admin users.
func (s *AdminUserService) ListUsers(ctx context.Context) ([]AdminUserInfo, error) {
	recs, err := s.users.ListAdminUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	infos := make([]AdminUserInfo, len(recs))
	for i, r := range recs {
		infos[i] = adminUserRecordToInfo(&r)
	}
	return infos, nil
}

// GetUser returns a single admin user by UUID.
func (s *AdminUserService) GetUser(ctx context.Context, uuid string) (*AdminUserInfo, error) {
	rec, err := s.users.GetAdminUserByUUID(ctx, uuid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrAdminUserNotFound
		}
		return nil, fmt.Errorf("get user: %w", err)
	}
	info := adminUserRecordToInfo(rec)
	return &info, nil
}

// Archive archives a console account: it can no longer sign in and its
// sessions end. An account cannot archive itself, and the last lasting admin
// cannot be archived (checked inside the write). Restore brings it back.
func (s *AdminUserService) Archive(ctx context.Context, uuid, callerUUID string, callerPerms map[string]struct{}) error {
	return s.auditedAccount(ctx, callerUUID, ActionAdminUserArchived, uuid, func(ctx context.Context) error {
		if uuid == callerUUID {
			return ErrCannotSelfArchive
		}
		if _, err := s.loadTargetWithinCaller(ctx, uuid, callerPerms); err != nil {
			return fmt.Errorf("archive account: %w", err)
		}
		if err := s.users.ArchiveAdminUser(ctx, uuid, callerUUID, adminRoleID); err != nil {
			switch {
			case errors.Is(err, store.ErrNotFound):
				return ErrAdminUserNotFound
			case errors.Is(err, store.ErrAdminUserAlreadyArchived):
				return ErrAdminUserAlreadyArchived
			case errors.Is(err, store.ErrLastActiveAdmin):
				return ErrLastAdmin
			}
			return fmt.Errorf("archive account: %w", err)
		}
		// An archived account cannot sign in; end what it already has open.
		if err := s.sessions.DeleteSessionsForAdmin(ctx, uuid); err != nil {
			return fmt.Errorf("archive account: end sessions: %w", err)
		}
		return nil
	}, nil)
}

// Restore brings an archived console account back.
func (s *AdminUserService) Restore(ctx context.Context, uuid, callerUUID string, callerPerms map[string]struct{}) error {
	return s.auditedAccount(ctx, callerUUID, ActionAdminUserRestored, uuid, func(ctx context.Context) error {
		if _, err := s.loadTargetWithinCaller(ctx, uuid, callerPerms); err != nil {
			return fmt.Errorf("restore account: %w", err)
		}
		if err := s.users.RestoreAdminUser(ctx, uuid, callerUUID); err != nil {
			switch {
			case errors.Is(err, store.ErrNotFound):
				return ErrAdminUserNotFound
			case errors.Is(err, store.ErrAdminUserNotArchived):
				return ErrAdminUserNotArchived
			}
			return fmt.Errorf("restore account: %w", err)
		}
		return nil
	}, nil)
}

// AssignRole assigns a role to an admin user. The role's permissions must be a
// subset of callerPerms (F-7: no privilege escalation), the target must not
// outrank the caller, and an admin keeps the admin role while it is the last
// lasting admin. All of it is checked inside the write, so two changes at
// once cannot both pass the last-admin rule (DB-BL-03).
func (s *AdminUserService) AssignRole(ctx context.Context, callerUUID string, callerPerms map[string]struct{}, uuid, roleID string) error {
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return fmt.Errorf("role_id is required")
	}
	var previous string
	return s.auditedAccount(ctx, callerUUID, ActionAdminUserRoleAssigned, uuid, func(ctx context.Context) error {
		if err := s.assignableRole(ctx, roleID, callerPerms); err != nil {
			return fmt.Errorf("assign role: %w", err)
		}
		target, err := s.loadTargetWithinCaller(ctx, uuid, callerPerms)
		if err != nil {
			return fmt.Errorf("assign role: %w", err)
		}
		previous = target.RoleID
		if roleID != adminRoleID && target.RoleID == adminRoleID {
			if err := s.keepsAnAdmin(ctx, uuid); err != nil {
				return err
			}
		}
		if err := s.users.SetAdminUserRole(ctx, uuid, roleID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrAdminUserNotFound
			}
			return fmt.Errorf("assign role: %w", err)
		}
		return nil
	}, func(err error) map[string]any {
		d := map[string]any{"role_id": roleID}
		if err == nil {
			d["previous_role_id"] = previous
		}
		return d
	})
}

// SetExpiry sets or clears an account's expiry. An admin can be given one
// only while another admin with no expiry remains: an admin that merely has a
// later date does not count, or two admins could date each other and both
// lapse (SRV-RBAC-01). Checked inside the write (DB-BL-03).
func (s *AdminUserService) SetExpiry(ctx context.Context, callerUUID string, callerPerms map[string]struct{}, uuid string, expiresAt *time.Time) error {
	var previous *time.Time
	return s.auditedAccount(ctx, callerUUID, ActionAdminUserExpirySet, uuid, func(ctx context.Context) error {
		target, err := s.loadTargetWithinCaller(ctx, uuid, callerPerms)
		if err != nil {
			return fmt.Errorf("set expiry: %w", err)
		}
		previous = target.ExpiresAt
		if expiresAt != nil && target.RoleID == adminRoleID {
			if err := s.keepsAnAdmin(ctx, uuid); err != nil {
				return err
			}
		}
		if err := s.users.SetAdminUserExpiry(ctx, uuid, expiresAt); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrAdminUserNotFound
			}
			return fmt.Errorf("set expiry: %w", err)
		}
		return nil
	}, func(err error) map[string]any {
		d := map[string]any{"expires_at": timeOrNil(expiresAt)}
		if err == nil {
			d["previous_expires_at"] = timeOrNil(previous)
		}
		return d
	})
}

// keepsAnAdmin refuses a change to uuid that would leave no admin account
// that is active and has no expiry. Call it inside the change's write.
func (s *AdminUserService) keepsAnAdmin(ctx context.Context, uuid string) error {
	n, err := s.users.CountLastingAdmins(ctx, adminRoleID, uuid)
	if err != nil {
		return fmt.Errorf("count admins: %w", err)
	}
	if n == 0 {
		return ErrLastAdmin
	}
	return nil
}

func timeOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

// loadTargetWithinCaller loads the target account and refuses it when its
// current role holds a permission the caller lacks. F-7 already stops a caller
// granting a role above their own; this stops them demoting, archiving or
// re-timing an account that outranks them.
func (s *AdminUserService) loadTargetWithinCaller(ctx context.Context, uuid string, callerPerms map[string]struct{}) (*store.AdminUserRecord, error) {
	target, err := s.users.GetAdminUserByUUID(ctx, uuid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrAdminUserNotFound
		}
		return nil, fmt.Errorf("load user: %w", err)
	}
	if target.RoleID == "" {
		return target, nil // no role, no permissions to outrank the caller with
	}
	targetPerms, err := s.roles.GetRolePermissions(ctx, target.RoleID)
	if err != nil {
		return nil, fmt.Errorf("load target permissions: %w", err)
	}
	for _, p := range targetPerms {
		if _, ok := callerPerms[p]; !ok {
			return nil, ErrTargetOutranksCaller
		}
	}
	return target, nil
}

// accountAuditReasons name why an account change failed, in its audit entry.
// Every refusal by these rules is recorded with its reason (SRV-ARCH-03).
var accountAuditReasons = []auditReason{
	{ErrCannotSelfArchive, "self"},
	{ErrResetOwnPassword, "own_account"},
	{ErrLastAdmin, "last_admin"},
	{ErrAdminUserNotFound, "not_found"},
	{ErrAdminUserAlreadyArchived, "already_archived"},
	{ErrAdminUserNotArchived, "not_archived"},
	{ErrTargetOutranksCaller, "outranks_caller"},
	{ErrPermissionSubsetViolation, "permission_not_held"},
	{ErrRoleNotFound, "role_not_found"},
	{store.ErrRoleArchived, "role_archived"},
	{store.ErrUsernameAlreadyExists, "username_taken"},
}

// accountEntry is the audit entry for an account change and its outcome.
func accountEntry(actorUUID, action, uuid string, err error, details map[string]any) store.AuditEntry {
	result, reason := resultOf(err, accountAuditReasons...)
	if reason != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["reason"] = reason
	}
	return store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: "admin_user",
		ResourceID:   uuid,
		Result:       result,
		Details:      auditDetails(details),
	}
}

// auditedAccount runs an account change and records action with it (see the
// package func audited). details builds the entry's details for the outcome.
func (s *AdminUserService) auditedAccount(ctx context.Context, actorUUID, action, uuid string,
	change func(ctx context.Context) error, details func(err error) map[string]any,
) error {
	return audited(ctx, s.auditStore, change, func(err error) []store.AuditEntry {
		var d map[string]any
		if details != nil {
			d = details(err)
		}
		return []store.AuditEntry{accountEntry(actorUUID, action, uuid, err, d)}
	})
}

func adminUserRecordToInfo(r *store.AdminUserRecord) AdminUserInfo {
	now := time.Now().UTC()
	info := AdminUserInfo{
		UUID:         r.UUID,
		Username:     r.Username,
		RoleID:       r.RoleID,
		Archived:     r.Archived,
		MustChangePW: r.MustChangePW,
		CreatedAt:    r.CreatedAt.Format(time.RFC3339),
	}
	if r.ExpiresAt != nil {
		info.ExpiresAt = r.ExpiresAt.Format(time.RFC3339)
		info.IsExpired = now.After(*r.ExpiresAt)
	}
	if r.LastLoginAt != nil {
		info.LastLoginAt = r.LastLoginAt.Format(time.RFC3339)
	}
	return info
}
