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

	// Verify the role exists and may be assigned.
	if role, err := s.roles.GetRole(ctx, roleID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("role %q not found", roleID)
		}
		return nil, fmt.Errorf("create user: verify role: %w", err)
	} else if role.Archived() {
		return nil, fmt.Errorf("role %q: %w", roleID, store.ErrRoleArchived)
	}
	rolePerms, err := s.roles.GetRolePermissions(ctx, roleID)
	if err != nil {
		return nil, fmt.Errorf("create user: load role permissions: %w", err)
	}
	for _, p := range rolePerms {
		if _, ok := callerPerms[p]; !ok {
			s.recordAudit(ctx, callerUUID, ActionAdminUserCreated, "", "failure", username+":"+roleID)
			return nil, ErrPermissionSubsetViolation
		}
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return nil, fmt.Errorf("create user: hash password: %w", err)
	}

	uuid, err := generateUUID()
	if err != nil {
		return nil, fmt.Errorf("create user: generate uuid: %w", err)
	}

	if err := s.users.CreateAdminUser(ctx, uuid, username, string(hash), roleID); err != nil {
		return nil, err
	}

	s.recordAudit(ctx, callerUUID, ActionAdminUserCreated, uuid, "success", username+":"+roleID)
	return &AdminUserInfo{
		UUID:         uuid,
		Username:     username,
		RoleID:       roleID,
		MustChangePW: true,
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
	}, nil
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
// sessions end. An account cannot archive itself, and the last active admin
// cannot be archived (checked inside the write). Restore brings it back.
func (s *AdminUserService) Archive(ctx context.Context, uuid, callerUUID string, callerPerms map[string]struct{}) error {
	err := s.archive(ctx, uuid, callerUUID, callerPerms)
	s.auditArchive(ctx, ActionAdminUserArchived, uuid, callerUUID, err)
	return err
}

func (s *AdminUserService) archive(ctx context.Context, uuid, callerUUID string, callerPerms map[string]struct{}) error {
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
}

// Restore brings an archived console account back.
func (s *AdminUserService) Restore(ctx context.Context, uuid, callerUUID string, callerPerms map[string]struct{}) error {
	err := func() error {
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
	}()
	s.auditArchive(ctx, ActionAdminUserRestored, uuid, callerUUID, err)
	return err
}

// auditArchive records an archive or restore, refused or not, with why.
func (s *AdminUserService) auditArchive(ctx context.Context, action, uuid, callerUUID string, err error) {
	if err == nil {
		s.recordAudit(ctx, callerUUID, action, uuid, "success", "")
		return
	}
	reason := "error"
	for _, r := range []struct {
		err  error
		code string
	}{
		{ErrCannotSelfArchive, "self"}, {ErrLastAdmin, "last_admin"},
		{ErrAdminUserNotFound, "not_found"}, {ErrAdminUserAlreadyArchived, "already_archived"},
		{ErrAdminUserNotArchived, "not_archived"}, {ErrPermissionSubsetViolation, "outranks_caller"},
	} {
		if errors.Is(err, r.err) {
			reason = r.code
			break
		}
	}
	s.recordAudit(ctx, callerUUID, action, uuid, "failure", auditDetails(map[string]any{"reason": reason}))
}

// AssignRole assigns a role to an admin user.
// callerPerms is the resolved permission set of the caller; the target role's
// permissions must be a subset of callerPerms (F-7: no privilege escalation).
func (s *AdminUserService) AssignRole(ctx context.Context, callerUUID string, callerPerms map[string]struct{}, uuid, roleID string) error {
	roleID = strings.TrimSpace(roleID)
	if roleID == "" {
		return fmt.Errorf("role_id is required")
	}
	if role, err := s.roles.GetRole(ctx, roleID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("role %q not found", roleID)
		}
		return fmt.Errorf("assign role: verify role: %w", err)
	} else if role.Archived() {
		return fmt.Errorf("role %q: %w", roleID, store.ErrRoleArchived)
	}

	// Enforce that the caller can only assign roles whose permission set is a
	// subset of their own — prevents privilege escalation via role assignment.
	targetPerms, err := s.roles.GetRolePermissions(ctx, roleID)
	if err != nil {
		return fmt.Errorf("assign role: load target permissions: %w", err)
	}
	for _, p := range targetPerms {
		if _, ok := callerPerms[p]; !ok {
			return ErrPermissionSubsetViolation
		}
	}

	target, err := s.loadTargetWithinCaller(ctx, uuid, callerPerms)
	if err != nil {
		return fmt.Errorf("assign role: %w", err)
	}
	if roleID != adminRoleID {
		if target.RoleID == adminRoleID {
			n, err := s.users.CountEnabledAdminsWithRole(ctx, adminRoleID)
			if err != nil {
				return fmt.Errorf("assign role: count admins: %w", err)
			}
			if n <= 1 {
				return ErrLastAdmin
			}
		}
	}

	if err := s.users.SetAdminUserRole(ctx, uuid, roleID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrAdminUserNotFound
		}
		return fmt.Errorf("assign role: %w", err)
	}
	s.recordAudit(ctx, callerUUID, ActionAdminUserRoleAssigned, uuid, "success", roleID)
	return nil
}

// SetExpiry sets or clears the account expiry for an admin user.
// Setting any expiry on the last qualifying admin (enabled + not expired) fails
// with ErrLastAdmin.
func (s *AdminUserService) SetExpiry(ctx context.Context, callerUUID string, callerPerms map[string]struct{}, uuid string, expiresAt *time.Time) error {
	target, err := s.loadTargetWithinCaller(ctx, uuid, callerPerms)
	if err != nil {
		return fmt.Errorf("set expiry: %w", err)
	}
	if expiresAt != nil {
		if target.RoleID == adminRoleID {
			n, err := s.users.CountEnabledAdminsWithRole(ctx, adminRoleID)
			if err != nil {
				return fmt.Errorf("set expiry: count admins: %w", err)
			}
			if n <= 1 {
				return ErrLastAdmin
			}
		}
	}
	if err := s.users.SetAdminUserExpiry(ctx, uuid, expiresAt); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrAdminUserNotFound
		}
		return fmt.Errorf("set expiry: %w", err)
	}
	details := "cleared"
	if expiresAt != nil {
		details = expiresAt.Format(time.RFC3339)
	}
	s.recordAudit(ctx, callerUUID, ActionAdminUserExpirySet, uuid, "success", details)
	return nil
}

// loadTargetWithinCaller loads the target account and refuses it when its
// current role holds a permission the caller lacks. F-7 already stops a caller
// granting a role above their own; this stops them demoting, disabling or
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

func (s *AdminUserService) recordAudit(ctx context.Context, actorUUID, action, resourceID, result, details string) {
	writeAudit(ctx, s.auditStore, store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: "admin_user",
		ResourceID:   resourceID,
		Result:       result,
		Details:      details,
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
