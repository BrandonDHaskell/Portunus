package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// adminRoleID is the built-in superuser role. Its permission set is immutable
// so an administrator can never be locked out of the system.
const adminRoleID = "admin"

var (
	ErrRoleNotFound       = errors.New("role not found")
	ErrAdminRoleImmutable = errors.New("the admin role's permissions cannot be modified")
)

// RoleInfo is the view type for role management pages.
type RoleInfo struct {
	RoleID      string
	Name        string
	Description string
	IsSystem    bool
	CreatedAt   string
	Permissions []string
}

// RoleService manages roles and their permission sets.
// RoleService manages roles and their permissions. Every change is written
// to the audit log with the acting admin.
type RoleService struct {
	roles store.RoleStore
	audit store.AuditStore // nil disables auditing (tests only)
}

// roleAuditReasons maps role errors to the reason recorded on a failed
// audit entry.
var roleAuditReasons = []auditReason{
	{ErrRoleNotFound, "role_not_found"},
	{store.ErrRoleIsSystem, "system_role"},
	{ErrAdminRoleImmutable, "admin_role_immutable"},
	{ErrPermissionSubsetViolation, "permission_not_held"},
}

// recordAudit records a role action and its outcome.
func (s *RoleService) recordAudit(ctx context.Context, actorUUID, action, roleID string, err error, details map[string]any) {
	result, reason := resultOf(err, roleAuditReasons...)
	if reason != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["reason"] = reason
	}
	writeAudit(ctx, s.audit, store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: "role",
		ResourceID:   roleID,
		Details:      auditDetails(details),
		Result:       result,
	})
}

func NewRoleService(roles store.RoleStore, audit store.AuditStore) *RoleService {
	return &RoleService{roles: roles, audit: audit}
}

// CreateRole creates a new non-system role.  The role_id is derived from the
// name (lowercase, spaces → underscores, non-alnum stripped).
func (s *RoleService) CreateRole(ctx context.Context, actorUUID, name, description string) (*RoleInfo, error) {
	info, err := s.createRole(ctx, name, description)
	roleID := nameToRoleID(strings.TrimSpace(name))
	s.recordAudit(ctx, actorUUID, ActionRoleCreate, roleID, err,
		map[string]any{"name": strings.TrimSpace(name), "description": strings.TrimSpace(description)})
	return info, err
}

func (s *RoleService) createRole(ctx context.Context, name, description string) (*RoleInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	roleID := nameToRoleID(name)
	if roleID == "" {
		return nil, fmt.Errorf("name produces an empty role_id; use alphanumeric characters")
	}

	if err := s.roles.CreateRole(ctx, roleID, name, strings.TrimSpace(description)); err != nil {
		return nil, fmt.Errorf("create role: %w", err)
	}

	return &RoleInfo{
		RoleID:      roleID,
		Name:        name,
		Description: strings.TrimSpace(description),
		IsSystem:    false,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// ListRoles returns all roles.
func (s *RoleService) ListRoles(ctx context.Context) ([]RoleInfo, error) {
	recs, err := s.roles.ListRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	infos := make([]RoleInfo, len(recs))
	for i := range recs {
		infos[i] = roleRecordToInfo(&recs[i])
	}
	return infos, nil
}

// GetRole returns a role with its current permissions.
func (s *RoleService) GetRole(ctx context.Context, roleID string) (*RoleInfo, error) {
	rec, err := s.roles.GetRole(ctx, roleID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrRoleNotFound
		}
		return nil, fmt.Errorf("get role: %w", err)
	}
	info := roleRecordToInfo(rec)

	perms, err := s.roles.GetRolePermissions(ctx, roleID)
	if err != nil {
		return nil, fmt.Errorf("get role permissions: %w", err)
	}
	info.Permissions = perms
	return &info, nil
}

// UpdateRole changes the mutable metadata of a non-system role.
// UpdateRole renames a role or changes its description. The audit entry
// records the previous values alongside the new ones.
func (s *RoleService) UpdateRole(ctx context.Context, actorUUID, roleID, name, description string) error {
	details := map[string]any{"name": strings.TrimSpace(name), "description": strings.TrimSpace(description)}
	if prev, err := s.roles.GetRole(ctx, roleID); err == nil {
		details["previous_name"], details["previous_description"] = prev.Name, prev.Description
	}
	err := s.updateRole(ctx, roleID, name, description)
	s.recordAudit(ctx, actorUUID, ActionRoleUpdate, roleID, err, details)
	return err
}

func (s *RoleService) updateRole(ctx context.Context, roleID, name, description string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if err := s.roles.UpdateRole(ctx, roleID, name, strings.TrimSpace(description)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrRoleNotFound
		}
		if errors.Is(err, store.ErrRoleIsSystem) {
			return err
		}
		return fmt.Errorf("update role: %w", err)
	}
	return nil
}

