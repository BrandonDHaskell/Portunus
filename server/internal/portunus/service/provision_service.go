package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

var ErrProvisionCredentialUIDRequired = errors.New("credential_uid is required")

// maxUIDLen is the longest ISO 14443 UID, and the proto's max_size for both
// UIDs.
const maxUIDLen = 10

// ProvisionService handles enrollment at a PEU (docs/member_lifecycle_plan.md
// §4.6). Every request names a sponsor, an active member who scanned first
// and confirmed by scanning again, and a member card:
//   - an unknown member card is enrolled: a new member in the created state,
//     recording the sponsor and the PEU;
//   - a member inactive from no recent scans is reactivated with its doors;
//   - anything else is refused, with a status the PEU can show.
//
// Every outcome, refusals included, is audited with the sponsor as the actor.
// Only PEU (provisioning_enrollment_unit) modules may call Provision.
type ProvisionService struct {
	registry             *DeviceRegistry
	memberStore          store.MemberAccessStore
	accessEvents         store.AccessEventStore
	auditStore           store.AuditStore // may be nil; writes are best-effort
	credentialHashSecret []byte
}

func NewProvisionService(
	registry *DeviceRegistry,
	memberStore store.MemberAccessStore,
	accessEvents store.AccessEventStore,
	credentialHashSecret []byte,
	auditStore store.AuditStore,
) *ProvisionService {
	return &ProvisionService{
		registry:             registry,
		memberStore:          memberStore,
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
	credHash := HashCredentialID(req.CredentialUID, s.credentialHashSecret)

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
			Detail: "module is not a Provisioning & Enrollment Unit (PEU)",
		}, nil
	}

	return s.sponsor(ctx, moduleID, req.SponsorUID, credHash)
}

// sponsorEvent is what one sponsor flow did, for its audit entry.
type sponsorEvent struct {
	action      string // member.sponsor_enroll or member.sponsor_reactivate
	sponsorUUID string // "" when the sponsor card matched no member
	memberUUID  string // "" when the member card matched no member and none was made
	moduleID    string
	status      types.ProvisionStatus
	refusal     string // "" on success
}

func (s *ProvisionService) sponsor(ctx context.Context, moduleID string, sponsorUID, credHash []byte) (types.ProvisionCredentialResponse, error) {
	ev := sponsorEvent{action: ActionMemberSponsorEnroll, moduleID: moduleID}
	respond := func(st types.ProvisionStatus, refusal, detail string) (types.ProvisionCredentialResponse, error) {
		ev.status, ev.refusal = st, refusal
		s.auditSponsor(ctx, ev)
		resp := types.ProvisionCredentialResponse{OK: true, Known: true, Status: st, Detail: detail}
		if refusal == "" {
			resp.MemberUUID = ev.memberUUID
		}
		return resp, nil
	}

	// The member card first: it decides whether this is an enrollment or a
	// reactivation, which the audit entry names.
	member, err := s.memberStore.GetMemberByCredential(ctx, credHash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		member = nil
	case err != nil:
		return types.ProvisionCredentialResponse{}, fmt.Errorf("member lookup: %w", err)
	default:
		ev.memberUUID = member.UUID
		if member.State == store.MemberStateInactive {
			ev.action = ActionMemberSponsorReactivate
		}
	}

	if len(sponsorUID) == 0 || len(sponsorUID) > maxUIDLen {
		return respond(types.ProvisionStatusUnauthorized, "sponsor_required",
			"a sponsor must scan first: update this PEU's firmware")
	}
	sponsorHash := HashCredentialID(sponsorUID, s.credentialHashSecret)
	if bytes.Equal(sponsorHash, credHash) {
		return respond(types.ProvisionStatusUnauthorized, "same_card", "the sponsor and the member cards are the same")
	}
	sponsor, err := s.memberStore.GetMemberByCredential(ctx, sponsorHash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return respond(types.ProvisionStatusSponsorNotActive, "sponsor_unknown", "the sponsor card is not enrolled")
	case err != nil:
		return types.ProvisionCredentialResponse{}, fmt.Errorf("sponsor lookup: %w", err)
	}
	ev.sponsorUUID = sponsor.UUID
	if sponsor.State != store.MemberStateActive || !sponsor.Enabled {
		return respond(types.ProvisionStatusSponsorNotActive, "sponsor_not_active", "the sponsor is not an active member")
	}

	if member == nil {
		return s.enroll(ctx, &ev, credHash, respond)
	}
	if member.State == store.MemberStateInactive {
		return s.reactivate(ctx, member, respond)
	}
	st, detail := provisionDuplicateStatus(member)
	return respond(st, string(st), detail)
}

