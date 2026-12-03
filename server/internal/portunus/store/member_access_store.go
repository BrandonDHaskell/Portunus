package store

import (
	"context"
	"errors"
	"time"
)

var (
	ErrMemberCredentialConflict = errors.New("credential already assigned to another member")
	// ErrMemberNotInactive: only an inactive member can be reactivated.
	ErrMemberNotInactive = errors.New("member is not inactive")
	// ErrMemberNotArchived: only an archived member can be restored.
	ErrMemberNotArchived = errors.New("member is not archived")
	// ErrMemberNotPending: only a pending_permission_assignment member can be
	// activated by an account.
	ErrMemberNotPending = errors.New("member is not pending_permission_assignment")
	// ErrMemberNoActiveDoor: a member is activated only while it holds an
	// active, unexpired door grant.
	ErrMemberNoActiveDoor = errors.New("member holds no active door grant")
)

// MemberState is a member's lifecycle state (docs/member_lifecycle_plan.md).
// It is the only state a member has; the retired status and
// provisioning_status columns (migration 0038) are never read.
type MemberState string

const (
	// MemberStateCreated: recorded, with no active door grant.
	MemberStateCreated MemberState = "created"
	// MemberStatePendingPermission: holds a door and has not scanned
	// successfully since it got it (or since it was reactivated or restored).
	MemberStatePendingPermission MemberState = "pending_permission_assignment"
	// MemberStateActive: has scanned successfully.
	MemberStateActive MemberState = "active"
	// MemberStateInactive: a hard expiry or the inactivity limit passed. Its
	// grants are kept for reactivation.
	MemberStateInactive MemberState = "inactive"
	// MemberStateArchived: inactive past the archive threshold, or archived by
	// an account. Its grants were revoked.
	MemberStateArchived MemberState = "archived"
)

// MemberStates lists every state, in lifecycle order.
func MemberStates() []MemberState {
	return []MemberState{MemberStateCreated, MemberStatePendingPermission,
		MemberStateActive, MemberStateInactive, MemberStateArchived}
}

// CanOpenDoors reports whether a member in this state may be granted at a
// door it holds. Every other state is an explicit deny.
func (s MemberState) CanOpenDoors() bool {
	return s == MemberStatePendingPermission || s == MemberStateActive
}

// InactiveReason says why a member became inactive. Only an inactivity lapse
// may be undone by a sponsor; a hard expiry needs an account.
type InactiveReason string

const (
	InactiveReasonNone       InactiveReason = ""
	InactiveReasonHardExpiry InactiveReason = "hard_expiry"
	InactiveReasonInactivity InactiveReason = "inactivity"
)

// MemberAccessRecord represents a row in the member_access table.
type MemberAccessRecord struct {
	UUID                string
	CredentialHash      []byte // nil until enrolled
	State               MemberState
	InactiveReason      InactiveReason // set only while State is inactive
	StateChangedAt      time.Time      // when the member entered State
	Enabled             bool
	ExpiresAt           *time.Time
	InactivityLimitDays *int
	ActivatedAt         *time.Time // first successful scan; nil until then
	LastAccessAt        *time.Time
	CreatedAt           time.Time
	CreatedByUUID       string
	PromotedFromUUID    string
	ArchivedAt          *time.Time
	ArchivedByUUID      string
	RestoredAt          *time.Time // last restore from archived; nil if never
	RestoredByUUID      string
	SponsoredByUUID     string // the member who sponsored this one at a PEU; "" if none
	EnrolledAtModuleID  string // the PEU where it was sponsored; "" if none
	// Label is the operator's optional free-text name for the member ("" =
	// none). Personal data: archiving can clear it.
	Label string
}

// RestoreResult is what restoring an archived member did.
type RestoreResult struct {
	State    MemberState    // pending_permission_assignment, or created if no door came back
	Restored []string       // doors granted again, sorted
	Skipped  []SkippedGrant // doors its archiving revoked that were not granted again
}

// SkippedGrant is a door a restore did not grant again, and why: Why is
// "door_retired", "grant_expired" or "already_held".
type SkippedGrant struct {
	DoorID string
	Why    string
}

// MemberLabelReader resolves members' labels for display.
type MemberLabelReader interface {
	// MemberLabels returns the label of each given member that has one;
	// members without a label, and unknown UUIDs, are absent.
	MemberLabels(ctx context.Context, uuids []string) (map[string]string, error)
}

