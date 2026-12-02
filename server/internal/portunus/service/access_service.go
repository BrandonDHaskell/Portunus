package service

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// AuditHealthSnapshot is a point-in-time view of audit write health.
// ConsecutiveFailures resets to zero on every successful write.
type AuditHealthSnapshot struct {
	ConsecutiveFailures int64      `json:"consecutive_failures"`
	TotalFailures       int64      `json:"total_failures"`
	LastFailure         *time.Time `json:"last_failure,omitempty"`
	LastSuccess         *time.Time `json:"last_success,omitempty"`
}

type auditState struct {
	mu                  sync.Mutex
	consecutiveFailures int64
	totalFailures       int64
	lastFailure         time.Time
	lastSuccess         time.Time
}

var (
	ErrInvalidCredentialID = errors.New("credential_id is required")
)

type AccessPolicy struct {
	// AllowAll grants access to any credential (dev/testing only).
	AllowAll bool
}

type AccessService struct {
	registry             *DeviceRegistry
	policy               AccessPolicy
	eventStore           store.AccessEventStore
	memberAccessStore    store.MemberAccessStore
	doorAuthStore        store.DoorAuthorizationStore
	credentialHashSecret []byte
	logger               *log.Logger
	audit                auditState
	auditStore           store.AuditStore // member state changes; nil skips them
}

func NewAccessService(reg *DeviceRegistry, policy AccessPolicy, es store.AccessEventStore) *AccessService {
	return &AccessService{registry: reg, policy: policy, eventStore: es}
}

// SetLogger attaches a logger for audit failure warnings. When nil (the default),
// audit failures are tracked in memory but not logged.
func (s *AccessService) SetLogger(l *log.Logger) { s.logger = l }

// SetAuditStore attaches the admin audit log, where a member's first scan
// making it active is recorded. Optional: nil skips those entries, never a
// decision.
func (s *AccessService) SetAuditStore(as store.AuditStore) { s.auditStore = as }

// recordGrantedAccess records a granted scan for the inactivity policy and,
// on a member's first scan since it got its doors, its move to active. It runs
// after the decision and cannot change it: failures are only logged.
func (s *AccessService) recordGrantedAccess(ctx context.Context, memberUUID string, now time.Time) {
	activated, err := s.memberAccessStore.RecordGrantedAccess(ctx, memberUUID, now)
	if err != nil {
		if s.logger != nil {
			s.logger.Printf("WARN record granted access for member %s: %v", memberUUID, err)
		}
		return
	}
	if activated {
		recordMemberState(ctx, s.auditStore, "", memberUUID,
			store.MemberStatePendingPermission, store.MemberStateActive, stateWhyFirstScan)
	}
}

// AuditHealth returns a point-in-time snapshot of audit write health.
// ConsecutiveFailures resets to zero on any successful write.
func (s *AccessService) AuditHealth() AuditHealthSnapshot {
	s.audit.mu.Lock()
	defer s.audit.mu.Unlock()
	snap := AuditHealthSnapshot{
		ConsecutiveFailures: s.audit.consecutiveFailures,
		TotalFailures:       s.audit.totalFailures,
	}
	if !s.audit.lastFailure.IsZero() {
		t := s.audit.lastFailure
		snap.LastFailure = &t
	}
	if !s.audit.lastSuccess.IsZero() {
		t := s.audit.lastSuccess
		snap.LastSuccess = &t
	}
	return snap
}

// SetMemberAccessStore wires the member_access store required for access decisions.
// Must be called (along with SetDoorAuthStore) before calling Validate.
func (s *AccessService) SetMemberAccessStore(ms store.MemberAccessStore) {
	s.memberAccessStore = ms
}

// SetDoorAuthStore wires the door authorization store: which door a module
// opens, and which members may open that door.
func (s *AccessService) SetDoorAuthStore(das store.DoorAuthorizationStore) {
	s.doorAuthStore = das
}

// SetCredentialHashSecret sets the HMAC key used to hash credential IDs. Must
// match the key used at registration time. Call after NewAccessService, before serving traffic.
func (s *AccessService) SetCredentialHashSecret(secret []byte) {
	s.credentialHashSecret = secret
}

