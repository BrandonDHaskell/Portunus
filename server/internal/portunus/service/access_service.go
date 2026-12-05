package service

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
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
	ErrInvalidCardUID = errors.New("card_uid is required")
)

type AccessPolicy struct {
	// AllowAll grants access to any credential (dev/testing only).
	AllowAll bool
}

type AccessService struct {
	registry             *DeviceRegistry
	policy               AccessPolicy
	eventStore           store.AccessEventStore
	credentialStore      store.CredentialStore
	doorGrantStore       store.DoorGrantStore
	credentialHashSecret []byte
	location             *time.Location // site time zone for grant schedules
	logger               *log.Logger
	audit                auditState
	auditStore           store.AuditStore  // credential state changes; nil skips them
	integrity            *IntegrityMonitor // contradictory records; nil only logs
}

func NewAccessService(reg *DeviceRegistry, policy AccessPolicy, es store.AccessEventStore) *AccessService {
	return &AccessService{registry: reg, policy: policy, eventStore: es}
}

// SetLogger attaches a logger for audit failure warnings. When nil (the default),
// audit failures are tracked in memory but not logged.
func (s *AccessService) SetLogger(l *log.Logger) { s.logger = l }

// SetAuditStore attaches the admin audit log, where a credential's first scan
// making it active is recorded. Optional: nil skips those entries, never a
// decision.
func (s *AccessService) SetAuditStore(as store.AuditStore) { s.auditStore = as }

// SetIntegrityMonitor attaches the monitor that counts records found
// contradicting themselves. Optional: without one they are only logged, and
// the decision is the same deny either way.
func (s *AccessService) SetIntegrityMonitor(m *IntegrityMonitor) { s.integrity = m }

