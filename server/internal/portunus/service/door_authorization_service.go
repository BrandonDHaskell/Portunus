package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

var (
	ErrAuthorizationNotFound      = errors.New("authorization not found")
	ErrAuthorizationAlreadyExists = errors.New("authorization already exists for this member and door")
	// ErrGrantOutOfScope is returned when the actor lacks the grant or revoke
	// permission. The routes check it first; this is the service's own guard.
	ErrGrantOutOfScope = errors.New("grant out of scope")
	// ErrMemberInactive and ErrMemberArchived are returned when granting a door
	// to a member that must be reactivated or restored first.
	ErrMemberInactive = errors.New("member is inactive; reactivate it before granting doors")
	ErrMemberArchived = errors.New("member is archived; restore it before granting doors")
)

// GrantActor carries the acting account's identity and permissions into
// GrantAuthorization / RevokeAuthorization.
type GrantActor struct {
	AdminUUID string
	Perms     map[string]struct{} // resolved session permissions
}

type DoorAuthorizationService struct {
	authStore   store.DoorAuthorizationStore
	memberStore store.MemberAccessStore
	auditStore  store.AuditStore // may be nil; writes are best-effort
}

func NewDoorAuthorizationService(
	as store.DoorAuthorizationStore,
	ms store.MemberAccessStore,
	audit store.AuditStore,
) *DoorAuthorizationService {
	return &DoorAuthorizationService{authStore: as, memberStore: ms, auditStore: audit}
}

// GrantAuthorization creates a new active door authorization.
// actor.AdminUUID is recorded as granted_by_uuid.
func (s *DoorAuthorizationService) GrantAuthorization(
	ctx context.Context,
	actor GrantActor,
	memberUUID, doorID string,
	expiresAt *time.Time,
) error {
	memberUUID = strings.TrimSpace(memberUUID)
	doorID = strings.TrimSpace(doorID)
	if memberUUID == "" {
		return ErrMemberUUIDRequired
	}
	if doorID == "" {
		return ErrDoorIDRequired
	}

	if _, ok := actor.Perms[permissions.DoorAuthGrant]; !ok {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthGranted, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"no_grant_permission","member_uuid":%q}`, memberUUID))
		return ErrGrantOutOfScope
	}

	// Only a door in service can be granted; a retired door is permanent.
	if retired, err := s.authStore.DoorRetired(ctx, doorID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrDoorNotFound
		}
		return fmt.Errorf("grant authorization: load door: %w", err)
	} else if retired {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthGranted, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"door_retired","member_uuid":%q}`, memberUUID))
		return ErrDoorRetired
	}

	// An inactive member is reactivated, and an archived one restored, before
	// it gets doors: a grant never brings a member back on its own.
	target, err := s.memberStore.GetMember(ctx, memberUUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrMemberNotFound
		}
		return fmt.Errorf("grant authorization: load member: %w", err)
	}
	switch target.State {
	case store.MemberStateInactive, store.MemberStateArchived:
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthGranted, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"member_%s","member_uuid":%q}`, target.State, memberUUID))
		if target.State == store.MemberStateArchived {
			return ErrMemberArchived
		}
		return ErrMemberInactive
	}

	promoted, err := s.authStore.GrantAuthorization(ctx, memberUUID, doorID, actor.AdminUUID, expiresAt)
	if err != nil {
		if errors.Is(err, store.ErrAuthorizationAlreadyExists) {
			return ErrAuthorizationAlreadyExists
		}
		return fmt.Errorf("grant authorization: %w", err)
	}
	if promoted {
		recordMemberState(ctx, s.auditStore, actor.AdminUUID, memberUUID,
			store.MemberStateCreated, store.MemberStatePendingPermission, stateWhyDoorGranted)
	}

	details := fmt.Sprintf(`{"member_uuid":%q,"door_id":%q}`, memberUUID, doorID)
	s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthGranted, "door_authorization",
		doorID, "success", details)
	return nil
}

// RevokeAuthorization soft-deletes an active authorization.
func (s *DoorAuthorizationService) RevokeAuthorization(ctx context.Context, actor GrantActor, memberUUID, doorID string) error {
	memberUUID = strings.TrimSpace(memberUUID)
	doorID = strings.TrimSpace(doorID)
	if memberUUID == "" {
		return ErrMemberUUIDRequired
	}
	if doorID == "" {
		return ErrDoorIDRequired
	}

	if _, ok := actor.Perms[permissions.DoorAuthRevoke]; !ok {
		s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthRevoked, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"no_revoke_permission","member_uuid":%q}`, memberUUID))
		return ErrGrantOutOfScope
	}

	demoted, err := s.authStore.RevokeAuthorization(ctx, memberUUID, doorID, actor.AdminUUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrAuthorizationNotFound
		}
		return fmt.Errorf("revoke authorization: %w", err)
	}
	s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthRevoked, "door_authorization",
		doorID, "success",
		fmt.Sprintf(`{"member_uuid":%q,"door_id":%q}`, memberUUID, doorID))
	if demoted {
		recordMemberState(ctx, s.auditStore, actor.AdminUUID, memberUUID,
			store.MemberStatePendingPermission, store.MemberStateCreated, stateWhyLastDoorRevoked)
	}
	return nil
}

// ListByMember returns all authorization records for a member.
func (s *DoorAuthorizationService) ListByMember(ctx context.Context, memberUUID string) ([]store.DoorAuthorizationRecord, error) {
	recs, err := s.authStore.ListByMember(ctx, strings.TrimSpace(memberUUID))
	if err != nil {
		return nil, fmt.Errorf("list authorizations by member: %w", err)
	}
	return recs, nil
}

// ListByDoor returns all authorization records for a door.
func (s *DoorAuthorizationService) ListByDoor(ctx context.Context, doorID string) ([]store.DoorAuthorizationRecord, error) {
	recs, err := s.authStore.ListByDoor(ctx, strings.TrimSpace(doorID))
	if err != nil {
		return nil, fmt.Errorf("list authorizations by door: %w", err)
	}
	return recs, nil
}

// ── audit helper ──────────────────────────────────────────────────────────────

func (s *DoorAuthorizationService) recordAudit(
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
