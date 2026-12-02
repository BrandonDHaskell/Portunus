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
	// ErrGrantOutOfScope is returned when the actor holds only grant_held/revoke_held
	// but their linked member does not currently hold access to the target door.
	// The specific reason is recorded in the audit log; the error itself is
	// intentionally uninformative so UI messages stay uninformative to the caller.
	ErrGrantOutOfScope = errors.New("grant out of scope")
	// ErrMemberInactive and ErrMemberArchived are returned when granting a door
	// to a member that must be reactivated or restored first.
	ErrMemberInactive = errors.New("member is inactive; reactivate it before granting doors")
	ErrMemberArchived = errors.New("member is archived; restore it before granting doors")
)

// GrantActor carries the acting admin's identity and permissions for scope
// evaluation inside GrantAuthorization / RevokeAuthorization.
type GrantActor struct {
	AdminUUID  string
	MemberUUID string              // admin_users.member_uuid; empty if unlinked
	Perms      map[string]struct{} // resolved session permissions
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
// actor.AdminUUID is recorded as granted_by_uuid; it may be empty for
// automated/system grants (pass a GrantActor with _any semantics explicitly).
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

	_, hasAny := actor.Perms[permissions.DoorAuthGrantAny]
	_, hasHeld := actor.Perms[permissions.DoorAuthGrantHeld]

	var qualifyingID int64

	switch {
	case hasAny:
		// unscoped — proceed
	case hasHeld:
		// scoped — actor's linked member must hold the door
		id, err := s.checkHeldScope(ctx, actor, doorID, ActionDoorAuthGranted)
		if err != nil {
			return err
		}
		qualifyingID = id
	default:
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
	if qualifyingID != 0 {
		details = fmt.Sprintf(`{"member_uuid":%q,"door_id":%q,"qualifying_authorization_id":%d}`,
			memberUUID, doorID, qualifyingID)
	}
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

	_, hasAny := actor.Perms[permissions.DoorAuthRevokeAny]
	_, hasHeld := actor.Perms[permissions.DoorAuthRevokeHeld]

	if !hasAny {
		if !hasHeld {
			s.recordAudit(ctx, actor.AdminUUID, ActionDoorAuthRevoked, "door_authorization",
				doorID, "failure",
				fmt.Sprintf(`{"reason":"no_revoke_permission","member_uuid":%q}`, memberUUID))
			return ErrGrantOutOfScope
		}
		if _, err := s.checkHeldScope(ctx, actor, doorID, ActionDoorAuthRevoked); err != nil {
			return err
		}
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

// ── scope check ───────────────────────────────────────────────────────────────

// checkHeldScope validates that the actor's linked member is active, enabled,
// and holds a non-revoked non-expired authorization on doorID. Returns the
// qualifying authorization_id on success. On any failure it writes an audit
// entry and returns ErrGrantOutOfScope.
func (s *DoorAuthorizationService) checkHeldScope(
	ctx context.Context,
	actor GrantActor,
	doorID, auditAction string,
) (int64, error) {

	if actor.MemberUUID == "" {
		s.recordAudit(ctx, actor.AdminUUID, auditAction, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"actor_not_linked","door_id":%q}`, doorID))
		return 0, ErrGrantOutOfScope
	}

	linked, err := s.memberStore.GetMember(ctx, actor.MemberUUID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.recordAudit(ctx, actor.AdminUUID, auditAction, "door_authorization",
				doorID, "failure",
				fmt.Sprintf(`{"reason":"actor_member_not_found","actor_member_uuid":%q,"door_id":%q}`,
					actor.MemberUUID, doorID))
			return 0, ErrGrantOutOfScope
		}
		return 0, fmt.Errorf("scope check: load actor member: %w", err)
	}
	if !linked.State.CanOpenDoors() || !linked.Enabled {
		s.recordAudit(ctx, actor.AdminUUID, auditAction, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"actor_member_inactive","actor_member_uuid":%q,"door_id":%q}`,
				actor.MemberUUID, doorID))
		return 0, ErrGrantOutOfScope
	}

	authID, ok, err := s.authStore.HasActiveAuthorization(ctx, actor.MemberUUID, doorID)
	if err != nil {
		return 0, fmt.Errorf("scope check: %w", err)
	}
	if !ok {
		s.recordAudit(ctx, actor.AdminUUID, auditAction, "door_authorization",
			doorID, "failure",
			fmt.Sprintf(`{"reason":"actor_lacks_door_access","actor_member_uuid":%q,"door_id":%q}`,
				actor.MemberUUID, doorID))
		return 0, ErrGrantOutOfScope
	}
	return authID, nil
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
