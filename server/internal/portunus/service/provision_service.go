package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

var ErrProvisionCredentialUIDRequired = errors.New("credential_uid is required")

// maxUIDLen is the longest ISO 14443 UID, and the proto's max_size for both
// UIDs.
const maxUIDLen = 10

// ProvisionService handles enrollment at a PEU (docs/credential_lifecycle_plan.md
// §4.6). Every request names a sponsor, an active credential who scanned first
// and confirmed by scanning again, and a credential card:
//   - an unknown credential card is enrolled: a new credential in the created state,
//     recording the sponsor and the PEU;
//   - a credential inactive from no recent scans is reactivated with its doors;
//   - anything else is refused, with a status the PEU can show.
//
// Every outcome, refusals included, is audited with the sponsor as the actor.
// Only PEU (provisioning_enrollment_unit) modules may call Provision.
type ProvisionService struct {
	registry             *DeviceRegistry
	credentialStore      store.CredentialStore
	accessEvents         store.AccessEventStore
	auditStore           store.AuditStore // may be nil; writes are best-effort
	credentialHashSecret []byte
	integrity            *IntegrityMonitor // contradictory records; nil only logs
}

// SetIntegrityMonitor attaches the monitor that counts records found
// contradicting themselves (see AccessService.SetIntegrityMonitor).
func (s *ProvisionService) SetIntegrityMonitor(m *IntegrityMonitor) { s.integrity = m }

func NewProvisionService(
	registry *DeviceRegistry,
	credentialStore store.CredentialStore,
	accessEvents store.AccessEventStore,
	credentialHashSecret []byte,
	auditStore store.AuditStore,
) *ProvisionService {
	return &ProvisionService{
		registry:             registry,
		credentialStore:      credentialStore,
		accessEvents:         accessEvents,
		auditStore:           auditStore,
		credentialHashSecret: credentialHashSecret,
	}
}

// Provision validates the module and runs the sponsor flow.
func (s *ProvisionService) Provision(
	ctx context.Context,
	req types.ProvisionCredentialRequest,
) (types.ProvisionCredentialResponse, error) {
	moduleID := strings.TrimSpace(req.ModuleID)
	if moduleID == "" {
		return types.ProvisionCredentialResponse{}, ErrInvalidModuleID
	}
	if len(req.CredentialUID) == 0 || len(req.CredentialUID) > maxUIDLen {
		return types.ProvisionCredentialResponse{}, ErrProvisionCredentialUIDRequired
	}

	// Both cards are hashed the one canonical way (hazard #1).
	credHash := HashCardUID(req.CredentialUID, s.credentialHashSecret)

	known, err := s.registry.IsKnown(ctx, moduleID)
	if err != nil {
		return types.ProvisionCredentialResponse{}, err
	}
	_ = s.registry.NoteSeen(ctx, moduleID, known)
	if !known {
		return types.ProvisionCredentialResponse{OK: false, Known: false}, nil
	}

	// Gate: only PEU modules may provision.
	mt, err := s.registry.ModuleType(ctx, moduleID)
	if err != nil {
		return types.ProvisionCredentialResponse{}, fmt.Errorf("module type: %w", err)
	}
	if mt != store.ModuleTypePEU {
		s.recordProvisionAttempt(ctx, moduleID, credHash, "provision_blocked:not_peu")
		return types.ProvisionCredentialResponse{
			OK:     true,
			Known:  true,
			Status: types.ProvisionStatusUnauthorized,
			Detail: clampDetail("module is not a Provisioning & Enrollment Unit (PEU)"),
		}, nil
	}

	return s.sponsor(ctx, moduleID, req.SponsorUID, credHash)
}

// sponsorEvent is what one sponsor flow did, for its audit entry.
type sponsorEvent struct {
	action       string // credential.sponsor_enroll or credential.sponsor_reactivate
	sponsorUUID  string // "" when the sponsor card matched no credential
	credentialID string // "" when the credential card matched no credential and none was made
	moduleID     string
	status       types.ProvisionStatus
	refusal      string   // "" on success
	doors        []string // doors copied from the sponsor at enrollment
}

