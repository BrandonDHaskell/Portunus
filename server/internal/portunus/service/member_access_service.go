package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

var (
	ErrMemberNotFound              = errors.New("member not found")
	ErrMemberUUIDRequired          = errors.New("member_uuid is required")
	ErrCredentialHashRequired      = errors.New("credential_hash is required")
	ErrDuplicateCredentialActive   = errors.New("credential already assigned to an active member")
	ErrDuplicateCredentialPending  = errors.New("credential already assigned to a member that has not scanned yet")
	ErrDuplicateCredentialInactive = errors.New("credential already assigned to an inactive or archived member: reactivate or restore that member instead")
	ErrInvalidLabel                = fmt.Errorf("label must be at most %d characters with no control characters", MaxMemberLabelLen)
	ErrMemberNotInactive           = errors.New("only an inactive member can be reactivated")
	ErrMemberNotArchived           = errors.New("only an archived member can be restored")
	ErrNewExpiryRequired           = errors.New("this member's expiry has passed: give a new expiry date, or no expiry")
	ErrExpiryInPast                = errors.New("the new expiry must be in the future")
	ErrExpiryConflict              = errors.New("give a new expiry date or no expiry, not both")
	ErrMemberNotPending            = errors.New("only a member waiting for its first scan (pending_permission_assignment) can be activated")
	ErrMemberNoActiveDoor          = errors.New("grant the member a door before activating it")
)

// MaxMemberLabelLen is the longest member label, in characters. Migration
// 0033 enforces the same limit.
const MaxMemberLabelLen = 100

// memberAuditReasons maps member errors to the reason recorded on a failed
// audit entry.
var memberAuditReasons = []auditReason{
	{ErrMemberUUIDRequired, "member_uuid_required"},
	{ErrMemberNotFound, "member_not_found"},
	{ErrCredentialHashRequired, "credential_required"},
	{ErrDuplicateCredentialActive, "duplicate_credential_active"},
	{ErrDuplicateCredentialPending, "duplicate_credential_pending"},
	{ErrDuplicateCredentialInactive, "duplicate_credential_inactive"},
	{ErrInvalidLabel, "invalid_label"},
	{ErrMemberNotInactive, "member_not_inactive"},
	{ErrMemberNotArchived, "member_not_archived"},
	{ErrNewExpiryRequired, "new_expiry_required"},
	{ErrExpiryInPast, "expiry_in_past"},
	{ErrExpiryConflict, "expiry_conflict"},
	{ErrMemberNotPending, "member_not_pending"},
	{ErrMemberNoActiveDoor, "member_no_active_door"},
}

// MemberAccessService manages member records. Every state change is written
// to the audit log with the acting admin, whichever transport invoked it.
type MemberAccessService struct {
	memberStore store.MemberAccessStore
	auditStore  store.AuditStore // nil disables auditing (tests only)
}

func NewMemberAccessService(ms store.MemberAccessStore, audit store.AuditStore) *MemberAccessService {
	return &MemberAccessService{memberStore: ms, auditStore: audit}
}

// audit records a member action and its outcome.
func (s *MemberAccessService) audit(ctx context.Context, actorUUID, action, memberUUID string, err error, details map[string]any) {
	result, reason := resultOf(err, memberAuditReasons...)
	if reason != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["reason"] = reason
	}
	writeAudit(ctx, s.auditStore, store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: "member",
		ResourceID:   strings.TrimSpace(memberUUID),
		Result:       result,
		Details:      auditDetails(details),
	})
}

func policyDetails(expiresAt *time.Time, inactivityLimitDays *int) map[string]any {
	d := map[string]any{"expires_at": nil, "inactivity_limit_days": nil}
	if expiresAt != nil {
		d["expires_at"] = expiresAt.UTC().Format(time.RFC3339)
	}
	if inactivityLimitDays != nil {
		d["inactivity_limit_days"] = *inactivityLimitDays
	}
	return d
}

// ProvisionMember creates a new member, in the created state, with a fresh
// v4 UUID. createdByUUID may be empty for system-initiated provisioning.
func (s *MemberAccessService) ProvisionMember(
	ctx context.Context,
	createdByUUID string,
	expiresAt *time.Time,
	inactivityLimitDays *int,
) (*store.MemberAccessRecord, error) {
	memberUUID := uuid.New().String()

	err := s.memberStore.CreateMember(ctx, memberUUID, createdByUUID, expiresAt, inactivityLimitDays)
	s.audit(ctx, createdByUUID, ActionMemberCreate, memberUUID, err, policyDetails(expiresAt, inactivityLimitDays))
	if err != nil {
		return nil, fmt.Errorf("create member: %w", err)
	}

	rec, err := s.memberStore.GetMember(ctx, memberUUID)
	if err != nil {
		return nil, fmt.Errorf("get member after provision: %w", err)
	}
	return rec, nil
}