// Validate returns an error if the service is not fully wired for production use.
// Call this after all Set* calls and before serving traffic; treat a non-nil return
// as a fatal configuration error.  AllowAll bypasses the check (dev/test only).
func (s *AccessService) Validate() error {
	if s.policy.AllowAll {
		return nil
	}
	if s.memberAccessStore == nil {
		return errors.New("access service: SetMemberAccessStore was not called")
	}
	if s.doorAuthStore == nil {
		return errors.New("access service: SetDoorAuthStore was not called")
	}
	return nil
}

func (s *AccessService) Decide(ctx context.Context, req types.AccessRequest) (types.AccessResponse, error) {
	now := time.Now().UTC()

	moduleID := strings.TrimSpace(req.ModuleID)
	credentialID := strings.TrimSpace(req.CredentialID)

	if moduleID == "" {
		return types.AccessResponse{}, ErrInvalidModuleID
	}
	if credentialID == "" {
		return types.AccessResponse{}, ErrInvalidCredentialID
	}

	known, err := s.registry.IsKnown(ctx, moduleID)
	if err != nil {
		s.recordEvent(ctx, req, false, ReasonModuleLookupError, "", now)
		return types.AccessResponse{}, err
	}
	_ = s.registry.NoteSeen(ctx, moduleID, known)

	if !known {
		resp := types.AccessResponse{
			OK:         false,
			Known:      false,
			Granted:    false,
			Reason:     ReasonUnknownModule,
			ModuleID:   moduleID,
			ServerTime: now.Format(time.RFC3339Nano),
		}

		s.recordEvent(ctx, req, false, ReasonUnknownModule, "", now)

		return resp, nil
	}

	// Decision logic
	granted := false
	reason := ReasonDenied //nolint:ineffassign // defensive: every branch below sets reason or returns, but one added later must still read as a deny
	var memberUUID string  // the matched member, granted or denied; "" if none

	if s.policy.AllowAll {
		granted = true
		reason = ReasonAllowAll
	} else if s.memberAccessStore != nil && s.doorAuthStore != nil {
		// Member access + door authorization path (production path).
		rawUID, parseErr := ParseCredentialUID(credentialID)
		if parseErr != nil {
			s.recordEvent(ctx, req, false, ReasonInvalidCredentialFormat, "", now)
			return types.AccessResponse{
				OK:         true,
				Known:      true,
				Granted:    false,
				Reason:     ReasonInvalidCredentialFormat,
				ModuleID:   moduleID,
				ServerTime: now.Format(time.RFC3339Nano),
			}, nil
		}
		// Grants are on doors: find the door this module opens. Only an
		// access control unit on a door in service can grant anything.
		binding, err := s.doorAuthStore.ResolveModuleDoor(ctx, moduleID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.recordEvent(ctx, req, false, ReasonModuleLookupError, "", now)
			return types.AccessResponse{}, err
		}
		if denyReason := bindingDenyReason(binding, err); denyReason != "" {
			s.recordEvent(ctx, req, false, denyReason, "", now)
			return types.AccessResponse{
				OK:         true,
				Known:      true,
				Granted:    false,
				Reason:     denyReason,
				ModuleID:   moduleID,
				ServerTime: now.Format(time.RFC3339Nano),
			}, nil
		}

		credHash := HashCredentialID(rawUID, s.credentialHashSecret)
		g, r, matched, err := s.decideMemberAccess(ctx, credHash, binding.DoorID, now)
		if err != nil {
			s.recordEvent(ctx, req, false, ReasonMemberLookupError, "", now)
			return types.AccessResponse{}, err
		}
		granted, reason, memberUUID = g, r, matched
	} else {
		// Both member-access and door-auth stores are required; reaching here means
		// Validate() was not called (or was ignored) before serving traffic.
		// Deny and surface as an internal error — never silently fall through to a
		// credential-only path that skips per-door authorization.
		s.recordEvent(ctx, req, false, ReasonServiceMisconfigured, "", now)
		return types.AccessResponse{}, errors.New("access service: not fully wired — call Validate() before serving")
	}

	// Only a grant counts as access for the inactivity policy, and the first
	// grant since a member got its doors makes it active. The decision is
	// already made: a failed write is logged and never changes it.
	if granted && memberUUID != "" {
		s.recordGrantedAccess(ctx, memberUUID, now)
	}

	s.recordEvent(ctx, req, granted, reason, memberUUID, now)

	return types.AccessResponse{
		OK:         true,
		Known:      true,
		Granted:    granted,
		Reason:     reason,
		ModuleID:   moduleID,
		ServerTime: now.Format(time.RFC3339Nano),
	}, nil
}

