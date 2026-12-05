package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"time"
)

var (
	ErrCredentialConflict = errors.New("credential already assigned to another credential")
	// ErrCredentialNotInactive: only an inactive credential can be reactivated.
	ErrCredentialNotInactive = errors.New("credential is not inactive")
	// ErrCredentialNotArchived: only an archived credential can be restored.
	ErrCredentialNotArchived = errors.New("credential is not archived")
	// ErrCredentialAlreadyArchived: archiving twice is refused, because a
	// second archive would move archived_at past the grants the first one
	// revoked, and a restore could no longer give them back.
	ErrCredentialAlreadyArchived = errors.New("credential is already archived")
	// ErrCredentialNotPending: only a pending_permission_assignment credential can be
	// activated by an account.
	ErrCredentialNotPending = errors.New("credential is not pending_permission_assignment")
	// ErrCredentialNoActiveDoor: a credential is activated only while it holds an
	// active, unexpired door grant.
	ErrCredentialNoActiveDoor = errors.New("credential holds no active door grant")
)

// CredentialState is a credential's lifecycle state (docs/credential_lifecycle_plan.md).
// It is the only state a credential has.
type CredentialState string

const (
	// CredentialStateCreated: recorded, with no active door grant.
	CredentialStateCreated CredentialState = "created"
	// CredentialStatePendingPermission: holds a door and has not scanned
	// successfully since it got it (or since it was reactivated or restored).
	CredentialStatePendingPermission CredentialState = "pending_permission_assignment"
	// CredentialStateActive: has scanned successfully.
	CredentialStateActive CredentialState = "active"
	// CredentialStateInactive: a hard expiry or the inactivity limit passed. Its
	// grants are kept for reactivation.
	CredentialStateInactive CredentialState = "inactive"
	// CredentialStateArchived: inactive past the archive threshold, or archived by
	// an account. Its grants were revoked.
	CredentialStateArchived CredentialState = "archived"
)

// CredentialStates lists every state, in lifecycle order.
func CredentialStates() []CredentialState {
	return []CredentialState{CredentialStateCreated, CredentialStatePendingPermission,
		CredentialStateActive, CredentialStateInactive, CredentialStateArchived}
}

// CanOpenDoors reports whether a credential in this state may be granted at a
// door it holds. Every other state is an explicit deny.
func (s CredentialState) CanOpenDoors() bool {
	return s == CredentialStatePendingPermission || s == CredentialStateActive
}

// InactiveReason says why a credential became inactive. Only an inactivity lapse
// may be undone by a sponsor; a hard expiry needs an account.
type InactiveReason string

const (
	InactiveReasonNone       InactiveReason = ""
	InactiveReasonHardExpiry InactiveReason = "hard_expiry"
	InactiveReasonInactivity InactiveReason = "inactivity"
)

// CredentialRecord represents a row in the credentials table.
type CredentialRecord struct {
	CredentialID            string
	CredentialHash          []byte // nil until enrolled
	State                   CredentialState
	InactiveReason          InactiveReason // set only while State is inactive
	StateChangedAt          time.Time      // when the credential entered State
	ExpiresAt               *time.Time
	InactivityLimitDays     *int
	ActivatedAt             *time.Time // first successful scan; nil until then
	LastAccessAt            *time.Time
	CreatedAt               time.Time
	CreatedByUUID           string
	ArchivedAt              *time.Time
	ArchivedByUUID          string
	RestoredAt              *time.Time // last restore from archived; nil if never
	RestoredByUUID          string
	SponsoredByCredentialID string // the credential who sponsored this one at a PEU; "" if none
	EnrolledAtModuleID      string // the PEU where it was sponsored; "" if none
}

// ArchiveMismatch is one contradiction RepairArchiveMismatches settled:
// a credential moved back to archived (DoorID empty), or an archived
// credential's active grant on DoorID revoked.
type ArchiveMismatch struct {
	CredentialID string
	DoorID       string
	WasState     CredentialState // the state it was in, for a credential moved back
}

// RestoreResult is what restoring an archived credential did.
type RestoreResult struct {
	State    CredentialState // pending_permission_assignment, or created if no door came back
	Restored []string        // doors granted again, sorted
	Skipped  []SkippedGrant  // doors its archiving revoked that were not granted again
}

