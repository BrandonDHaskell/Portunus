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
//   - anything else is refused, with a status the PEU can show. An inactive
//     credential is refused too: only an account brings one back (audit Q11),
//     because a PEU scan proves less than an account's decision.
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
	if !IsChipModuleID(moduleID) {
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

	var pick *store.DoorPick
	if len(req.DoorsDigest) > 0 {
		pick = &store.DoorPick{Mask: req.DoorMask, Digest: req.DoorsDigest}
	}
	return s.sponsor(ctx, moduleID, req.SponsorUID, credHash, pick)
}

// sponsorEvent is what one sponsor flow did, for its audit entry.
type sponsorEvent struct {
	action       string // credential.sponsor_enroll
	sponsorUUID  string // "" when the sponsor card matched no credential
	credentialID string // "" when the credential card matched no credential and none was made
	moduleID     string
	status       types.ProvisionStatus
	refusal      string          // "" on success
	doors        []string        // doors copied from the sponsor at enrollment
	recorded     bool            // written with the enrollment it records
	pick         *store.DoorPick // the sponsor's picker choice; nil copies every door
}

func (s *ProvisionService) sponsor(ctx context.Context, moduleID string, sponsorUID, credHash []byte,
	pick *store.DoorPick,
) (types.ProvisionCredentialResponse, error) {
	ev := sponsorEvent{action: ActionCredentialSponsorEnroll, moduleID: moduleID, pick: pick}
	respond := func(st types.ProvisionStatus, refusal, detail string) (types.ProvisionCredentialResponse, error) {
		ev.status, ev.refusal = st, refusal
		if !ev.recorded {
			recordEvent(ctx, s.auditStore, sponsorEntry(ev))
		}
		resp := types.ProvisionCredentialResponse{OK: true, Known: true, Status: st, Detail: clampDetail(detail)}
		if refusal == "" {
			resp.CredentialID = ev.credentialID
		}
		return resp, nil
	}

	// The credential card first, so the audit entry names it.
	credential, err := s.credentialStore.GetCredentialByHash(ctx, credHash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		credential = nil
	case err != nil:
		return types.ProvisionCredentialResponse{}, fmt.Errorf("credential lookup: %w", err)
	default:
		ev.credentialID = credential.CredentialID
	}

	if len(sponsorUID) == 0 || len(sponsorUID) > maxUIDLen {
		return respond(types.ProvisionStatusUnauthorized, "sponsor_required",
			"a sponsor must scan first: update this PEU's firmware")
	}
	sponsorHash := HashCardUID(sponsorUID, s.credentialHashSecret)
	if bytes.Equal(sponsorHash, credHash) {
		return respond(types.ProvisionStatusUnauthorized, "same_card", "the sponsor and the credential cards are the same")
	}
	sponsor, refusal, err := s.activeSponsor(ctx, sponsorHash)
	if err != nil {
		return types.ProvisionCredentialResponse{}, err
	}
	if sponsor != nil {
		ev.sponsorUUID = sponsor.CredentialID
	}
	switch refusal {
	case "sponsor_unknown":
		return respond(types.ProvisionStatusSponsorNotActive, refusal, "the sponsor card is not enrolled")
	case "sponsor_not_active":
		return respond(types.ProvisionStatusSponsorNotActive, refusal, "the sponsor is not an active credential")
	}

	if credential == nil {
		return s.enroll(ctx, &ev, credHash, respond)
	}
	if credential.State == store.CredentialStateInactive {
		return respond(types.ProvisionStatusNotReactivatable, "credential_inactive", "the card is inactive: an account must reactivate it")
	}
	st, detail := provisionDuplicateStatus(credential)
	return respond(st, string(st), detail)
}

func (s *ProvisionService) enroll(ctx context.Context, ev *sponsorEvent, credHash []byte,
	respond func(types.ProvisionStatus, string, string) (types.ProvisionCredentialResponse, error),
) (types.ProvisionCredentialResponse, error) {
	id := uuid.New().String()
	var doors []string
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		doors, err = s.credentialStore.CreateSponsoredCredential(ctx, id, credHash, ev.sponsorUUID, ev.moduleID, ev.pick)
		return err
	}, func(err error) []store.AuditEntry {
		if err != nil {
			return nil // respond records the refusal, or the caller the fault
		}
		done := *ev
		done.credentialID, done.doors, done.status = id, doors, types.ProvisionStatusEnrolled
		// One entry per copied grant, against its door, so each door's
		// History shows who brought the new credential in; then the
		// enrollment itself.
		es := make([]store.AuditEntry, 0, len(doors)+1)
		for _, door := range doors {
			es = append(es, store.AuditEntry{
				ActorUUID:    ev.sponsorUUID,
				ActorType:    store.ActorTypeCredential,
				Action:       ActionDoorGrantGranted,
				ResourceType: "door_grant",
				ResourceID:   door,
				Details:      auditDetails(map[string]any{"credential_id": id, "door_id": door, "via": "sponsor", "module_id": ev.moduleID}),
			})
		}
		return append(es, sponsorEntry(done))
	})
	if err != nil {
		if errors.Is(err, store.ErrCredentialConflict) {
			// Raced with another enrollment of the same card.
			return respond(types.ProvisionStatusDuplicatePending, "duplicate_pending", "credential enrolled concurrently")
		}
		if errors.Is(err, store.ErrSponsorDoorsChanged) {
			return respond(types.ProvisionStatusDoorsChanged, "doors_changed", "the sponsor's doors changed: choose again")
		}
		if errors.Is(err, store.ErrInvalidDoorPick) {
			return respond(types.ProvisionStatusUnauthorized, "no_door_chosen", "no door was chosen")
		}
		return types.ProvisionCredentialResponse{}, fmt.Errorf("enroll credential: %w", err)
	}
	ev.credentialID, ev.doors, ev.recorded = id, doors, true
	return respond(types.ProvisionStatusEnrolled, "", "")
}