// AttachCredential assigns a credential hash to a member. Returns a specific
// error indicating why a duplicate is rejected. The hash itself is never
// written to the audit log.
func (s *MemberAccessService) AttachCredential(ctx context.Context, memberUUID string, credentialHash []byte, actorUUID string) error {
	err := s.attachCredential(ctx, memberUUID, credentialHash)
	s.audit(ctx, actorUUID, ActionMemberCredentialAttach, memberUUID, err, nil)
	return err
}

func (s *MemberAccessService) attachCredential(ctx context.Context, memberUUID string, credentialHash []byte) error {
	memberUUID = strings.TrimSpace(memberUUID)
	if memberUUID == "" {
		return ErrMemberUUIDRequired
	}
	if len(credentialHash) == 0 {
		return ErrCredentialHashRequired
	}

	// Pre-check: distinguish the type of duplicate before hitting the UNIQUE
	// constraint so callers get an actionable error.
	if err := s.checkCredentialUniqueness(ctx, credentialHash); err != nil {
		return err
	}

	if err := s.memberStore.AttachCredential(ctx, memberUUID, credentialHash); err != nil {
		if errors.Is(err, store.ErrMemberCredentialConflict) {
			// Raced with another request between check and insert — still a conflict.
			return ErrDuplicateCredentialActive
		}
		if errors.Is(err, store.ErrNotFound) {
			return ErrMemberNotFound
		}
		return fmt.Errorf("attach credential: %w", err)
	}
	return nil
}

// checkCredentialUniqueness performs a diagnostic lookup and returns a
// typed error that distinguishes active / pending / inactive duplicates.
func (s *MemberAccessService) checkCredentialUniqueness(ctx context.Context, credentialHash []byte) error {
	existing, err := s.memberStore.GetMemberByCredential(ctx, credentialHash)
	if errors.Is(err, store.ErrNotFound) {
		return nil // hash not yet assigned — safe to proceed
	}
	if err != nil {
		return fmt.Errorf("credential uniqueness check: %w", err)
	}
	switch existing.State {
	case store.MemberStateCreated, store.MemberStatePendingPermission:
		return ErrDuplicateCredentialPending
	case store.MemberStateInactive, store.MemberStateArchived:
		return ErrDuplicateCredentialInactive
	default:
		return ErrDuplicateCredentialActive
	}
}

// Disable sets enabled = false on the member.
func (s *MemberAccessService) Disable(ctx context.Context, memberUUID, actorUUID string) error {
	err := s.setEnabled(ctx, memberUUID, false)
	s.audit(ctx, actorUUID, ActionMemberDisable, memberUUID, err, nil)
	return err
}

// Enable sets enabled = true on the member.
func (s *MemberAccessService) Enable(ctx context.Context, memberUUID, actorUUID string) error {
	err := s.setEnabled(ctx, memberUUID, true)
	s.audit(ctx, actorUUID, ActionMemberEnable, memberUUID, err, nil)
	return err
}

func (s *MemberAccessService) setEnabled(ctx context.Context, memberUUID string, enabled bool) error {
	if strings.TrimSpace(memberUUID) == "" {
		return ErrMemberUUIDRequired
	}
	if err := s.memberStore.SetEnabled(ctx, memberUUID, enabled); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrMemberNotFound
		}
		return fmt.Errorf("set member enabled=%v: %w", enabled, err)
	}
	return nil
}

// Archive transitions a member to archived status and, in the same
// transaction, revokes their active door grants, so no door lists an
// archived member as having access. With clearLabel it also clears the
// member's label: members are never deleted, so this is how their personal
// data leaves the system. It returns the doors whose grants were revoked.
//
// Archiving needs no door access permission of its own: an archived member
// is already denied at every door, so revoking the grants adds no power.
func (s *MemberAccessService) Archive(ctx context.Context, memberUUID, archivedByUUID string, clearLabel bool) ([]string, error) {
	doors, err := s.archive(ctx, memberUUID, archivedByUUID, clearLabel)
	s.audit(ctx, archivedByUUID, ActionMemberArchive, memberUUID, err,
		map[string]any{"label_cleared": clearLabel, "revoked_grants": len(doors)})
	// One entry per grant, against its door, so each door's History shows it.
	for _, door := range doors {
		writeAudit(ctx, s.auditStore, store.AuditEntry{
			ActorUUID:    archivedByUUID,
			Action:       ActionDoorAuthRevoked,
			ResourceType: "door_authorization",
			ResourceID:   door,
			Details:      auditDetails(map[string]any{"member_uuid": memberUUID, "door_id": door, "via": "member_archived"}),
		})
	}
	return doors, err
}

