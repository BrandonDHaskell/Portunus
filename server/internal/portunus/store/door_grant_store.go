package store

import (
	"context"
	"errors"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
)

var ErrAuthorizationAlreadyExists = errors.New("authorization already exists for this credential and door")

// ErrGrantCredentialInactive and ErrGrantCredentialArchived refuse a grant
// to a credential that must be reactivated or restored first; checked inside
// the grant's write, so a credential archived a moment earlier cannot slip
// through (DB-INT-04).
var (
	ErrGrantCredentialInactive = errors.New("credential is inactive")
	ErrGrantCredentialArchived = errors.New("credential is archived")
)

// DoorGrantRecord represents a row in the door_grants table.
// Access is granted to a physical door, never to the module mounted on it, so
// replacing or revoking a module leaves every grant on its door untouched.
type DoorGrantRecord struct {
	GrantID       int64
	CredentialID  string
	DoorID        string
	GrantedAt     time.Time
	GrantedByUUID string
	// GrantedByCredentialID is the sponsor whose grant this copied at a PEU;
	// "" when an account granted it.
	GrantedByCredentialID string
	ExpiresAt             *time.Time
	RevokedAt             *time.Time
	RevokedByUUID         string
	RevokedReason         RevokedReason // empty for grants revoked before migration 0038
	Schedule              schedule.Schedule
}

// RevokedReason says why a door grant was revoked, so restoring an archived
// credential can give back exactly the doors archiving took.
type RevokedReason string

const (
	RevokedReasonAccount            RevokedReason = "account"
	RevokedReasonCredentialArchived RevokedReason = "credential_archived" //nolint:gosec // G101: a revoke reason, not a secret
	RevokedReasonDoorRetired        RevokedReason = "door_retired"
)

// ModuleDoorBinding is what the access decision needs to know about the
// module a card was tapped on: what kind of module it is and which door it
// opens, if any.
type ModuleDoorBinding struct {
	ModuleType  ModuleType
	DoorID      string // empty when the module has no door
	DoorRetired bool
}

// DoorGrantStore manages per-door access grants.
// Default-deny: no row means no access regardless of credential status.
type DoorGrantStore interface {
	// GrantAuthorization creates a new authorization. Returns
	// ErrAuthorizationAlreadyExists if an active (non-revoked) authorization
	// already exists for the (credentialID, doorID) pair.
	// grantedByUUID may be empty for automated grants. In the same write a
	// created credential moves to pending_permission_assignment; promoted reports
	// whether it did.
	GrantAuthorization(ctx context.Context, credentialID, doorID, grantedByUUID string,
		expiresAt *time.Time, sched schedule.Schedule) (promoted bool, err error)

	// SetGrantSchedule replaces the schedule of the active grant for the
	// (credentialID, doorID) pair. Returns ErrNotFound if there is none.
	SetGrantSchedule(ctx context.Context, credentialID, doorID string, sched schedule.Schedule) error

	// RevokeAuthorization revokes the authorization (revoked_at_ms set,
	// revoked_reason account; the row is kept). Returns ErrNotFound if no
	// active authorization exists. In the same write a
	// pending_permission_assignment credential left with no active grant moves
	// back to created; demoted reports whether it did.
	RevokeAuthorization(ctx context.Context, credentialID, doorID, revokedByUUID string) (demoted bool, err error)

	// GetAuthorization returns the most recent authorization for the
	// (credentialID, doorID) pair, or ErrNotFound.
	GetAuthorization(ctx context.Context, credentialID, doorID string) (*DoorGrantRecord, error)

	// ListByCredential returns all authorizations for a credential, ordered by
	// granted_at_ms DESC.
	ListByCredential(ctx context.Context, credentialID string) ([]DoorGrantRecord, error)

	// ListByDoor returns all authorizations for a door, ordered by
	// granted_at_ms DESC.
	ListByDoor(ctx context.Context, doorID string) ([]DoorGrantRecord, error)

	// HasActiveAuthorization reports whether credentialID holds a non-revoked,
	// non-expired authorization on doorID. Returns the grant_id when
	// true so callers can record it in audit details.
	HasActiveAuthorization(ctx context.Context, credentialID, doorID string) (authorizationID int64, ok bool, err error)

	// DoorRetired reports whether a door is retired. Returns ErrNotFound if
	// the door does not exist.
	DoorRetired(ctx context.Context, doorID string) (bool, error)

	// ResolveModuleDoor returns the module's type and door binding.
	// Returns ErrNotFound if the module does not exist.
	ResolveModuleDoor(ctx context.Context, moduleID string) (ModuleDoorBinding, error)
}
