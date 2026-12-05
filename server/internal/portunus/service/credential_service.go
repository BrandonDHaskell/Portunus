package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

var (
	ErrCredentialNotFound          = errors.New("credential not found")
	ErrCredentialIDRequired        = errors.New("credential_id is required")
	ErrCredentialHashRequired      = errors.New("credential_hash is required")
	ErrDuplicateCredentialActive   = errors.New("credential already assigned to an active credential")
	ErrDuplicateCredentialPending  = errors.New("credential already assigned to a credential that has not scanned yet")
	ErrDuplicateCredentialInactive = errors.New("credential already assigned to an inactive or archived credential: reactivate or restore that credential instead")
	ErrCredentialNotInactive       = errors.New("only an inactive credential can be reactivated")
	ErrCredentialNotArchived       = errors.New("only an archived credential can be restored")
	ErrCredentialAlreadyArchived   = errors.New("the credential is already archived")
	ErrNewExpiryRequired           = errors.New("this credential's expiry has passed: give a new expiry date, or no expiry")
	ErrExpiryInPast                = errors.New("the new expiry must be in the future")
	ErrExpiryConflict              = errors.New("give a new expiry date or no expiry, not both")
	ErrCredentialNotPending        = errors.New("only a credential waiting for its first scan (pending_permission_assignment) can be activated")
	ErrCredentialNoActiveDoor      = errors.New("grant the credential a door before activating it")
)

// credentialAuditReasons maps credential errors to the reason recorded on a failed
// audit entry.
var credentialAuditReasons = []auditReason{
	{ErrCredentialIDRequired, "credential_id_required"},
	{ErrCredentialNotFound, "credential_not_found"},
	{ErrCredentialHashRequired, "credential_required"},
	{ErrDuplicateCredentialActive, "duplicate_credential_active"},
	{ErrDuplicateCredentialPending, "duplicate_credential_pending"},
	{ErrDuplicateCredentialInactive, "duplicate_credential_inactive"},
	{ErrCredentialNotInactive, "credential_not_inactive"},
	{ErrCredentialNotArchived, "credential_not_archived"},
	{ErrCredentialAlreadyArchived, "already_archived"},
	{ErrNewExpiryRequired, "new_expiry_required"},
	{ErrExpiryInPast, "expiry_in_past"},
	{ErrExpiryConflict, "expiry_conflict"},
	{ErrCredentialNotPending, "credential_not_pending"},
	{ErrCredentialNoActiveDoor, "credential_no_active_door"},
}

// CredentialService manages credential records. Every state change is written
// to the audit log with the acting admin, whichever transport invoked it.
type CredentialService struct {
	credentialStore store.CredentialStore
	auditStore      store.AuditStore // nil disables auditing (tests only)
	hashSecret      []byte
}

// NewCredentialService wires the credential service. hashSecret is the
// credential hash key, the same one AccessService and ProvisionService get:
// EnrollCard hashes a typed card UID with it, so the admin paths enroll
// exactly the hash a door looks up (hazard #1). Only tests that never call
// EnrollCard pass nil.
func NewCredentialService(ms store.CredentialStore, audit store.AuditStore, hashSecret []byte) *CredentialService {
	return &CredentialService{credentialStore: ms, auditStore: audit, hashSecret: hashSecret}
}

// ErrCardUIDFormat refuses a card UID that is not colon-separated hex.
var ErrCardUIDFormat = errors.New("card_uid must be colon-separated hex, e.g. 04:A3:2B:1C")

// EnrollCard enrolls the card a person typed or pasted, as the firmware
// formats it ("04:A3:2B:1C"). It is the only way an admin path turns a card
// UID into a stored hash: parsing and hashing live here, beside the decision's
// own, not in the HTTP layer (SRV-ARCH-02).
func (s *CredentialService) EnrollCard(
	ctx context.Context,
	createdByUUID, cardUID string,
	expiresAt *time.Time,
	inactivityLimitDays *int,
) (*store.CredentialRecord, error) {
	raw, err := ParseCardUID(cardUID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCardUIDFormat, err)
	}
	return s.Enroll(ctx, createdByUUID, HashCardUID(raw, s.hashSecret), expiresAt, inactivityLimitDays)
}

// entry is the audit entry for a credential action and its outcome.
func credentialEntry(actorUUID, action, credentialID string, err error, details map[string]any) store.AuditEntry {
	result, reason := resultOf(err, credentialAuditReasons...)
	if reason != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["reason"] = reason
	}
	return store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: "credential",
		ResourceID:   strings.TrimSpace(credentialID),
		Result:       result,
		Details:      auditDetails(details),
	}
}