// MemberAccessStore manages the member_access lifecycle.
type MemberAccessStore interface {
	MemberPager

	// CreateMember inserts a new member in the created state. uuid must be a
	// v4 UUID string. createdByUUID may be empty (a PEU capture, bootstrap).
	CreateMember(ctx context.Context, uuid, createdByUUID string,
		expiresAt *time.Time, inactivityLimitDays *int) error

	// CreateSponsoredMember creates a member in the created state with its
	// credential hash, the sponsoring member and the PEU it was enrolled at,
	// all in one write, so no member is left without its card. Returns
	// ErrMemberCredentialConflict if the hash already belongs to a member.
	CreateSponsoredMember(ctx context.Context, uuid string, credentialHash []byte, sponsorUUID, moduleID string) error

	// GetMember returns the member with the given UUID, or ErrNotFound.
	GetMember(ctx context.Context, uuid string) (*MemberAccessRecord, error)

	// GetMemberByCredential returns the member whose credential_hash matches,
	// or ErrNotFound.
	GetMemberByCredential(ctx context.Context, credentialHash []byte) (*MemberAccessRecord, error)

	// ListMembers returns all member_access rows ordered by created_at_ms DESC.
	ListMembers(ctx context.Context) ([]MemberAccessRecord, error)

	// ListCreated returns the members waiting for a door (state created),
	// oldest first.
	ListCreated(ctx context.Context) ([]MemberAccessRecord, error)

	// SetEnabled updates the enabled flag.
	SetEnabled(ctx context.Context, uuid string, enabled bool) error

	// AttachCredential sets credential_hash on a member that does not yet have
	// one. Returns ErrMemberCredentialConflict if the hash is already assigned
	// to any other member. Returns ErrNotFound if uuid does not exist.
	AttachCredential(ctx context.Context, uuid string, credentialHash []byte) error

	// RecordGrantedAccess records a granted scan at t. In the same write it
	// moves a pending_permission_assignment member to active, and reports
	// whether it did.
	RecordGrantedAccess(ctx context.Context, uuid string, t time.Time) (activated bool, err error)

	// SetMemberLabel sets the member's label; "" clears it. The caller
	// validates the text. Returns ErrNotFound if the member does not exist.
	SetMemberLabel(ctx context.Context, uuid, label string) error

	// ArchiveMember moves a member to archived and records who did it and
	// when. In the same transaction it revokes the member's active door
	// grants with revoked_reason member_archived (returning their door IDs,
	// sorted), so no door lists an archived member as having access; with
	// clearLabel it also clears the label.
	ArchiveMember(ctx context.Context, uuid, archivedByUUID string, clearLabel bool) (revokedDoors []string, err error)

	// InactivateByHardDeadline moves active and pending members whose
	// expires_at_ms is at or before cutoff to inactive (hard_expiry), and
	// returns them, sorted.
	InactivateByHardDeadline(ctx context.Context, cutoff time.Time) ([]string, error)

	// InactivateByInactivity moves active and pending members with an
	// inactivity limit and no successful scan within it, counted from the
	// later of their last scan and entering their state, to inactive
	// (inactivity), and returns them, sorted.
	InactivateByInactivity(ctx context.Context, now time.Time) ([]string, error)

	// ArchiveInactive archives members inactive for longer than afterDays,
	// revoking their grants as ArchiveMember does (actor: system), and
	// returns them, sorted.
	ArchiveInactive(ctx context.Context, now time.Time, afterDays int) ([]string, error)

	// ArchiveStaleCreated archives members still in created ttlDays after
	// entering it. Returns how many.
	ArchiveStaleCreated(ctx context.Context, now time.Time, ttlDays int) (int64, error)

	// ReactivateMember moves an inactive member back to
	// pending_permission_assignment, clearing its inactive reason and
	// restarting its inactivity clock. Its grants were kept while inactive.
	// With setExpiry it also sets expires_at to expiresAt (nil clears it), in
	// the same write. Returns ErrNotFound, or ErrMemberNotInactive.
	ReactivateMember(ctx context.Context, uuid string, expiresAt *time.Time, setExpiry bool) error

	// ActivateMember moves a pending_permission_assignment member that holds
	// at least one active, unexpired door grant to active, as its first
	// successful scan would, and restarts its inactivity clock. activated_at
	// keeps the first activation. Returns ErrNotFound, ErrMemberNotPending or
	// ErrMemberNoActiveDoor.
	ActivateMember(ctx context.Context, uuid string, now time.Time) error

	// RestoreMember brings an archived member back. In one transaction it
	// grants again, as new rows, the doors its most recent archiving revoked
	// (revoked_reason member_archived, revoked when the member was archived),
	// skipping retired doors, grants past their own expiry and doors it
	// already holds; then moves the member to pending_permission_assignment,
	// or to created if no door came back, and records who restored it.
	// Returns ErrNotFound, or ErrMemberNotArchived.
	RestoreMember(ctx context.Context, uuid, restoredByUUID string) (RestoreResult, error)

	// UpdateMemberPolicy updates the policy fields of a member: expires_at and
	// inactivity_limit_days. Pass nil to clear a field. Returns ErrNotFound if
	// the member does not exist.
	UpdateMemberPolicy(ctx context.Context, uuid string, expiresAt *time.Time, inactivityLimitDays *int) error
}