// DeleteRole removes a non-system role.
// DeleteRole deletes a role no account holds. The audit entry keeps the
// role's name, since the role itself is gone afterwards.
func (s *RoleService) DeleteRole(ctx context.Context, actorUUID, roleID string) error {
	var details map[string]any
	if prev, err := s.roles.GetRole(ctx, roleID); err == nil {
		details = map[string]any{"name": prev.Name}
	}
	err := s.deleteRole(ctx, roleID)
	s.recordAudit(ctx, actorUUID, ActionRoleDelete, roleID, err, details)
	return err
}

func (s *RoleService) deleteRole(ctx context.Context, roleID string) error {
	if err := s.roles.DeleteRole(ctx, roleID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrRoleNotFound
		}
		return err
	}
	return nil
}

// SetPermissions replaces the full permission set for a role.
// callerPerms is the resolved permission set of the caller; every permission
// being written must be present in callerPerms (F-7: no privilege escalation).
// SetPermissions replaces a role's permissions. The audit entry records
// which were added and which removed.
func (s *RoleService) SetPermissions(ctx context.Context, actorUUID string, callerPerms map[string]struct{}, roleID string, permissions []string) error {
	prev, prevErr := s.roles.GetRolePermissions(ctx, roleID)
	err := s.setPermissions(ctx, callerPerms, roleID, permissions)
	var details map[string]any
	if err == nil && prevErr == nil {
		added, removed := permissionDiff(prev, permissions)
		details = map[string]any{"added": added, "removed": removed}
	}
	s.recordAudit(ctx, actorUUID, ActionRolePermissionsSet, roleID, err, details)
	return err
}

// permissionDiff returns the permissions in next but not prev, and in prev
// but not next, each sorted and without duplicates.
func permissionDiff(prev, next []string) (added, removed []string) {
	in := func(list []string, p string) bool { return slices.Contains(list, p) }
	for _, p := range next {
		if !in(prev, p) && !in(added, p) {
			added = append(added, p)
		}
	}
	for _, p := range prev {
		if !in(next, p) && !in(removed, p) {
			removed = append(removed, p)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	if added == nil {
		added = []string{}
	}
	if removed == nil {
		removed = []string{}
	}
	return added, removed
}

func (s *RoleService) setPermissions(ctx context.Context, callerPerms map[string]struct{}, roleID string, permissions []string) error {
	if roleID == adminRoleID {
		return ErrAdminRoleImmutable
	}
	seen := make(map[string]struct{}, len(permissions))
	unique := make([]string, 0, len(permissions))
	for _, p := range permissions {
		if _, ok := callerPerms[p]; !ok {
			return ErrPermissionSubsetViolation
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			unique = append(unique, p)
		}
	}
	if err := s.roles.SetRolePermissions(ctx, roleID, unique); err != nil {
		return fmt.Errorf("set permissions: %w", err)
	}
	return nil
}

// GetPermissions returns the permissions for a role.
func (s *RoleService) GetPermissions(ctx context.Context, roleID string) ([]string, error) {
	return s.roles.GetRolePermissions(ctx, roleID)
}

func roleRecordToInfo(r *store.RoleRecord) RoleInfo {
	return RoleInfo{
		RoleID:      r.RoleID,
		Name:        r.Name,
		Description: r.Description,
		IsSystem:    r.IsSystem,
		CreatedAt:   r.CreatedAt.Format(time.RFC3339),
	}
}

// nameToRoleID converts a human-readable role name to a snake_case identifier.
func nameToRoleID(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	prevWasUnderscore := false
	for _, r := range name {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			prevWasUnderscore = false
		case unicode.IsSpace(r) || r == '-' || r == '_':
			if !prevWasUnderscore && b.Len() > 0 {
				b.WriteByte('_')
				prevWasUnderscore = true
			}
		}
	}
	id := strings.TrimRight(b.String(), "_")
	return id
}