// auditedCredential runs change and records action against the credential
// with it (see audited).
func (s *CredentialService) auditedCredential(ctx context.Context, actorUUID, action, credentialID string,
	change func(ctx context.Context) error, details func() map[string]any,
) error {
	return audited(ctx, s.auditStore, change, func(err error) []store.AuditEntry {
		var d map[string]any
		if details != nil {
			d = details()
		}
		return []store.AuditEntry{credentialEntry(actorUUID, action, credentialID, err, d)}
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

// Enroll creates a credential for a card, in the created state, with a fresh v4
// UUID. The card's hash is required: a credential never exists without its
// card. A card already in use is refused with an error that says which kind
// of credential holds it. The hash itself is never written to the audit log.
func (s *CredentialService) Enroll(
	ctx context.Context,
	createdByUUID string,
	credentialHash []byte,
	expiresAt *time.Time,
	inactivityLimitDays *int,
) (*store.CredentialRecord, error) {
	credentialID := uuid.New().String()
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		return s.enroll(ctx, credentialID, createdByUUID, credentialHash, expiresAt, inactivityLimitDays)
	}, func(err error) []store.AuditEntry {
		auditID := credentialID
		if err != nil {
			auditID = "" // no credential was created
		}
		return []store.AuditEntry{credentialEntry(createdByUUID, ActionCredentialCreate, auditID, err,
			policyDetails(expiresAt, inactivityLimitDays))}
	})
	if err != nil {
		return nil, err
	}
	rec, err := s.credentialStore.GetCredential(ctx, credentialID)
	if err != nil {
		return nil, fmt.Errorf("get credential after enroll: %w", err)
	}
	return rec, nil
}

func (s *CredentialService) enroll(ctx context.Context, credentialID, createdByUUID string, credentialHash []byte,
	expiresAt *time.Time, inactivityLimitDays *int,
) error {
	if len(credentialHash) == 0 {
		return ErrCredentialHashRequired
	}
	// Distinguish the kind of duplicate before the insert, so callers get an
	// actionable error.
	if err := s.checkCredentialUniqueness(ctx, credentialHash); err != nil {
		return err
	}
	err := s.credentialStore.CreateCredential(ctx, credentialID, createdByUUID, credentialHash, expiresAt, inactivityLimitDays)
	if errors.Is(err, store.ErrCredentialConflict) {
		// Raced with another enrollment between the check and the insert.
		return ErrDuplicateCredentialActive
	}
	if err != nil {
		return fmt.Errorf("create credential: %w", err)
	}
	return nil
}

// checkCredentialUniqueness performs a diagnostic lookup and returns a
// typed error that distinguishes active / pending / inactive duplicates.
func (s *CredentialService) checkCredentialUniqueness(ctx context.Context, credentialHash []byte) error {
	existing, err := s.credentialStore.GetCredentialByHash(ctx, credentialHash)
	if errors.Is(err, store.ErrNotFound) {
		return nil // hash not yet assigned — safe to proceed
	}
	if err != nil {
		return fmt.Errorf("credential uniqueness check: %w", err)
	}
	switch existing.State {
	case store.CredentialStateCreated, store.CredentialStatePendingPermission:
		return ErrDuplicateCredentialPending
	case store.CredentialStateInactive, store.CredentialStateArchived:
		return ErrDuplicateCredentialInactive
	default:
		return ErrDuplicateCredentialActive
	}
}

// Archive transitions a credential to archived status and, in the same
// transaction, revokes their active door grants, so no door lists an
// archived credential as having access. It returns the doors whose grants were
// revoked.
//
// Archiving needs no door access permission of its own: an archived credential
// is already denied at every door, so revoking the grants adds no power.
func (s *CredentialService) Archive(ctx context.Context, credentialID, archivedByUUID string) ([]string, error) {
	var doors []string
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		doors, err = s.archive(ctx, credentialID, archivedByUUID)
		return err
	}, func(err error) []store.AuditEntry {
		es := []store.AuditEntry{credentialEntry(archivedByUUID, ActionCredentialArchive, credentialID, err,
			map[string]any{"revoked_grants": len(doors)})}
		// One entry per grant, against its door, so each door's History shows it.
		for _, door := range doors {
			es = append(es, store.AuditEntry{
				ActorUUID:    archivedByUUID,
				Action:       ActionDoorGrantRevoked,
				ResourceType: "door_grant",
				ResourceID:   door,
				Details:      auditDetails(map[string]any{"credential_id": credentialID, "door_id": door, "via": "credential_archived"}),
			})
		}
		return es
	})
	if err != nil {
		return nil, err
	}
	return doors, nil
}

