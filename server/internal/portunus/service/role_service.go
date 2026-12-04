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
	ErrRoleNameRequired   = errors.New("name is required")
	ErrRoleNameInvalid    = errors.New("the name needs at least one letter or digit")
)

// RoleInfo is the view type for role management pages.
type RoleInfo struct {
	RoleID      string
	Name        string
	Description string
	IsSystem    bool
	CreatedAt   string
	Permissions []string

	// Archived is true while the role is archived. The archive and restore
	// fields describe the most recent of each, whether or not it is archived
	// now; times are RFC 3339 and empty when it never happened.
	Archived       bool
	ArchivedAt     string
	ArchivedByUUID string
	RestoredAt     string
	RestoredByUUID string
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
	{store.ErrRoleExists, "role_exists"},
	{store.ErrRoleInUse, "role_in_use"},
	{store.ErrRoleArchived, "role_archived"},
	{store.ErrRoleNotArchived, "role_not_archived"},
	{ErrRoleNameRequired, "name_required"},
	{ErrRoleNameInvalid, "invalid_name"},
}

// audited runs a role change and records action with it (see the package
// func audited). details builds the entry's details for the outcome.
func (s *RoleService) audited(ctx context.Context, actorUUID, action, roleID string,
	change func(ctx context.Context) error, details func(err error) map[string]any,
) error {
	return audited(ctx, s.audit, change, func(err error) []store.AuditEntry {
		var d map[string]any
		if details != nil {
			d = details(err)
		}
		result, reason := resultOf(err, roleAuditReasons...)
		if reason != "" {
			if d == nil {
				d = map[string]any{}
			}
			d["reason"] = reason
		}
		return []store.AuditEntry{{
			ActorUUID:    actorUUID,
			Action:       action,
			ResourceType: "role",
			ResourceID:   roleID,
			Details:      auditDetails(d),
			Result:       result,
		}}
	})
}

func NewRoleService(roles store.RoleStore, audit store.AuditStore) *RoleService {
	return &RoleService{roles: roles, audit: audit}
}

