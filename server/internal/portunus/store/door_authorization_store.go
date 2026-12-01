package store

import (
	"context"
	"errors"
	"time"
)

var ErrAuthorizationAlreadyExists = errors.New("authorization already exists for this member and door")

// DoorAuthorizationRecord represents a row in the door_authorizations table.
// Access is granted to a physical door, never to the module mounted on it, so
// replacing or revoking a module leaves every grant on its door untouched.
type DoorAuthorizationRecord struct {
	AuthorizationID int64
	MemberUUID      string
	DoorID          string
	GrantedAt       time.Time
	GrantedByUUID   string
	ExpiresAt       *time.Time
	RevokedAt       *time.Time
	RevokedByUUID   string
}

// ModuleDoorBinding is what the access decision needs to know about the
// module a card was tapped on: what kind of module it is and which door it
// opens, if any.
type ModuleDoorBinding struct {
	ModuleType  ModuleType
	DoorID      string // empty when the module has no door
	DoorRetired bool
}

// DoorAuthorizationStore manages per-door access grants.
// Default-deny: no row means no access regardless of member status.
type DoorAuthorizationStore interface {
	// GrantAuthorization creates a new authorization. Returns
	// ErrAuthorizationAlreadyExists if an active (non-revoked) authorization
	// already exists for the (memberUUID, doorID) pair.
	// grantedByUUID may be empty for automated grants.
	GrantAuthorization(ctx context.Context, memberUUID, doorID, grantedByUUID string,
		expiresAt *time.Time) error

	// RevokeAuthorization soft-deletes the authorization by setting
	// revoked_at_ms. Returns ErrNotFound if no active authorization exists.
	RevokeAuthorization(ctx context.Context, memberUUID, doorID, revokedByUUID string) error

	// GetAuthorization returns the most recent authorization for the
	// (memberUUID, doorID) pair, or ErrNotFound.
	GetAuthorization(ctx context.Context, memberUUID, doorID string) (*DoorAuthorizationRecord, error)

	// ListByMember returns all authorizations for a member, ordered by
	// granted_at_ms DESC.
	ListByMember(ctx context.Context, memberUUID string) ([]DoorAuthorizationRecord, error)

	// ListByDoor returns all authorizations for a door, ordered by
	// granted_at_ms DESC.
	ListByDoor(ctx context.Context, doorID string) ([]DoorAuthorizationRecord, error)

	// HasActiveAuthorization reports whether memberUUID holds a non-revoked,
	// non-expired authorization on doorID. Returns the authorization_id when
	// true so callers can record it in audit details.
	HasActiveAuthorization(ctx context.Context, memberUUID, doorID string) (authorizationID int64, ok bool, err error)

	// DoorRetired reports whether a door is retired. Returns ErrNotFound if
	// the door does not exist.
	DoorRetired(ctx context.Context, doorID string) (bool, error)

	// ResolveModuleDoor returns the module's type and door binding.
	// Returns ErrNotFound if the module does not exist.
	ResolveModuleDoor(ctx context.Context, moduleID string) (ModuleDoorBinding, error)
}