func (s *CredentialService) archive(ctx context.Context, credentialID, archivedByUUID string) ([]string, error) {
	if strings.TrimSpace(credentialID) == "" {
		return nil, ErrCredentialIDRequired
	}
	doors, err := s.credentialStore.ArchiveCredential(ctx, credentialID, archivedByUUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrCredentialNotFound
		}
		if errors.Is(err, store.ErrCredentialAlreadyArchived) {
			return nil, ErrCredentialAlreadyArchived
		}
		return nil, fmt.Errorf("archive credential: %w", err)
	}
	return doors, nil
}

// GetCredential returns a credential by UUID.
func (s *CredentialService) GetCredential(ctx context.Context, credentialID string) (*store.CredentialRecord, error) {
	rec, err := s.credentialStore.GetCredential(ctx, strings.TrimSpace(credentialID))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrCredentialNotFound
	}
	return rec, err
}

// ListCredentials returns all credentials ordered by created_at_ms DESC.
func (s *CredentialService) ListCredentials(ctx context.Context) ([]store.CredentialRecord, error) {
	return s.credentialStore.ListCredentials(ctx)
}

// ListCreated returns the credentials waiting for a door, oldest first.
func (s *CredentialService) ListCreated(ctx context.Context) ([]store.CredentialRecord, error) {
	return s.credentialStore.ListCreated(ctx)
}

// UpdateCredentialPolicy updates expires_at and inactivity_limit_days. Pass nil
// to clear a field. Editing an archived credential's policy is allowed but has no
// effect at the door: archived credentials are always denied.
func (s *CredentialService) UpdateCredentialPolicy(ctx context.Context, credentialID string, expiresAt *time.Time, inactivityLimitDays *int, actorUUID string) error {
	var previous *store.CredentialRecord
	return s.auditedCredential(ctx, actorUUID, ActionCredentialPolicyUpdate, credentialID, func(ctx context.Context) error {
		previous, _ = s.credentialStore.GetCredential(ctx, strings.TrimSpace(credentialID))
		return s.updateCredentialPolicy(ctx, credentialID, expiresAt, inactivityLimitDays)
	}, func() map[string]any {
		d := policyDetails(expiresAt, inactivityLimitDays)
		if previous != nil {
			p := policyDetails(previous.ExpiresAt, previous.InactivityLimitDays)
			d["previous_expires_at"], d["previous_inactivity_limit_days"] = p["expires_at"], p["inactivity_limit_days"]
		}
		return d
	})
}

func (s *CredentialService) updateCredentialPolicy(ctx context.Context, credentialID string, expiresAt *time.Time, inactivityLimitDays *int) error {
	if strings.TrimSpace(credentialID) == "" {
		return ErrCredentialIDRequired
	}
	if err := s.credentialStore.UpdateCredentialPolicy(ctx, credentialID, expiresAt, inactivityLimitDays); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrCredentialNotFound
		}
		return fmt.Errorf("update credential policy: %w", err)
	}
	return nil
}

// Reactivate brings an inactive credential back to pending_permission_assignment
// with the doors it kept while inactive, and restarts its inactivity clock. Its
// next successful scan makes it active.
//
// A credential whose expiry has passed (always so after a hard expiry) needs a new
// decision: a future newExpiry, or noExpiry to clear it. After an inactivity
// lapse neither is needed, but either may be given. A disabled credential stays
// disabled.
func (s *CredentialService) Reactivate(ctx context.Context, credentialID, actorUUID string, newExpiry *time.Time, noExpiry bool) error {
	var reason store.InactiveReason
	return s.auditedCredential(ctx, actorUUID, ActionCredentialReactivate, credentialID, func(ctx context.Context) error {
		var err error
		reason, err = s.reactivate(ctx, credentialID, newExpiry, noExpiry)
		return err
	}, func() map[string]any {
		d := map[string]any{"inactive_reason": string(reason), "no_expiry": noExpiry, "expires_at": nil}
		if newExpiry != nil {
			d["expires_at"] = newExpiry.UTC().Format(time.RFC3339)
		}
		return d
	})
}