func (s *ProvisionService) sponsor(ctx context.Context, moduleID string, sponsorUID, credHash []byte) (types.ProvisionCredentialResponse, error) {
	ev := sponsorEvent{action: ActionCredentialSponsorEnroll, moduleID: moduleID}
	respond := func(st types.ProvisionStatus, refusal, detail string) (types.ProvisionCredentialResponse, error) {
		ev.status, ev.refusal = st, refusal
		s.auditSponsor(ctx, ev)
		resp := types.ProvisionCredentialResponse{OK: true, Known: true, Status: st, Detail: clampDetail(detail)}
		if refusal == "" {
			resp.CredentialID = ev.credentialID
		}
		return resp, nil
	}

	// The credential card first: it decides whether this is an enrollment or a
	// reactivation, which the audit entry names.
	credential, err := s.credentialStore.GetCredentialByHash(ctx, credHash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		credential = nil
	case err != nil:
		return types.ProvisionCredentialResponse{}, fmt.Errorf("credential lookup: %w", err)
	default:
		ev.credentialID = credential.CredentialID
		if credential.State == store.CredentialStateInactive {
			ev.action = ActionCredentialSponsorReactivate
		}
	}

	if len(sponsorUID) == 0 || len(sponsorUID) > maxUIDLen {
		return respond(types.ProvisionStatusUnauthorized, "sponsor_required",
			"a sponsor must scan first: update this PEU's firmware")
	}
	sponsorHash := HashCardUID(sponsorUID, s.credentialHashSecret)
	if bytes.Equal(sponsorHash, credHash) {
		return respond(types.ProvisionStatusUnauthorized, "same_card", "the sponsor and the credential cards are the same")
	}
	sponsor, err := s.credentialStore.GetCredentialByHash(ctx, sponsorHash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return respond(types.ProvisionStatusSponsorNotActive, "sponsor_unknown", "the sponsor card is not enrolled")
	case err != nil:
		return types.ProvisionCredentialResponse{}, fmt.Errorf("sponsor lookup: %w", err)
	}
	ev.sponsorUUID = sponsor.CredentialID
	if p := archiveMismatch(sponsor); p != "" {
		s.integrity.Record(log.Default(), p)
		return respond(types.ProvisionStatusSponsorNotActive, "sponsor_not_active", "the sponsor is not an active credential")
	}
	// A sponsor past its expiry or inactivity limit is inactive now, as at a
	// door (see AccessService.decideCredential).
	if now := time.Now(); credentialLapse(sponsor, now) != store.InactiveReasonNone {
		inactivateLapsed(ctx, s.credentialStore, s.auditStore, log.Default(), sponsor.CredentialID, now)
		return respond(types.ProvisionStatusSponsorNotActive, "sponsor_not_active", "the sponsor is not an active credential")
	}
	if sponsor.State != store.CredentialStateActive {
		return respond(types.ProvisionStatusSponsorNotActive, "sponsor_not_active", "the sponsor is not an active credential")
	}

	if credential == nil {
		return s.enroll(ctx, &ev, credHash, respond)
	}
	if credential.State == store.CredentialStateInactive {
		return s.reactivate(ctx, credential, respond)
	}
	st, detail := provisionDuplicateStatus(credential)
	return respond(st, string(st), detail)
}

func (s *ProvisionService) enroll(ctx context.Context, ev *sponsorEvent, credHash []byte,
	respond func(types.ProvisionStatus, string, string) (types.ProvisionCredentialResponse, error),
) (types.ProvisionCredentialResponse, error) {
	id := uuid.New().String()
	doors, err := s.credentialStore.CreateSponsoredCredential(ctx, id, credHash, ev.sponsorUUID, ev.moduleID)
	if err != nil {
		if errors.Is(err, store.ErrCredentialConflict) {
			// Raced with another enrollment of the same card.
			return respond(types.ProvisionStatusDuplicatePending, "duplicate_pending", "credential enrolled concurrently")
		}
		return types.ProvisionCredentialResponse{}, fmt.Errorf("enroll credential: %w", err)
	}
	ev.credentialID = id
	ev.doors = doors
	// One entry per copied grant, against its door, so each door's History
	// shows who brought the new credential in.
	for _, door := range doors {
		s.recordAudit(ctx, store.AuditEntry{
			ActorUUID:    ev.sponsorUUID,
			ActorType:    store.ActorTypeCredential,
			Action:       ActionDoorGrantGranted,
			ResourceType: "door_grant",
			ResourceID:   door,
			Result:       "success",
			Details:      auditDetails(map[string]any{"credential_id": id, "door_id": door, "via": "sponsor", "module_id": ev.moduleID}),
		})
	}
	return respond(types.ProvisionStatusEnrolled, "", "")
}

