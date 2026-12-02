package store

import (
	"context"
	"errors"
	"time"
)

var (
	ErrRoleIsSystem = errors.New("cannot modify or archive a system role")
	// ErrRoleExists: another role already has that ID or name (names compare
	// case-insensitively). Archived
	// roles keep theirs, so they count.
	ErrRoleExists = errors.New("a role with that name already exists")
	// ErrRoleInUse: a console account holds the role, so it cannot be archived.
	ErrRoleInUse = errors.New("the role is held by a console account")
	// ErrRoleArchived: the role is archived, so it cannot be changed or
	// assigned until it is restored.
	ErrRoleArchived = errors.New("the role is archived")
	// ErrRoleNotArchived: restore was asked of a role that is not archived.
	ErrRoleNotArchived = errors.New("the role is not archived")
)

// RoleRecord represents a row in the roles table.
type RoleRecord struct {
	RoleID      string
	Name        string
	Description string
	IsSystem    bool
	CreatedAt   time.Time

	// The most recent archive and restore, kept on the row for the record
	// (every one is also in the audit log). ArchivedAt is nil unless the
	// role is archived now.
	ArchivedAt     *time.Time
	ArchivedByUUID string
	RestoredAt     *time.Time
	RestoredByUUID string
}

// Archived reports whether the role is archived now.
func (r *RoleRecord) Archived() bool { return r.ArchivedAt != nil }

// RoleStore manages runtime-configurable roles and their permission sets.
type RoleStore interface {
	// CreateRole inserts a new non-system role. Returns ErrRoleExists if the
	// ID or name is taken.
	CreateRole(ctx context.Context, roleID, name, description string) error

	// GetRole returns the role with the given ID, or ErrNotFound.
	GetRole(ctx context.Context, roleID string) (*RoleRecord, error)

	// ListRoles returns all roles, archived ones included, ordered by name.
	ListRoles(ctx context.Context) ([]RoleRecord, error)

	// UpdateRole changes the mutable fields of a non-system role.
	// Returns ErrRoleIsSystem if is_system = 1, ErrRoleArchived if archived,
	// ErrRoleExists if the name is taken, ErrNotFound if the role does not exist.
	UpdateRole(ctx context.Context, roleID, name, description string) error

	// ArchiveRole archives a role, recording who did it. Roles are never
	// deleted. Returns ErrRoleIsSystem, ErrRoleArchived (already archived),
	// ErrRoleInUse (with the number of accounts holding it) or ErrNotFound.
	ArchiveRole(ctx context.Context, roleID, byUUID string) (holders int, err error)

	// RestoreRole un-archives a role, recording who did it. Returns
	// ErrRoleNotArchived or ErrNotFound.
	RestoreRole(ctx context.Context, roleID, byUUID string) error

	// SetRolePermissions replaces the full permission set for a role in a
	// single transaction. Passing an empty slice clears all permissions.
	// Returns ErrRoleArchived if the role is archived.
	SetRolePermissions(ctx context.Context, roleID string, permissions []string) error

	// GetRolePermissions returns all permission strings assigned to a role,
	// sorted lexicographically. Returns an empty slice for roles with no
	// permissions.
	GetRolePermissions(ctx context.Context, roleID string) ([]string, error)
}
