package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

var (
	ErrAuthorizationNotFound      = errors.New("authorization not found")
	ErrAuthorizationAlreadyExists = errors.New("authorization already exists for this credential and door")
	// ErrGrantOutOfScope is returned when the actor lacks the grant or revoke
	// permission. The routes check it first; this is the service's own guard.
	ErrGrantOutOfScope = errors.New("grant out of scope")
	// ErrCredentialInactive and ErrCredentialArchived are returned when granting a door
	// to a credential that must be reactivated or restored first.
	ErrCredentialInactive = errors.New("credential is inactive; reactivate it before granting doors")
	// ErrInvalidSchedule wraps schedule.ErrInvalid for a start or duration
	// out of range.
	ErrInvalidSchedule    = schedule.ErrInvalid
	ErrCredentialArchived = errors.New("credential is archived; restore it before granting doors")
)

// GrantActor carries the acting account's identity and permissions into
// GrantAuthorization / RevokeAuthorization.
type GrantActor struct {
	AdminUUID string
	Perms     map[string]struct{} // resolved session permissions
}

type DoorGrantService struct {
	authStore       store.DoorGrantStore
	credentialStore store.CredentialStore
	auditStore      store.AuditStore // may be nil; writes are best-effort
}

func NewDoorGrantService(
	as store.DoorGrantStore,
	ms store.CredentialStore,
	audit store.AuditStore,
) *DoorGrantService {
	return &DoorGrantService{authStore: as, credentialStore: ms, auditStore: audit}
}