// activeSponsor finds the credential a sponsor card belongs to and checks it
// may sponsor now: active, not lapsed, not contradicting itself. refusal is
// "" when it may, "sponsor_unknown" or "sponsor_not_active" otherwise
// (with the credential, when there is one).
func (s *ProvisionService) activeSponsor(ctx context.Context, sponsorHash []byte) (*store.CredentialRecord, string, error) {
	sponsor, err := s.credentialStore.GetCredentialByHash(ctx, sponsorHash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, "sponsor_unknown", nil
	case err != nil:
		return nil, "", fmt.Errorf("sponsor lookup: %w", err)
	}
	if p := archiveMismatch(sponsor); p != "" {
		s.integrity.Record(log.Default(), p)
		return sponsor, "sponsor_not_active", nil
	}
	// A sponsor past its expiry or inactivity limit is inactive now, as at a
	// door (see AccessService.decideCredential).
	if now := time.Now(); credentialLapse(sponsor, now) != store.InactiveReasonNone {
		inactivateLapsed(ctx, s.credentialStore, s.auditStore, log.Default(), sponsor.CredentialID, now)
		return sponsor, "sponsor_not_active", nil
	}
	if sponsor.State != store.CredentialStateActive {
		return sponsor, "sponsor_not_active", nil
	}
	return sponsor, "", nil
}

// MaxSponsorDoorNameLen is the longest door name a picker is sent: the
// Nanopb SponsorDoor.name is max_size:33, NUL included.
const MaxSponsorDoorNameLen = 32

// SponsorDoors lists the doors a sponsor can hand on, for a PEU's door
// picker: only to a commissioned PEU, only for an active sponsor. Names are
// cut to fit the PEU; the digest covers the full IDs and names, and the pick
// sent back with it is checked against the list again at enrollment.
func (s *ProvisionService) SponsorDoors(ctx context.Context, req types.SponsorDoorsRequest) (types.SponsorDoorsResponse, error) {
	moduleID := strings.TrimSpace(req.ModuleID)
	if !IsChipModuleID(moduleID) {
		return types.SponsorDoorsResponse{}, ErrInvalidModuleID
	}
	if len(req.SponsorUID) == 0 || len(req.SponsorUID) > maxUIDLen {
		return types.SponsorDoorsResponse{}, ErrProvisionCredentialUIDRequired
	}
	known, err := s.registry.IsKnown(ctx, moduleID)
	if err != nil {
		return types.SponsorDoorsResponse{}, err
	}
	if !known {
		return types.SponsorDoorsResponse{Known: false}, nil
	}
	mt, err := s.registry.ModuleType(ctx, moduleID)
	if err != nil {
		return types.SponsorDoorsResponse{}, fmt.Errorf("module type: %w", err)
	}
	if mt != store.ModuleTypePEU {
		return types.SponsorDoorsResponse{Known: true, Status: types.SponsorDoorsUnauthorized,
			Detail: clampDetail("module is not a Provisioning & Enrollment Unit (PEU)")}, nil
	}
	sponsor, refusal, err := s.activeSponsor(ctx, HashCardUID(req.SponsorUID, s.credentialHashSecret))
	if err != nil {
		return types.SponsorDoorsResponse{}, err
	}
	if refusal != "" {
		return types.SponsorDoorsResponse{Known: true, Status: types.SponsorDoorsSponsorNotActive,
			Detail: clampDetail("the sponsor is not an active credential")}, nil
	}
	doors, truncated, err := s.credentialStore.SponsorDoors(ctx, sponsor.CredentialID, time.Now())
	if err != nil {
		return types.SponsorDoorsResponse{}, err
	}
	resp := types.SponsorDoorsResponse{Known: true, Status: types.SponsorDoorsOK,
		DoorNames: make([]string, 0, len(doors)), DoorsDigest: store.SponsorDoorsDigest(doors), Truncated: truncated}
	for _, d := range doors {
		resp.DoorNames = append(resp.DoorNames, cutUTF8(d.Name, MaxSponsorDoorNameLen))
	}
	return resp, nil
}

// cutUTF8 cuts s to at most n bytes on a UTF-8 boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// sponsorEntry is the audit entry for one sponsor flow, refused or not, with
// the sponsor (a credential, not an account) as the actor.
func sponsorEntry(ev sponsorEvent) store.AuditEntry {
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
	if ev.pick != nil {
		d["picked"] = true // chosen on the PEU's door picker, not every door
	}
	return store.AuditEntry{
		ActorUUID:    ev.sponsorUUID,
		ActorType:    store.ActorTypeCredential,
		Action:       ev.action,
		ResourceType: "credential",
		ResourceID:   ev.credentialID,
		Result:       result,
		Details:      auditDetails(d),
	}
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