// recordEvent persists the access decision to the audit log.
// Errors are not returned to the caller — a failed write must not block the
// access decision reaching the device (availability-first policy).
// Failures are counted and logged so operators can detect a degraded audit state
// via GET /admin/v1/health without the system silently losing events.
func (s *AccessService) recordEvent(
	ctx context.Context,
	req types.AccessRequest,
	granted bool,
	reason string,
	memberUUID string,
	decidedAt time.Time,
) {
	rec := store.AccessEventRecord{
		ModuleID:   strings.TrimSpace(req.ModuleID),
		ReceivedAt: decidedAt,
		DoorClosed: req.DoorClosed,
		Granted:    granted,
		Reason:     reason,
		MemberUUID: memberUUID,
		DecidedAt:  decidedAt,
	}

	if t := parseOptionalTimestamp(req.RequestedAt); t != nil {
		rec.RequestedAt = t
	}

	credentialID := strings.TrimSpace(req.CredentialID)
	if credentialID != "" {
		if rawUID, err := ParseCredentialUID(credentialID); err == nil {
			rec.CredentialHash = HashCredentialID(rawUID, s.credentialHashSecret)
		}
	}

	if err := s.eventStore.RecordEvent(ctx, rec); err != nil {
		s.audit.mu.Lock()
		s.audit.consecutiveFailures++
		s.audit.totalFailures++
		s.audit.lastFailure = time.Now().UTC()
		consecutive := s.audit.consecutiveFailures
		total := s.audit.totalFailures
		s.audit.mu.Unlock()
		if s.logger != nil {
			s.logger.Printf("WARN audit write failed (consecutive=%d total=%d): %v", consecutive, total, err)
		}
		return
	}

	s.audit.mu.Lock()
	s.audit.consecutiveFailures = 0
	s.audit.lastSuccess = time.Now().UTC()
	s.audit.mu.Unlock()
}

// bindingDenyReason returns the deny reason for a module that cannot open a
// door, or "" when it can. lookupErr is ResolveModuleDoor's error, already
// narrowed to nil or ErrNotFound.
func bindingDenyReason(b store.ModuleDoorBinding, lookupErr error) string {
	switch {
	case lookupErr != nil:
		return ReasonUnknownModule
	case b.ModuleType != store.ModuleTypeACU:
		return ReasonModuleNotAccessPoint
	case b.DoorID == "":
		return ReasonModuleUnassigned
	case b.DoorRetired:
		return ReasonDoorRetired
	}
	return ""
}

// decideMemberAccess checks member_access + door_authorizations and returns
// (granted, reason, memberUUID, error). memberUUID is the member whose
// credential matched, on grants and denials alike, so the access log can name
// who was turned away; it is empty only when no member matched.
func (s *AccessService) decideMemberAccess(
	ctx context.Context,
	credHash []byte,
	doorID string,
	now time.Time,
) (granted bool, reason string, memberUUID string, err error) {
	member, err := s.memberAccessStore.GetMemberByCredential(ctx, credHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, ReasonCredentialNotFound, "", nil
		}
		return false, "", "", err
	}

	// Only a member with doors that is neither inactive nor archived may go
	// on to the door checks. Every other state, including any state this
	// code does not know, is an explicit deny.
	switch member.State {
	case store.MemberStatePendingPermission, store.MemberStateActive:
	case store.MemberStateCreated, store.MemberStateInactive, store.MemberStateArchived:
		return false, MemberStateReason(member.State), member.UUID, nil
	default:
		return false, ReasonDenied, member.UUID, nil
	}
	if !member.Enabled {
		return false, ReasonMemberDisabled, member.UUID, nil
	}

	auth, err := s.doorAuthStore.GetAuthorization(ctx, member.UUID, doorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, ReasonCredentialNotAuthorized, member.UUID, nil
		}
		return false, "", "", err
	}

	if auth.RevokedAt != nil {
		return false, ReasonAuthorizationRevoked, member.UUID, nil
	}
	if auth.ExpiresAt != nil && auth.ExpiresAt.Before(now) {
		return false, ReasonAuthorizationExpired, member.UUID, nil
	}

	return true, ReasonCredentialAllowed, member.UUID, nil
}

// parseOptionalTimestamp attempts to parse a device-reported timestamp.
// Returns nil if the string is empty or unparseable.
func parseOptionalTimestamp(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		u := t.UTC()
		return &u
	}
	return nil
}