// SetLabel sets or, with "", clears a member's label. Surrounding space is
// trimmed. The audit entry records whether a label was set, never its text:
// the audit log is never pruned, so a name written there could not be
// cleared later.
func (s *MemberAccessService) SetLabel(ctx context.Context, actorUUID, memberUUID, label string) error {
	label = strings.TrimSpace(label)
	err := s.setLabel(ctx, memberUUID, label)
	s.audit(ctx, actorUUID, ActionMemberLabel, memberUUID, err, map[string]any{"label_set": label != ""})
	return err
}

func (s *MemberAccessService) setLabel(ctx context.Context, memberUUID, label string) error {
	if strings.TrimSpace(memberUUID) == "" {
		return ErrMemberUUIDRequired
	}
	if err := validateLabel(label); err != nil {
		return err
	}
	if err := s.memberStore.SetMemberLabel(ctx, memberUUID, label); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrMemberNotFound
		}
		return fmt.Errorf("set member label: %w", err)
	}
	return nil
}

func validateLabel(label string) error {
	if utf8.RuneCountInString(label) > MaxMemberLabelLen || !utf8.ValidString(label) {
		return ErrInvalidLabel
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return ErrInvalidLabel
		}
	}
	return nil
}

func (s *MemberAccessService) archive(ctx context.Context, memberUUID, archivedByUUID string, clearLabel bool) ([]string, error) {
	if strings.TrimSpace(memberUUID) == "" {
		return nil, ErrMemberUUIDRequired
	}
	doors, err := s.memberStore.ArchiveMember(ctx, memberUUID, archivedByUUID, clearLabel)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrMemberNotFound
		}
		return nil, fmt.Errorf("archive member: %w", err)
	}
	return doors, nil
}

// GetMember returns a member by UUID.
func (s *MemberAccessService) GetMember(ctx context.Context, memberUUID string) (*store.MemberAccessRecord, error) {
	rec, err := s.memberStore.GetMember(ctx, strings.TrimSpace(memberUUID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrMemberNotFound
	}
	return rec, err
}

// ListMembers returns all members ordered by created_at_ms DESC.
func (s *MemberAccessService) ListMembers(ctx context.Context) ([]store.MemberAccessRecord, error) {
	return s.memberStore.ListMembers(ctx)
}

// ListCreated returns the members waiting for a door, oldest first.
func (s *MemberAccessService) ListCreated(ctx context.Context) ([]store.MemberAccessRecord, error) {
	return s.memberStore.ListCreated(ctx)
}

// UpdateMemberPolicy updates expires_at and inactivity_limit_days. Pass nil
// to clear a field. Editing an archived member's policy is allowed but has no
// effect at the door: archived members are always denied.
func (s *MemberAccessService) UpdateMemberPolicy(ctx context.Context, memberUUID string, expiresAt *time.Time, inactivityLimitDays *int, actorUUID string) error {
	err := s.updateMemberPolicy(ctx, memberUUID, expiresAt, inactivityLimitDays)
	s.audit(ctx, actorUUID, ActionMemberPolicyUpdate, memberUUID, err, policyDetails(expiresAt, inactivityLimitDays))
	return err
}

func (s *MemberAccessService) updateMemberPolicy(ctx context.Context, memberUUID string, expiresAt *time.Time, inactivityLimitDays *int) error {
	if strings.TrimSpace(memberUUID) == "" {
		return ErrMemberUUIDRequired
	}
	if err := s.memberStore.UpdateMemberPolicy(ctx, memberUUID, expiresAt, inactivityLimitDays); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrMemberNotFound
		}
		return fmt.Errorf("update member policy: %w", err)
	}
	return nil
}

// Reactivate brings an inactive member back to pending_permission_assignment
// with the doors it kept while inactive, and restarts its inactivity clock. Its
// next successful scan makes it active.
//
// A member whose expiry has passed (always so after a hard expiry) needs a new
// decision: a future newExpiry, or noExpiry to clear it. After an inactivity
// lapse neither is needed, but either may be given. A disabled member stays
// disabled.
func (s *MemberAccessService) Reactivate(ctx context.Context, memberUUID, actorUUID string, newExpiry *time.Time, noExpiry bool) error {
	reason, err := s.reactivate(ctx, memberUUID, newExpiry, noExpiry)
	d := map[string]any{"inactive_reason": string(reason), "no_expiry": noExpiry, "expires_at": nil}
	if newExpiry != nil {
		d["expires_at"] = newExpiry.UTC().Format(time.RFC3339)
	}
	s.audit(ctx, actorUUID, ActionMemberReactivate, memberUUID, err, d)
	return err
}