// recordGrantedAccess records a granted scan for the inactivity policy and,
// on a credential's first scan since it got its doors, its move to active. It runs
// after the decision and cannot change it: failures are only logged.
func (s *AccessService) recordGrantedAccess(ctx context.Context, credentialID string, now time.Time) {
	var activated bool
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		activated, err = s.credentialStore.RecordGrantedAccess(ctx, credentialID, now)
		return err
	}, func(err error) []store.AuditEntry {
		if err != nil || !activated {
			return nil
		}
		return []store.AuditEntry{credentialStateEntry("", credentialID,
			store.CredentialStatePendingPermission, store.CredentialStateActive, stateWhyFirstScan)}
	})
	if err != nil && s.logger != nil {
		s.logger.Printf("WARN record granted access for credential %s: %v", credentialID, err)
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

// SetCredentialStore wires the credentials store required for access decisions.
// Must be called (along with SetDoorGrantStore) before calling Validate.
func (s *AccessService) SetCredentialStore(ms store.CredentialStore) {
	s.credentialStore = ms
}

// SetDoorGrantStore wires the door authorization store: which door a module
// opens, and which credentials may open that door.
func (s *AccessService) SetDoorGrantStore(das store.DoorGrantStore) {
	s.doorGrantStore = das
}

// SetTimeZone sets the site time zone in which grant schedules are read.
// Validate refuses to start without it, so a missing wire never reads
// schedules in the wrong zone.
func (s *AccessService) SetTimeZone(loc *time.Location) {
	s.location = loc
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
	if s.credentialStore == nil {
		return errors.New("access service: SetCredentialStore was not called")
	}
	if s.doorGrantStore == nil {
		return errors.New("access service: SetDoorGrantStore was not called")
	}
	if s.location == nil {
		return errors.New("access service: SetTimeZone was not called")
	}
	return nil
}

func (s *AccessService) Decide(ctx context.Context, req types.AccessRequest) (types.AccessResponse, error) {
	now := time.Now().UTC()

	moduleID := strings.TrimSpace(req.ModuleID)
	cardUID := strings.TrimSpace(req.CardUID)

	if !IsChipModuleID(moduleID) {
		return types.AccessResponse{}, ErrInvalidModuleID
	}
	if cardUID == "" {
		return types.AccessResponse{}, ErrInvalidCardUID
	}
	// A module that has stopped waiting (its RPC deadline passed, or it hung
	// up) has already denied on its side. Deciding now would record a grant
	// for a door that never opened (GRPC-AUD-01).
	if err := ctx.Err(); err != nil {
		return types.AccessResponse{}, err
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
	reason := ReasonDenied  //nolint:ineffassign // defensive: every branch below sets reason or returns, but one added later must still read as a deny
	var credentialID string // the matched credential, granted or denied; "" if none

	if s.policy.AllowAll {
		granted = true
		reason = ReasonAllowAll
	} else if s.credentialStore != nil && s.doorGrantStore != nil {
		// Credential access + door authorization path (production path).
		rawUID, parseErr := ParseCardUID(cardUID)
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
		binding, err := s.doorGrantStore.ResolveModuleDoor(ctx, moduleID)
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

		credHash := HashCardUID(rawUID, s.credentialHashSecret)
		g, r, matched, err := s.decideCredential(ctx, credHash, binding.DoorID, now)
		if err != nil {
			s.recordEvent(ctx, req, false, ReasonCredentialLookupError, "", now)
			return types.AccessResponse{}, err
		}
		granted, reason, credentialID = g, r, matched
	} else {
		// Both credential-access and door-auth stores are required; reaching here means
		// Validate() was not called (or was ignored) before serving traffic.
		// Deny and surface as an internal error — never silently fall through to a
		// credential-only path that skips per-door authorization.
		s.recordEvent(ctx, req, false, ReasonServiceMisconfigured, "", now)
		return types.AccessResponse{}, errors.New("access service: not fully wired — call Validate() before serving")
	}

	// Only a grant counts as access for the inactivity policy, and the first
	// grant since a credential got its doors makes it active. The decision is
	// already made: a failed write is logged and never changes it.
	if granted && credentialID != "" {
		s.recordGrantedAccess(ctx, credentialID, now)
	}

	s.recordEvent(ctx, req, granted, reason, credentialID, now)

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
	credentialID string,
	decidedAt time.Time,
) {
	rec := store.AccessEventRecord{
		ModuleID:     strings.TrimSpace(req.ModuleID),
		ReceivedAt:   decidedAt,
		DoorClosed:   req.DoorClosed,
		Granted:      granted,
		Reason:       reason,
		CredentialID: credentialID,
		DecidedAt:    decidedAt,
	}

	if t := parseOptionalTimestamp(req.RequestedAt); t != nil {
		rec.RequestedAt = t
	}

	cardUID := strings.TrimSpace(req.CardUID)
	if cardUID != "" {
		if rawUID, err := ParseCardUID(cardUID); err == nil {
			rec.CredentialHash = HashCardUID(rawUID, s.credentialHashSecret)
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

// decideCredential checks credentials + door_grants and returns
// (granted, reason, credentialID, error). credentialID is the credential whose
// credential matched, on grants and denials alike, so the access log can name
// who was turned away; it is empty only when no credential matched.
func (s *AccessService) decideCredential(
	ctx context.Context,
	credHash []byte,
	doorID string,
	now time.Time,
) (granted bool, reason string, credentialID string, err error) {
	credential, err := s.credentialStore.GetCredentialByHash(ctx, credHash)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, ReasonCredentialNotFound, "", nil
		}
		return false, "", "", err
	}

	// A credential that is not archived but carries an archive that was never
	// restored contradicts itself. That should never happen: raise it, and
	// treat the credential as archived (audit Q6).
	if p := archiveMismatch(credential); p != "" {
		s.integrity.Record(s.logger, p)
		return false, CredentialStateReason(store.CredentialStateArchived), credential.CredentialID, nil
	}

	// Only a credential with doors that is neither inactive nor archived may go
	// on to the door checks. Every other state, including any state this
	// code does not know, is an explicit deny.
	switch credential.State {
	case store.CredentialStatePendingPermission, store.CredentialStateActive:
	case store.CredentialStateCreated, store.CredentialStateInactive, store.CredentialStateArchived:
		return false, CredentialStateReason(credential.State), credential.CredentialID, nil
	default:
		return false, ReasonDenied, credential.CredentialID, nil
	}
	// A credential past its hard expiry or inactivity limit is inactive from
	// that moment, not from the next sweep: deny, and make the move now.
	if credentialLapse(credential, now) != store.InactiveReasonNone {
		inactivateLapsed(ctx, s.credentialStore, s.auditStore, s.logger, credential.CredentialID, now)
		return false, CredentialStateReason(store.CredentialStateInactive), credential.CredentialID, nil
	}

	auth, err := s.doorGrantStore.GetAuthorization(ctx, credential.CredentialID, doorID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, ReasonCredentialNotAuthorized, credential.CredentialID, nil
		}
		return false, "", "", err
	}

	if auth.RevokedAt != nil {
		return false, ReasonAuthorizationRevoked, credential.CredentialID, nil
	}
	if auth.ExpiresAt != nil && auth.ExpiresAt.Before(now) {
		return false, ReasonAuthorizationExpired, credential.CredentialID, nil
	}

	// The schedule runs last, so a refused card learns nothing about it.
	// A missing time zone is a wiring fault: deny rather than guess a zone.
	if s.location == nil {
		return false, ReasonServiceMisconfigured, credential.CredentialID, nil
	}
	switch auth.Schedule.Check(now, s.location) {
	case schedule.Open:
	case schedule.Empty:
		return false, ReasonScheduleEmpty, credential.CredentialID, nil
	case schedule.Closed:
		return false, ReasonOutsideSchedule, credential.CredentialID, nil
	default:
		return false, ReasonDenied, credential.CredentialID, nil
	}

	return true, ReasonCredentialAllowed, credential.CredentialID, nil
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