// SkippedGrant is a door a restore did not grant again, and why: Why is
// "door_retired", "grant_expired" or "already_held".
type SkippedGrant struct {
	DoorID string
	Why    string
}

// CredentialStore manages the credentials lifecycle.
type CredentialStore interface {
	CredentialPager

	// CreateCredential inserts a new credential in the created state with its
	// credential hash: a credential never exists without its card. uuid must be
	// a v4 UUID string. Returns ErrCredentialConflict if the hash
	// already belongs to a credential.
	CreateCredential(ctx context.Context, uuid, createdByUUID string, credentialHash []byte,
		expiresAt *time.Time, inactivityLimitDays *int) error

	// CreateSponsoredCredential creates a credential with its credential
	// hash, the sponsoring credential and the PEU it was enrolled at, and
	// copies the sponsor's doors, all in one write. Each of the sponsor's
	// active, unexpired grants on a door in service is copied with its
	// schedule and expiry, so a sponsor never hands out more than it holds.
	// With a door the credential starts pending_permission_assignment,
	// otherwise created. It returns the copied doors, sorted. Returns
	// ErrCredentialConflict if the hash already belongs to a credential.
	//
	// pick, when set, is the sponsor's choice on a PEU door picker: only the
	// chosen rows of the sponsor's door list (SponsorDoors) are copied, after
	// checking, inside the write, that the list still has pick.Digest
	// (ErrSponsorDoorsChanged otherwise) and that the mask chooses at least
	// one listed row (ErrInvalidDoorPick otherwise).
	CreateSponsoredCredential(ctx context.Context, uuid string, credentialHash []byte, sponsorUUID, moduleID string,
		pick *DoorPick) (doors []string, err error)

	// SponsorDoors returns the doors a sponsor holds an active, unexpired
	// grant on, in service: what it can hand on. Ordered by name, then door
	// ID, at most MaxSponsorDoors; truncated reports more.
	SponsorDoors(ctx context.Context, sponsorUUID string, now time.Time) (doors []SponsorDoor, truncated bool, err error)

	// GetCredential returns the credential with the given UUID, or ErrNotFound.
	GetCredential(ctx context.Context, uuid string) (*CredentialRecord, error)

	// GetCredentialByHash returns the credential whose credential_hash matches,
	// or ErrNotFound.
	GetCredentialByHash(ctx context.Context, credentialHash []byte) (*CredentialRecord, error)

	// ListCredentials returns all credentials rows ordered by created_at_ms DESC.
	ListCredentials(ctx context.Context) ([]CredentialRecord, error)

	// ListCreated returns the credentials waiting for a door (state created),
	// oldest first.
	ListCreated(ctx context.Context) ([]CredentialRecord, error)

	// RecordGrantedAccess records a granted scan at t. In the same write it
	// moves a pending_permission_assignment credential to active, and reports
	// whether it did.
	RecordGrantedAccess(ctx context.Context, uuid string, t time.Time) (activated bool, err error)

	// ArchiveCredential moves a credential to archived and records who did it and
	// when. In the same transaction it revokes the credential's active door
	// grants with revoked_reason credential_archived (returning their door IDs,
	// sorted), so no door lists an archived credential as having access.
	// Returns ErrNotFound, or ErrCredentialAlreadyArchived.
	ArchiveCredential(ctx context.Context, uuid, archivedByUUID string) (revokedDoors []string, err error)

	// InactivateByHardDeadline moves active and pending credentials whose
	// expires_at_ms is at or before cutoff to inactive (hard_expiry), and
	// returns them, sorted.
	InactivateByHardDeadline(ctx context.Context, cutoff time.Time) ([]string, error)

	// InactivateByInactivity moves active and pending credentials with an
	// inactivity limit and no successful scan within it, counted from the
	// later of their last scan and entering their state, to inactive
	// (inactivity), and returns them, sorted.
	InactivateByInactivity(ctx context.Context, now time.Time) ([]string, error)

	// InactivateIfLapsed applies the two rules above to one credential at
	// now, in one write: hard expiry first, then inactivity. It returns the
	// reason it moved the credential to inactive, or InactiveReasonNone when
	// the credential had not lapsed or another writer (the sweep) already
	// moved it. A scan calls it so a lapse takes effect at once, not at the
	// next sweep.
	InactivateIfLapsed(ctx context.Context, uuid string, now time.Time) (InactiveReason, error)

	// RepairArchiveMismatches finds records that contradict themselves about
	// being archived and settles them as archived, in one write: a credential
	// in another state whose last archive was never restored goes back to
	// archived (keeping that archive's time, so a restore still finds the
	// grants it revoked), and an archived credential's active grants are
	// revoked as credential_archived at its archive time. Neither should
	// ever exist; each one found is returned so the caller can raise it.
	RepairArchiveMismatches(ctx context.Context, now time.Time) ([]ArchiveMismatch, error)

	// ArchiveInactive archives credentials inactive for longer than afterDays,
	// revoking their grants as ArchiveCredential does (actor: system), and
	// returns them, sorted.
	ArchiveInactive(ctx context.Context, now time.Time, afterDays int) ([]string, error)

	// ArchiveStaleCreated archives credentials still in created ttlDays after
	// entering it. Returns how many.
	ArchiveStaleCreated(ctx context.Context, now time.Time, ttlDays int) (int64, error)

	// ReactivateCredential moves an inactive credential back to
	// pending_permission_assignment, clearing its inactive reason and
	// restarting its inactivity clock. Its grants were kept while inactive.
	// With setExpiry it also sets expires_at to expiresAt (nil clears it), in
	// the same write. Returns ErrNotFound, or ErrCredentialNotInactive.
	ReactivateCredential(ctx context.Context, uuid string, expiresAt *time.Time, setExpiry bool) error

	// ActivateCredential moves a pending_permission_assignment credential that holds
	// at least one active, unexpired door grant to active, as its first
	// successful scan would, and restarts its inactivity clock. activated_at
	// keeps the first activation. Returns ErrNotFound, ErrCredentialNotPending or
	// ErrCredentialNoActiveDoor.
	ActivateCredential(ctx context.Context, uuid string, now time.Time) error

	// RestoreCredential brings an archived credential back. In one transaction it
	// grants again, as new rows, the doors its most recent archiving revoked
	// (revoked_reason credential_archived, revoked when the credential was archived),
	// skipping retired doors, grants past their own expiry and doors it
	// already holds; then moves the credential to pending_permission_assignment,
	// or to created if no door came back, and records who restored it.
	// Returns ErrNotFound, or ErrCredentialNotArchived.
	RestoreCredential(ctx context.Context, uuid, restoredByUUID string) (RestoreResult, error)

	// UpdateCredentialPolicy updates the policy fields of a credential: expires_at and
	// inactivity_limit_days. Pass nil to clear a field. Returns ErrNotFound if
	// the credential does not exist.
	UpdateCredentialPolicy(ctx context.Context, uuid string, expiresAt *time.Time, inactivityLimitDays *int) error
}