func (s *ProvisionService) enroll(ctx context.Context, ev *sponsorEvent, credHash []byte,
	respond func(types.ProvisionStatus, string, string) (types.ProvisionCredentialResponse, error),
) (types.ProvisionCredentialResponse, error) {
	id := uuid.New().String()
	if err := s.memberStore.CreateSponsoredMember(ctx, id, credHash, ev.sponsorUUID, ev.moduleID); err != nil {
		if errors.Is(err, store.ErrMemberCredentialConflict) {
			// Raced with another enrollment of the same card.
			return respond(types.ProvisionStatusDuplicatePending, "duplicate_pending", "credential enrolled concurrently")
		}
		return types.ProvisionCredentialResponse{}, fmt.Errorf("enroll member: %w", err)
	}
	ev.memberUUID = id
	return respond(types.ProvisionStatusEnrolled, "", "")
}

// reactivate brings back a member that went inactive from no recent scans. A
// hard expiry, or an expiry that has since passed, is an account's decision,
// as is a disabled member.
func (s *ProvisionService) reactivate(ctx context.Context, member *store.MemberAccessRecord,
	respond func(types.ProvisionStatus, string, string) (types.ProvisionCredentialResponse, error),
) (types.ProvisionCredentialResponse, error) {
	switch {
	case member.InactiveReason != store.InactiveReasonInactivity:
		return respond(types.ProvisionStatusNotReactivatable, "hard_expiry", "the member's expiry passed: an account must reactivate it")
	case member.ExpiresAt != nil && !member.ExpiresAt.After(time.Now()):
		return respond(types.ProvisionStatusNotReactivatable, "expiry_passed", "the member's expiry passed: an account must reactivate it")
	case !member.Enabled:
		return respond(types.ProvisionStatusNotReactivatable, "member_disabled", "the member is disabled")
	}
	if err := s.memberStore.ReactivateMember(ctx, member.UUID, nil, false); err != nil {
		if errors.Is(err, store.ErrMemberNotInactive) {
			return respond(types.ProvisionStatusNotReactivatable, "member_not_inactive", "the member changed state; try again")
		}
		return types.ProvisionCredentialResponse{}, fmt.Errorf("reactivate member: %w", err)
	}
	return respond(types.ProvisionStatusReactivated, "", "")
}

// auditSponsor records one sponsor flow, refused or not, with the sponsor
// (a member, not an account) as the actor.
func (s *ProvisionService) auditSponsor(ctx context.Context, ev sponsorEvent) {
	result := "success"
	d := map[string]any{"module_id": ev.moduleID, "status": string(ev.status)}
	if ev.refusal != "" {
		result, d["reason"] = "failure", ev.refusal
	}
	if ev.sponsorUUID != "" {
		d["sponsor_uuid"] = ev.sponsorUUID
	}
	s.recordAudit(ctx, store.AuditEntry{
		ActorUUID:    ev.sponsorUUID,
		ActorType:    store.ActorTypeMember,
		Action:       ev.action,
		ResourceType: "member",
		ResourceID:   ev.memberUUID,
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

// provisionDuplicateStatus maps an existing member record to the appropriate
// ProvisionStatus and a human-readable detail string.
func provisionDuplicateStatus(m *store.MemberAccessRecord) (types.ProvisionStatus, string) {
	switch m.State {
	case store.MemberStateCreated, store.MemberStatePendingPermission:
		return types.ProvisionStatusDuplicatePending, "credential already assigned to a member that has not scanned yet"
	case store.MemberStateActive:
		return types.ProvisionStatusDuplicateActive, "credential already assigned to an active member"
	case store.MemberStateInactive, store.MemberStateArchived:
		return types.ProvisionStatusDuplicateInactive, "credential already assigned to an inactive or archived member"
	default:
		return types.ProvisionStatusDuplicateActive, "credential already assigned to another member"
	}
}
