package store

import (
	"context"
	"errors"
	"time"
)

var (
	ErrUsernameAlreadyExists = errors.New("username already exists")
	// ErrAdminUserAlreadyArchived and ErrAdminUserNotArchived refuse an
	// archive of an archived account and a restore of one that is not.
	ErrAdminUserAlreadyArchived = errors.New("account is already archived")
	ErrAdminUserNotArchived     = errors.New("account is not archived")
	// ErrLastActiveAdmin refuses archiving the last active account with no
	// expiry that holds the protected role (see CountLastingAdmins).
	ErrLastActiveAdmin = errors.New("the last active admin cannot be archived")
)

// AdminUserRecord represents a row in the admin_users table.
type AdminUserRecord struct {
	UUID         string
	Username     string
	PasswordHash string
	RoleID       string
	// Archived accounts cannot sign in; restoring brings them back.
	Archived       bool
	ArchivedAt     *time.Time
	ArchivedByUUID string // "" for the system (migration 0005)
	MustChangePW   bool
	ExpiresAt      *time.Time // nil = no expiry
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LastLoginAt    *time.Time
}

// AdminUserStore manages server operator accounts.
type AdminUserStore interface {
	AdminUserPager

	// CreateAdminUser inserts a new admin user with the given role.
	// Returns ErrUsernameAlreadyExists if the username is taken.
	CreateAdminUser(ctx context.Context, uuid, username, passwordHash, roleID string) error

	// GetAdminUserByUsername returns the user with the given username, or ErrNotFound.
	GetAdminUserByUsername(ctx context.Context, username string) (*AdminUserRecord, error)

	// GetAdminUserByUUID returns the user with the given UUID, or ErrNotFound.
	GetAdminUserByUUID(ctx context.Context, uuid string) (*AdminUserRecord, error)

	// ListAdminUsers returns all admin users ordered by username.
	ListAdminUsers(ctx context.Context) ([]AdminUserRecord, error)

	// SetMustChangePW updates the must_change_pw flag.
	SetMustChangePW(ctx context.Context, uuid string, mustChange bool) error

	// UpdatePasswordHash replaces the password_hash and clears must_change_pw.
	UpdatePasswordHash(ctx context.Context, uuid, passwordHash string) error

	// ResetPassword sets a temporary password hash and must_change_pw in one
	// write, so a reset account can never be left with a usable password it
	// is not forced to change. Returns ErrNotFound for an unknown account.
	ResetPassword(ctx context.Context, uuid, passwordHash string) error

	// UpdateLastLogin sets last_login_at_ms to the provided time.
	UpdateLastLogin(ctx context.Context, uuid string, t time.Time) error

	// ArchiveAdminUser archives an account, recording who and when. When the
	// account holds protectRole, it is refused with ErrLastActiveAdmin if no
	// other active account with no expiry holds it, checked inside the same
	// write. Returns ErrNotFound or ErrAdminUserAlreadyArchived.
	ArchiveAdminUser(ctx context.Context, uuid, archivedByUUID, protectRole string) error

	// RestoreAdminUser brings an archived account back, recording who and
	// when. Returns ErrNotFound or ErrAdminUserNotArchived.
	RestoreAdminUser(ctx context.Context, uuid, restoredByUUID string) error

	// SetAdminUserRole assigns a role to an admin user.
	SetAdminUserRole(ctx context.Context, uuid, roleID string) error

	// SetAdminUserExpiry sets or clears the expires_at_ms for an admin account.
	// Passing nil clears the expiry (account never expires).
	SetAdminUserExpiry(ctx context.Context, uuid string, expiresAt *time.Time) error

	// AnyAdminExists returns true if at least one admin_user row exists.
	AnyAdminExists(ctx context.Context) (bool, error)

	// CountLastingAdmins returns how many accounts other than excludeUUID hold
	// roleID, are not archived and have no expiry: the ones that keep the
	// console administrable however long it runs. The last-admin rule needs
	// one to remain after archiving, demoting or setting an expiry on an
	// admin; counting accounts that merely have not expired yet would let two
	// admins give each other dates and both lapse (SRV-RBAC-01). Call it
	// inside the write it guards (DB-BL-03).
	CountLastingAdmins(ctx context.Context, roleID, excludeUUID string) (int, error)
}