// reactivate brings back a credential that went inactive from no recent scans. A
// hard expiry, or an expiry that has since passed, is an account's decision.
func (s *ProvisionService) reactivate(ctx context.Context, credential *store.CredentialRecord,
	respond func(types.ProvisionStatus, string, string) (types.ProvisionCredentialResponse, error),
) (types.ProvisionCredentialResponse, error) {
	switch {
	case credential.InactiveReason != store.InactiveReasonInactivity:
		return respond(types.ProvisionStatusNotReactivatable, "hard_expiry", "the credential's expiry passed: an account must reactivate it")
	case credential.ExpiresAt != nil && !credential.ExpiresAt.After(time.Now()):
		return respond(types.ProvisionStatusNotReactivatable, "expiry_passed", "the credential's expiry passed: an account must reactivate it")
	}
	if err := s.credentialStore.ReactivateCredential(ctx, credential.CredentialID, nil, false); err != nil {
		if errors.Is(err, store.ErrCredentialNotInactive) {
			return respond(types.ProvisionStatusNotReactivatable, "credential_not_inactive", "the credential changed state; try again")
		}
		return types.ProvisionCredentialResponse{}, fmt.Errorf("reactivate credential: %w", err)
	}
	return respond(types.ProvisionStatusReactivated, "", "")
}

// auditSponsor records one sponsor flow, refused or not, with the sponsor
// (a credential, not an account) as the actor.
func (s *ProvisionService) auditSponsor(ctx context.Context, ev sponsorEvent) {
	result := "success"
	d := map[string]any{"module_id": ev.moduleID, "status": string(ev.status)}
	if ev.refusal != "" {
		result, d["reason"] = "failure", ev.refusal
	}
	if ev.sponsorUUID != "" {
		d["sponsor_uuid"] = ev.sponsorUUID
	}
	if ev.action == ActionCredentialSponsorEnroll && ev.refusal == "" {
		d["doors"] = append([]string{}, ev.doors...) // the sponsor's doors it copied; [] for none
	}
	s.recordAudit(ctx, store.AuditEntry{
		ActorUUID:    ev.sponsorUUID,
		ActorType:    store.ActorTypeCredential,
		Action:       ev.action,
		ResourceType: "credential",
		ResourceID:   ev.credentialID,
		Result:       result,
		Details:      auditDetails(d),
	})
}

// recordProvisionAttempt writes a denied access event. Errors are swallowed.
func (s *ProvisionService) recordProvisionAttempt(ctx context.Context, moduleID string, credHash []byte, reason string) {
	now := time.Now().UTC()
	_ = s.accessEvents.RecordEvent(ctx, store.AccessEventRecord{
		ModuleID:       moduleID,
		ReceivedAt:     now,
		CredentialHash: credHash,
		Granted:        false,
		Reason:         reason,
		DecidedAt:      now,
	})
}

// recordAudit writes an audit entry. Errors are swallowed — the primary
// operation must not fail because of audit logging.
func (s *ProvisionService) recordAudit(ctx context.Context, e store.AuditEntry) {
	writeAudit(ctx, s.auditStore, e)
}

// MaxProvisionDetailLen is the longest detail a PEU can decode:
// ProvisionCredentialResponse.detail is max_size:64 in
// proto/nanopb/portunus.options, which includes the NUL. A longer string
// fails the whole decode and the PEU shows a communication error.
const MaxProvisionDetailLen = 63

// clampDetail cuts detail to MaxProvisionDetailLen bytes on a UTF-8
// boundary. Every detail written here is meant to fit (a test checks); this
// keeps one that does not from breaking the reply.
func clampDetail(detail string) string {
	if len(detail) <= MaxProvisionDetailLen {
		return detail
	}
	cut := MaxProvisionDetailLen
	for cut > 0 && !utf8.RuneStart(detail[cut]) {
		cut--
	}
	return detail[:cut]
}

// provisionDuplicateStatus maps an existing credential record to the appropriate
// ProvisionStatus and a human-readable detail string.
func provisionDuplicateStatus(m *store.CredentialRecord) (types.ProvisionStatus, string) {
	switch m.State {
	case store.CredentialStateCreated, store.CredentialStatePendingPermission:
		return types.ProvisionStatusDuplicatePending, "this card is enrolled and has not been scanned yet"
	case store.CredentialStateActive:
		return types.ProvisionStatusDuplicateActive, "this card is already enrolled and active"
	case store.CredentialStateInactive, store.CredentialStateArchived:
		return types.ProvisionStatusDuplicateInactive, "this card is enrolled but inactive or archived"
	default:
		return types.ProvisionStatusDuplicateActive, "this card is already enrolled"
	}
}