// GrantAuthorization creates a new active door authorization.
// actor.AdminUUID is recorded as granted_by_uuid.
func (s *DoorGrantService) GrantAuthorization(
	ctx context.Context,
	actor GrantActor,
	credentialID, doorID string,
	expiresAt *time.Time,
	sched schedule.Schedule,
) error {
	credentialID = strings.TrimSpace(credentialID)
	doorID = strings.TrimSpace(doorID)
	if credentialID == "" {
		return ErrCredentialIDRequired
	}
	if doorID == "" {
		return ErrDoorIDRequired
	}

	if err := sched.Validate(); err != nil {
		return err
	}

	if _, ok := actor.Perms[permissions.DoorGrantGrant]; !ok {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantGranted, "door_grant",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"no_grant_permission","credential_id":%q}`, credentialID))
		return ErrGrantOutOfScope
	}

	// Only a door in service can be granted; a retired door is permanent.
	if retired, err := s.authStore.DoorRetired(ctx, doorID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrDoorNotFound
		}
		return fmt.Errorf("grant authorization: load door: %w", err)
	} else if retired {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantGranted, "door_grant",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"door_retired","credential_id":%q}`, credentialID))
		return ErrDoorRetired
	}

	// An inactive credential is reactivated, and an archived one restored, before
	// it gets doors: a grant never brings a credential back on its own.
	target, err := s.credentialStore.GetCredential(ctx, credentialID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrCredentialNotFound
		}
		return fmt.Errorf("grant authorization: load credential: %w", err)
	}
	switch target.State {
	case store.CredentialStateInactive, store.CredentialStateArchived:
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantGranted, "door_grant",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"credential_%s","credential_id":%q}`, target.State, credentialID))
		if target.State == store.CredentialStateArchived {
			return ErrCredentialArchived
		}
		return ErrCredentialInactive
	}

	promoted, err := s.authStore.GrantAuthorization(ctx, credentialID, doorID, actor.AdminUUID, expiresAt, sched)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAuthorizationAlreadyExists):
			return ErrAuthorizationAlreadyExists
		case errors.Is(err, store.ErrDoorRetired):
			return ErrDoorRetired
		case errors.Is(err, store.ErrGrantCredentialInactive):
			return ErrCredentialInactive
		case errors.Is(err, store.ErrGrantCredentialArchived):
			return ErrCredentialArchived
		case errors.Is(err, store.ErrNotFound):
			return ErrCredentialNotFound
		}
		return fmt.Errorf("grant authorization: %w", err)
	}
	if promoted {
		recordCredentialState(ctx, s.auditStore, actor.AdminUUID, credentialID,
			store.CredentialStateCreated, store.CredentialStatePendingPermission, stateWhyDoorGranted)
	}

	details := auditDetails(map[string]any{"credential_id": credentialID, "door_id": doorID, "schedule": sched.String()})
	s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantGranted, "door_grant",
		doorID, "success", details)
	return nil
}

// ActiveGrant returns the active grant of credentialID at doorID, or
// ErrAuthorizationNotFound.
func (s *DoorGrantService) ActiveGrant(ctx context.Context, credentialID, doorID string) (*store.DoorGrantRecord, error) {
	rec, err := s.authStore.GetAuthorization(ctx, strings.TrimSpace(credentialID), strings.TrimSpace(doorID))
	if errors.Is(err, store.ErrNotFound) || (err == nil && rec.RevokedAt != nil) {
		return nil, ErrAuthorizationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load grant: %w", err)
	}
	return rec, nil
}

// SetSchedule replaces the schedule on the active grant of credentialID
// at doorID. It needs the grant permission: a schedule decides when the
// grant opens the door. The audit entry records the old and new schedule.
func (s *DoorGrantService) SetSchedule(ctx context.Context, actor GrantActor, credentialID, doorID string, sched schedule.Schedule) error {
	credentialID = strings.TrimSpace(credentialID)
	doorID = strings.TrimSpace(doorID)
	if credentialID == "" {
		return ErrCredentialIDRequired
	}
	if doorID == "" {
		return ErrDoorIDRequired
	}
	if _, ok := actor.Perms[permissions.DoorGrantGrant]; !ok {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantScheduleSet, "door_grant", doorID, "failure",
			auditDetails(map[string]any{"reason": "no_grant_permission", "credential_id": credentialID}))
		return ErrGrantOutOfScope
	}
	if err := sched.Validate(); err != nil {
		return err
	}
	old, err := s.authStore.GetAuthorization(ctx, credentialID, doorID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && old.RevokedAt != nil) {
		return ErrAuthorizationNotFound
	}
	if err != nil {
		return fmt.Errorf("set schedule: load grant: %w", err)
	}
	if err := s.authStore.SetGrantSchedule(ctx, credentialID, doorID, sched); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrAuthorizationNotFound
		}
		return fmt.Errorf("set schedule: %w", err)
	}
	s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantScheduleSet, "door_grant", doorID, "success",
		auditDetails(map[string]any{
			"credential_id": credentialID, "door_id": doorID,
			"schedule": sched.String(), "previous_schedule": old.Schedule.String(),
		}))
	return nil
}

// RevokeAuthorization soft-deletes an active authorization.
func (s *DoorGrantService) RevokeAuthorization(ctx context.Context, actor GrantActor, credentialID, doorID string) error {
	credentialID = strings.TrimSpace(credentialID)
	doorID = strings.TrimSpace(doorID)
	if credentialID == "" {
		return ErrCredentialIDRequired
	}
	if doorID == "" {
		return ErrDoorIDRequired
	}

	if _, ok := actor.Perms[permissions.DoorGrantRevoke]; !ok {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantRevoked, "door_grant",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"no_revoke_permission","credential_id":%q}`, credentialID))
		return ErrGrantOutOfScope
	}

	demoted, err := s.authStore.RevokeAuthorization(ctx, credentialID, doorID, actor.AdminUUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrAuthorizationNotFound
		}
		return fmt.Errorf("revoke authorization: %w", err)
	}
	s.recordAudit(ctx, actor.AdminUUID, ActionDoorGrantRevoked, "door_grant",
		doorID, "success",
		fmt.Sprintf(`{"credential_id":%q,"door_id":%q}`, credentialID, doorID))
	if demoted {
		recordCredentialState(ctx, s.auditStore, actor.AdminUUID, credentialID,
			store.CredentialStatePendingPermission, store.CredentialStateCreated, stateWhyLastDoorRevoked)
	}
	return nil
}

// ListByCredential returns all authorization records for a credential.
func (s *DoorGrantService) ListByCredential(ctx context.Context, credentialID string) ([]store.DoorGrantRecord, error) {
	recs, err := s.authStore.ListByCredential(ctx, strings.TrimSpace(credentialID))
	if err != nil {
		return nil, fmt.Errorf("list authorizations by credential: %w", err)
	}
	return recs, nil
}

// ListByDoor returns all authorization records for a door.
func (s *DoorGrantService) ListByDoor(ctx context.Context, doorID string) ([]store.DoorGrantRecord, error) {
	recs, err := s.authStore.ListByDoor(ctx, strings.TrimSpace(doorID))
	if err != nil {
		return nil, fmt.Errorf("list authorizations by door: %w", err)
	}
	return recs, nil
}

// ── audit helper ──────────────────────────────────────────────────────────────

func (s *DoorGrantService) recordAudit(
	ctx context.Context,
	actorUUID, action, resourceType, resourceID, result, details string,
) {
	writeAudit(ctx, s.auditStore, store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Result:       result,
		Details:      details,
	})
}