func (s *MemberAccessService) reactivate(ctx context.Context, memberUUID string, newExpiry *time.Time, noExpiry bool) (store.InactiveReason, error) {
	memberUUID = strings.TrimSpace(memberUUID)
	if memberUUID == "" {
		return "", ErrMemberUUIDRequired
	}
	rec, err := s.memberStore.GetMember(ctx, memberUUID)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrMemberNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reactivate: load member: %w", err)
	}
	if rec.State != store.MemberStateInactive {
		return "", ErrMemberNotInactive
	}
	now := time.Now()
	switch {
	case newExpiry != nil && noExpiry:
		return rec.InactiveReason, ErrExpiryConflict
	case newExpiry != nil && !newExpiry.After(now):
		return rec.InactiveReason, ErrExpiryInPast
	case newExpiry == nil && !noExpiry && rec.ExpiresAt != nil && !rec.ExpiresAt.After(now):
		// Reactivating without a new date would make the member inactive
		// again at the next sweep; the expiry was an account's decision.
		return rec.InactiveReason, ErrNewExpiryRequired
	}
	if err := s.memberStore.ReactivateMember(ctx, memberUUID, newExpiry, newExpiry != nil || noExpiry); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			return rec.InactiveReason, ErrMemberNotFound
		case errors.Is(err, store.ErrMemberNotInactive):
			return rec.InactiveReason, ErrMemberNotInactive
		}
		return rec.InactiveReason, fmt.Errorf("reactivate: %w", err)
	}
	return rec.InactiveReason, nil
}

// Restore brings an archived member back with the doors its most recent
// archiving revoked, granted again as new rows; see store.RestoreResult for
// what is skipped and the state it lands in. Each door given back is also
// recorded as a door_auth.granted entry against that door.
func (s *MemberAccessService) Restore(ctx context.Context, memberUUID, actorUUID string) (store.RestoreResult, error) {
	res, err := s.restore(ctx, memberUUID, actorUUID)
	d := map[string]any{}
	if err == nil {
		skipped := make([]map[string]string, 0, len(res.Skipped))
		for _, sk := range res.Skipped {
			skipped = append(skipped, map[string]string{"door_id": sk.DoorID, "why": sk.Why})
		}
		d["state"], d["restored_doors"], d["skipped_doors"] = string(res.State), res.Restored, skipped
	}
	s.audit(ctx, actorUUID, ActionMemberRestore, memberUUID, err, d)
	for _, door := range res.Restored {
		writeAudit(ctx, s.auditStore, store.AuditEntry{
			ActorUUID:    actorUUID,
			Action:       ActionDoorAuthGranted,
			ResourceType: "door_authorization",
			ResourceID:   door,
			Result:       "success",
			Details:      auditDetails(map[string]any{"member_uuid": memberUUID, "door_id": door, "via": "restore"}),
		})
	}
	return res, err
}

func (s *MemberAccessService) restore(ctx context.Context, memberUUID, actorUUID string) (store.RestoreResult, error) {
	memberUUID = strings.TrimSpace(memberUUID)
	if memberUUID == "" {
		return store.RestoreResult{}, ErrMemberUUIDRequired
	}
	res, err := s.memberStore.RestoreMember(ctx, memberUUID, actorUUID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.RestoreResult{}, ErrMemberNotFound
	case errors.Is(err, store.ErrMemberNotArchived):
		return store.RestoreResult{}, ErrMemberNotArchived
	case err != nil:
		return store.RestoreResult{}, fmt.Errorf("restore: %w", err)
	}
	return res, nil
}

// Activate makes a pending_permission_assignment member that holds an active
// door grant active now, as its first successful scan would. An active member
// can sponsor at a PEU, so this is how an account brings in the first sponsor
// on a new database. Its inactivity clock starts again; a disabled member
// stays disabled.
func (s *MemberAccessService) Activate(ctx context.Context, memberUUID, actorUUID string) error {
	err := s.activate(ctx, memberUUID)
	s.audit(ctx, actorUUID, ActionMemberActivate, memberUUID, err, nil)
	return err
}

func (s *MemberAccessService) activate(ctx context.Context, memberUUID string) error {
	memberUUID = strings.TrimSpace(memberUUID)
	if memberUUID == "" {
		return ErrMemberUUIDRequired
	}
	err := s.memberStore.ActivateMember(ctx, memberUUID, time.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrMemberNotFound
	case errors.Is(err, store.ErrMemberNotPending):
		return ErrMemberNotPending
	case errors.Is(err, store.ErrMemberNoActiveDoor):
		return ErrMemberNoActiveDoor
	case err != nil:
		return fmt.Errorf("activate: %w", err)
	}
	return nil
}