func (s *CredentialService) reactivate(ctx context.Context, credentialID string, newExpiry *time.Time, noExpiry bool) (store.InactiveReason, error) {
	credentialID = strings.TrimSpace(credentialID)
	if credentialID == "" {
		return "", ErrCredentialIDRequired
	}
	rec, err := s.credentialStore.GetCredential(ctx, credentialID)
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrCredentialNotFound
	}
	if err != nil {
		return "", fmt.Errorf("reactivate: load credential: %w", err)
	}
	if rec.State != store.CredentialStateInactive {
		return "", ErrCredentialNotInactive
	}
	now := time.Now()
	switch {
	case newExpiry != nil && noExpiry:
		return rec.InactiveReason, ErrExpiryConflict
	case newExpiry != nil && !newExpiry.After(now):
		return rec.InactiveReason, ErrExpiryInPast
	case newExpiry == nil && !noExpiry && rec.ExpiresAt != nil && !rec.ExpiresAt.After(now):
		// Reactivating without a new date would make the credential inactive
		// again at the next sweep; the expiry was an account's decision.
		return rec.InactiveReason, ErrNewExpiryRequired
	}
	if err := s.credentialStore.ReactivateCredential(ctx, credentialID, newExpiry, newExpiry != nil || noExpiry); err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			return rec.InactiveReason, ErrCredentialNotFound
		case errors.Is(err, store.ErrCredentialNotInactive):
			return rec.InactiveReason, ErrCredentialNotInactive
		}
		return rec.InactiveReason, fmt.Errorf("reactivate: %w", err)
	}
	return rec.InactiveReason, nil
}

// Restore brings an archived credential back with the doors its most recent
// archiving revoked, granted again as new rows; see store.RestoreResult for
// what is skipped and the state it lands in. Each door given back is also
// recorded as a door_grant.granted entry against that door.
func (s *CredentialService) Restore(ctx context.Context, credentialID, actorUUID string) (store.RestoreResult, error) {
	var res store.RestoreResult
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		res, err = s.restore(ctx, credentialID, actorUUID)
		return err
	}, func(err error) []store.AuditEntry {
		d := map[string]any{}
		if err == nil {
			skipped := make([]map[string]string, 0, len(res.Skipped))
			for _, sk := range res.Skipped {
				skipped = append(skipped, map[string]string{"door_id": sk.DoorID, "why": sk.Why})
			}
			d["state"], d["restored_doors"], d["skipped_doors"] = string(res.State), res.Restored, skipped
		}
		es := []store.AuditEntry{credentialEntry(actorUUID, ActionCredentialRestore, credentialID, err, d)}
		if err != nil {
			return es
		}
		for _, door := range res.Restored {
			es = append(es, store.AuditEntry{
				ActorUUID:    actorUUID,
				Action:       ActionDoorGrantGranted,
				ResourceType: "door_grant",
				ResourceID:   door,
				Details:      auditDetails(map[string]any{"credential_id": credentialID, "door_id": door, "via": "restore"}),
			})
		}
		return es
	})
	if err != nil {
		return store.RestoreResult{}, err
	}
	return res, nil
}

func (s *CredentialService) restore(ctx context.Context, credentialID, actorUUID string) (store.RestoreResult, error) {
	credentialID = strings.TrimSpace(credentialID)
	if credentialID == "" {
		return store.RestoreResult{}, ErrCredentialIDRequired
	}
	res, err := s.credentialStore.RestoreCredential(ctx, credentialID, actorUUID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.RestoreResult{}, ErrCredentialNotFound
	case errors.Is(err, store.ErrCredentialNotArchived):
		return store.RestoreResult{}, ErrCredentialNotArchived
	case err != nil:
		return store.RestoreResult{}, fmt.Errorf("restore: %w", err)
	}
	return res, nil
}

// Activate makes a pending_permission_assignment credential that holds an active
// door grant active now, as its first successful scan would. An active credential
// can sponsor at a PEU, so this is how an account brings in the first sponsor
// on a new database. Its inactivity clock starts again; a disabled credential
// stays disabled.
func (s *CredentialService) Activate(ctx context.Context, credentialID, actorUUID string) error {
	return s.auditedCredential(ctx, actorUUID, ActionCredentialActivate, credentialID, func(ctx context.Context) error {
		return s.activate(ctx, credentialID)
	}, nil)
}

func (s *CredentialService) activate(ctx context.Context, credentialID string) error {
	credentialID = strings.TrimSpace(credentialID)
	if credentialID == "" {
		return ErrCredentialIDRequired
	}
	err := s.credentialStore.ActivateCredential(ctx, credentialID, time.Now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ErrCredentialNotFound
	case errors.Is(err, store.ErrCredentialNotPending):
		return ErrCredentialNotPending
	case errors.Is(err, store.ErrCredentialNoActiveDoor):
		return ErrCredentialNoActiveDoor
	case err != nil:
		return fmt.Errorf("activate: %w", err)
	}
	return nil
}