// MaxSponsorDoors is the most doors a PEU picker lists: a door_mask is 32 bits.
const MaxSponsorDoors = 32

// SponsorDoor is one door a sponsor can hand on.
type SponsorDoor struct {
	DoorID string
	Name   string
}

// DoorPick is a sponsor's choice on a PEU door picker: bit i of Mask
// chooses row i of the list whose SponsorDoorsDigest is Digest.
type DoorPick struct {
	Mask   uint32
	Digest []byte
}

var (
	// ErrSponsorDoorsChanged refuses a pick made from a door list that no
	// longer matches the sponsor's grants.
	ErrSponsorDoorsChanged = errors.New("the sponsor's doors changed since they were listed")
	// ErrInvalidDoorPick refuses a pick that chooses no listed door.
	ErrInvalidDoorPick = errors.New("the door pick chooses no listed door")
)

// SponsorDoorsDigest is the first 16 bytes of a SHA-256 over the doors' IDs
// and names, each length-prefixed, in order: a PEU echoes it with its pick,
// and any change to the list (a grant revoked or added, a door renamed or
// retired) changes it.
func SponsorDoorsDigest(doors []SponsorDoor) []byte {
	h := sha256.New()
	var n [8]byte
	for _, d := range doors {
		for _, f := range []string{d.DoorID, d.Name} {
			binary.BigEndian.PutUint64(n[:], uint64(len(f)))
			h.Write(n[:])
			h.Write([]byte(f))
		}
	}
	return h.Sum(nil)[:16]
}