// CreateRole creates a new non-system role.  The role_id is derived from the
// name (lowercase, spaces → underscores, non-alnum stripped).
func (s *RoleService) CreateRole(ctx context.Context, actorUUID, name, description string) (*RoleInfo, error) {
	var info *RoleInfo
	err := s.audited(ctx, actorUUID, ActionRoleCreate, nameToRoleID(strings.TrimSpace(name)), func(ctx context.Context) error {
		var err error
		info, err = s.createRole(ctx, name, description)
		return err
	}, func(error) map[string]any {
		return map[string]any{"name": strings.TrimSpace(name), "description": strings.TrimSpace(description)}
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

func (s *RoleService) createRole(ctx context.Context, name, description string) (*RoleInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, ErrRoleNameRequired
	}
	roleID := nameToRoleID(name)
	if roleID == "" {
		return nil, ErrRoleNameInvalid
	}

	if err := s.roles.CreateRole(ctx, roleID, name, strings.TrimSpace(description)); err != nil {
		if errors.Is(err, store.ErrRoleExists) {
			return nil, store.ErrRoleExists
		}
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

// AssignableRoles returns the roles an account may be given: every role
// that is not archived.
func (s *RoleService) AssignableRoles(ctx context.Context) ([]RoleInfo, error) {
	all, err := s.ListRoles(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, r := range all {
		if !r.Archived {
			out = append(out, r)
		}
	}
	return out, nil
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
	var prev *store.RoleRecord
	return s.audited(ctx, actorUUID, ActionRoleUpdate, roleID, func(ctx context.Context) error {
		prev, _ = s.roles.GetRole(ctx, roleID)
		return s.updateRole(ctx, roleID, name, description)
	}, func(error) map[string]any {
		d := map[string]any{"name": strings.TrimSpace(name), "description": strings.TrimSpace(description)}
		if prev != nil {
			d["previous_name"], d["previous_description"] = prev.Name, prev.Description
		}
		return d
	})
}

func (s *RoleService) updateRole(ctx context.Context, roleID, name, description string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrRoleNameRequired
	}
	if err := s.roles.UpdateRole(ctx, roleID, name, strings.TrimSpace(description)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrRoleNotFound
		}
		return fmt.Errorf("update role: %w", err)
	}
	return nil
}

// ArchiveRole archives a role no console account holds. Roles are never
// deleted: an archived role keeps its permissions and name, cannot be
// assigned or changed, and can be restored. A refusal because accounts hold
// the role records how many do.
func (s *RoleService) ArchiveRole(ctx context.Context, actorUUID, roleID string) error {
	var (
		prev    *store.RoleRecord
		holders int
	)
	return s.audited(ctx, actorUUID, ActionRoleArchive, roleID, func(ctx context.Context) error {
		prev, _ = s.roles.GetRole(ctx, roleID)
		var err error
		holders, err = s.roles.ArchiveRole(ctx, roleID, actorUUID)
		if errors.Is(err, store.ErrNotFound) {
			return ErrRoleNotFound
		}
		if errors.Is(err, store.ErrRoleInUse) {
			return &RoleInUseError{Holders: holders}
		}
		return err
	}, func(err error) map[string]any {
		d := map[string]any{}
		if prev != nil {
			d["name"] = prev.Name
		}
		if errors.Is(err, store.ErrRoleInUse) {
			d["holders"] = holders
		}
		return d
	})
}

// RestoreRole un-archives a role, so it can be assigned and changed again.
func (s *RoleService) RestoreRole(ctx context.Context, actorUUID, roleID string) error {
	var prev *store.RoleRecord
	return s.audited(ctx, actorUUID, ActionRoleRestore, roleID, func(ctx context.Context) error {
		prev, _ = s.roles.GetRole(ctx, roleID)
		err := s.roles.RestoreRole(ctx, roleID, actorUUID)
		if errors.Is(err, store.ErrNotFound) {
			return ErrRoleNotFound
		}
		return err
	}, func(error) map[string]any {
		d := map[string]any{}
		if prev != nil {
			d["name"] = prev.Name
		}
		return d
	})
}

// RoleInUseError refuses archiving a role that console accounts hold. It
// matches store.ErrRoleInUse with errors.Is.
type RoleInUseError struct{ Holders int }

func (e *RoleInUseError) Error() string {
	return fmt.Sprintf("%d console account(s) hold this role", e.Holders)
}

func (e *RoleInUseError) Unwrap() error { return store.ErrRoleInUse }

// SetPermissions replaces the full permission set for a role.
// callerPerms is the resolved permission set of the caller; every permission
// being written must be present in callerPerms (F-7: no privilege escalation).
// SetPermissions replaces a role's permissions. The audit entry records
// which were added and which removed.
func (s *RoleService) SetPermissions(ctx context.Context, actorUUID string, callerPerms map[string]struct{}, roleID string, permissions []string) error {
	var prev []string
	return s.audited(ctx, actorUUID, ActionRolePermissionsSet, roleID, func(ctx context.Context) error {
		var err error
		if prev, err = s.roles.GetRolePermissions(ctx, roleID); err != nil {
			return fmt.Errorf("set permissions: load current: %w", err)
		}
		return s.setPermissions(ctx, callerPerms, roleID, permissions)
	}, func(err error) map[string]any {
		if err != nil {
			return nil
		}
		added, removed := permissionDiff(prev, permissions)
		return map[string]any{"added": added, "removed": removed}
	})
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
		if errors.Is(err, store.ErrRoleArchived) {
			return store.ErrRoleArchived
		}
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
		RoleID:         r.RoleID,
		Name:           r.Name,
		Description:    r.Description,
		IsSystem:       r.IsSystem,
		CreatedAt:      r.CreatedAt.Format(time.RFC3339),
		Archived:       r.Archived(),
		ArchivedAt:     rfc3339(r.ArchivedAt),
		ArchivedByUUID: r.ArchivedByUUID,
		RestoredAt:     rfc3339(r.RestoredAt),
		RestoredByUUID: r.RestoredByUUID,
	}
}

func rfc3339(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(time.RFC3339)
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
