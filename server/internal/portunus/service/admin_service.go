package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ParseCardUID parses a colon-separated uppercase hex UID string
// (e.g. "04:A3:2B:1C") into raw bytes.  This is the format the access module
// puts in AccessRequest.card_uid via credential_uid_to_hex().
func ParseCardUID(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty credential UID")
	}
	parts := strings.Split(s, ":")
	if len(parts) < 1 || len(parts) > 10 {
		return nil, fmt.Errorf("credential UID must be 1–10 colon-separated bytes, got %d", len(parts))
	}
	uid := make([]byte, len(parts))
	for i, p := range parts {
		b, err := hex.DecodeString(p)
		if err != nil || len(b) != 1 {
			return nil, fmt.Errorf("invalid byte at position %d: %q", i, p)
		}
		uid[i] = b[0]
	}
	return uid, nil
}

var (
	ErrModuleIDRequired       = errors.New("module_id is required")
	ErrModuleDoorRequired     = errors.New("a door must be assigned to commission an access control unit")
	ErrModuleDoorNotAllowed   = errors.New("a provisioning console has no door; give it a location instead")
	ErrModuleLocationRequired = errors.New("a provisioning console needs a location")
	ErrDoorIDRequired         = errors.New("door_id is required")
	ErrDoorNameRequired       = errors.New("door name is required")
	ErrModuleNotFound         = errors.New("module not found")
	ErrDoorNotFound           = errors.New("door not found")
	ErrInvalidModuleType      = errors.New("module_type must be 'access_control_unit' or 'provisioning_enrollment_unit'")
	ErrModuleIDFormat         = errors.New("module_id must be ac- or pm- followed by 12 lowercase hex digits derived from the chip")
	ErrModuleTypeMismatch     = errors.New("module_type does not match the module ID: ac- is an access control unit, pm- a PEU")

	// Lifecycle errors come from the store; re-exported so handlers can map
	// them without importing the store package.
	ErrModuleAlreadyCommissioned = store.ErrModuleAlreadyCommissioned
	ErrModuleRevoked             = store.ErrModuleRevoked
	ErrDoorIDTaken               = store.ErrDoorIDTaken
	ErrDoorRetired               = store.ErrDoorRetired
	ErrDoorHasActiveModules      = store.ErrDoorHasActiveModules
	ErrModuleNotCommissioned     = store.ErrModuleNotCommissioned

	// ErrReplacementNotDiscovered: a replacement must be a discovered module,
	// never one commissioned before or revoked.
	ErrReplacementNotDiscovered = errors.New("the replacement must be a discovered module that has never been commissioned")
	ErrReplaceSameModule        = errors.New("a module cannot replace itself")
)

// moduleIDPattern is the module ID the firmware derives from its variant and
// the chip's factory base MAC (components/portunus_nvs/include/module_id.hpp,
// proto/testdata/module_id_vectors.txt).
var moduleIDPattern = regexp.MustCompile(`^(ac|pm)-[0-9a-f]{12}$`)

// IsChipModuleID reports whether id has the chip-derived form, the only kind
// of module ID that can be commissioned.
func IsChipModuleID(id string) bool { return moduleIDPattern.MatchString(id) }

// ModuleTypeFromID returns the module type an ID's prefix names: ac- is an
// access control unit and pm- a PEU. ok is false for any other ID. Modules
// commissioned before the prefix carried the type (as pm- plus the bare MAC)
// keep the type they were commissioned with; read theirs from the record.
func ModuleTypeFromID(id string) (store.ModuleType, bool) {
	if !moduleIDPattern.MatchString(id) {
		return "", false
	}
	if strings.HasPrefix(id, "pm-") {
		return store.ModuleTypePEU, true
	}
	return store.ModuleTypeACU, true
}

// AdminService manages modules and doors. Every change is written to the
// audit log with the acting admin, whichever transport invoked it.
type AdminService struct {
	moduleStore          store.ModuleAdminStore
	credentialHashSecret []byte
	auditStore           store.AuditStore // nil disables auditing (tests only)
}

func NewAdminService(ms store.ModuleAdminStore, credentialHashSecret []byte, audit store.AuditStore) *AdminService {
	return &AdminService{moduleStore: ms, credentialHashSecret: credentialHashSecret, auditStore: audit}
}

var adminAuditReasons = []auditReason{
	{ErrModuleIDRequired, "module_id_required"},
	{ErrModuleDoorRequired, "door_required"},
	{ErrInvalidModuleType, "invalid_module_type"},
	{ErrModuleNotFound, "module_not_found"},
	{ErrDoorIDRequired, "door_id_required"},
	{ErrDoorNameRequired, "door_name_required"},
	{ErrDoorNotFound, "door_not_found"},
	{ErrModuleIDFormat, "module_id_format"},
	{ErrModuleDoorNotAllowed, "door_not_allowed"},
	{ErrModuleLocationRequired, "location_required"},
	{ErrModuleAlreadyCommissioned, "already_commissioned"},
	{ErrModuleRevoked, "module_revoked"},
	{ErrDoorIDTaken, "door_id_taken"},
	{ErrDoorRetired, "door_retired"},
	{ErrDoorHasActiveModules, "door_has_active_modules"},
	{ErrModuleNotCommissioned, "not_commissioned"},
	{ErrReplacementNotDiscovered, "replacement_not_discovered"},
	{ErrReplaceSameModule, "same_module"},
	{ErrModuleTypeMismatch, "module_type_mismatch"},
}

// adminEntry is the audit entry for a module or door action and its outcome.
func adminEntry(actorUUID, action, resourceType, resourceID string, err error, details map[string]any) store.AuditEntry {
	result, reason := resultOf(err, adminAuditReasons...)
	if reason != "" {
		if details == nil {
			details = map[string]any{}
		}
		details["reason"] = reason
	}
	return store.AuditEntry{
		ActorUUID:    actorUUID,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   strings.TrimSpace(resourceID),
		Result:       result,
		Details:      auditDetails(details),
	}
}

// ── Modules ─────────────────────────────────────────────────────────────────

// CommissionModule commissions a discovered module. Its type and door are
// fixed from then on: an access control unit opens exactly one door, and a
// provisioning console has no door, only a human-readable location. Moving
// hardware means revoking this module and commissioning the new one.
func (s *AdminService) CommissionModule(ctx context.Context, moduleID string, req types.CommissionModuleRequest, actorUUID string) (*types.ModuleInfo, error) {
	var info *types.ModuleInfo
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		info, err = s.commissionModule(ctx, moduleID, req)
		return err
	}, func(err error) []store.AuditEntry {
		return []store.AuditEntry{adminEntry(actorUUID, ActionModuleCommission, "module", moduleID, err, map[string]any{
			"door_id":      strings.TrimSpace(req.DoorID),
			"module_type":  strings.TrimSpace(req.ModuleType),
			"display_name": strings.TrimSpace(req.DisplayName),
			"location":     strings.TrimSpace(req.Location),
		})}
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

func (s *AdminService) commissionModule(ctx context.Context, moduleID string, req types.CommissionModuleRequest) (*types.ModuleInfo, error) {
	moduleID = strings.TrimSpace(moduleID)
	if moduleID == "" {
		return nil, ErrModuleIDRequired
	}
	// Only a chip-derived ID can be commissioned, so every commissioned
	// module is one piece of hardware. Older firmware that reported a
	// configured ID is still discovered but can never be trusted. The ID's
	// prefix is the module's type: the firmware variant chose it.
	moduleType, ok := ModuleTypeFromID(moduleID)
	if !ok {
		return nil, ErrModuleIDFormat
	}
	if requested := store.ModuleType(strings.TrimSpace(req.ModuleType)); requested != "" {
		if requested != store.ModuleTypeACU && requested != store.ModuleTypePEU {
			return nil, ErrInvalidModuleType
		}
		if requested != moduleType {
			return nil, ErrModuleTypeMismatch
		}
	}

	doorID := strings.TrimSpace(req.DoorID)
	details := store.ModuleDetails{
		DisplayName: strings.TrimSpace(req.DisplayName),
		Location:    strings.TrimSpace(req.Location),
	}
	switch moduleType {
	case store.ModuleTypePEU:
		if doorID != "" {
			return nil, ErrModuleDoorNotAllowed
		}
		if details.Location == "" {
			return nil, ErrModuleLocationRequired
		}
	default:
		if doorID == "" {
			return nil, ErrModuleDoorRequired
		}
		door, err := s.moduleStore.GetDoor(ctx, doorID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, ErrDoorNotFound
			}
			return nil, fmt.Errorf("commission module: verify door: %w", err)
		}
		if door.RetiredAt != nil {
			return nil, ErrDoorRetired
		}
	}

	if err := s.moduleStore.CommissionModule(ctx, moduleID, doorID, details, moduleType); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrModuleNotFound
		}
		if errors.Is(err, store.ErrDoorRetired) {
			return nil, ErrDoorRetired
		}
		return nil, fmt.Errorf("commission module: %w", err)
	}

	rec, err := s.moduleStore.GetModule(ctx, moduleID)
	if err != nil {
		return nil, fmt.Errorf("get module after commission: %w", err)
	}
	return moduleRecordToInfo(rec), nil
}

// UpdateModuleDetails changes a module's display name and location. The audit
// entry records both the old and the new values.
func (s *AdminService) UpdateModuleDetails(ctx context.Context, moduleID string, req types.UpdateModuleDetailsRequest, actorUUID string) (*types.ModuleInfo, error) {
	details := store.ModuleDetails{
		DisplayName: strings.TrimSpace(req.DisplayName),
		Location:    strings.TrimSpace(req.Location),
	}
	var (
		info *types.ModuleInfo
		prev store.ModuleDetails
	)
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		info, prev, err = s.updateModuleDetails(ctx, moduleID, details)
		return err
	}, func(err error) []store.AuditEntry {
		d := map[string]any{"display_name": details.DisplayName, "location": details.Location}
		if err == nil {
			d["previous_display_name"] = prev.DisplayName
			d["previous_location"] = prev.Location
		}
		return []store.AuditEntry{adminEntry(actorUUID, ActionModuleUpdateDetails, "module", moduleID, err, d)}
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

func (s *AdminService) updateModuleDetails(ctx context.Context, moduleID string, details store.ModuleDetails) (*types.ModuleInfo, store.ModuleDetails, error) {
	moduleID = strings.TrimSpace(moduleID)
	if moduleID == "" {
		return nil, store.ModuleDetails{}, ErrModuleIDRequired
	}
	rec, err := s.moduleStore.GetModule(ctx, moduleID)
	if err != nil {
		return nil, store.ModuleDetails{}, err
	}
	if rec == nil {
		return nil, store.ModuleDetails{}, ErrModuleNotFound
	}
	if rec.ModuleType == store.ModuleTypePEU && rec.CommissionedAt != nil && details.Location == "" {
		return nil, store.ModuleDetails{}, ErrModuleLocationRequired
	}
	prev, err := s.moduleStore.UpdateModuleDetails(ctx, moduleID, details)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, store.ModuleDetails{}, ErrModuleNotFound
		}
		return nil, store.ModuleDetails{}, fmt.Errorf("update module details: %w", err)
	}
	rec, err = s.moduleStore.GetModule(ctx, moduleID)
	if err != nil {
		return nil, prev, fmt.Errorf("get module after update: %w", err)
	}
	return moduleRecordToInfo(rec), prev, nil
}

func (s *AdminService) ListModules(ctx context.Context) ([]types.ModuleInfo, error) {
	recs, err := s.moduleStore.ListModules(ctx)
	if err != nil {
		return nil, err
	}

	infos := make([]types.ModuleInfo, len(recs))
	for i := range recs {
		infos[i] = *moduleRecordToInfo(&recs[i])
	}
	return infos, nil
}

func (s *AdminService) GetModule(ctx context.Context, moduleID string) (*types.ModuleInfo, error) {
	rec, err := s.moduleStore.GetModule(ctx, moduleID)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, ErrModuleNotFound
	}
	return moduleRecordToInfo(rec), nil
}

// RevokeModule permanently takes a module out of service; its taps become
// unknown_module and its ID can never be commissioned again. Grants are on
// doors, so revoking a module changes no credential's access.
func (s *AdminService) RevokeModule(ctx context.Context, moduleID, actorUUID string) error {
	return audited(ctx, s.auditStore, func(ctx context.Context) error {
		return s.revokeModule(ctx, moduleID)
	}, func(err error) []store.AuditEntry {
		return []store.AuditEntry{adminEntry(actorUUID, ActionModuleRevoke, "module", moduleID, err, nil)}
	})
}

func (s *AdminService) revokeModule(ctx context.Context, moduleID string) error {
	if strings.TrimSpace(moduleID) == "" {
		return ErrModuleIDRequired
	}
	if err := s.moduleStore.RevokeModule(ctx, moduleID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrModuleNotFound
		}
		if errors.Is(err, store.ErrModuleRevoked) {
			return err
		}
		return fmt.Errorf("revoke module: %w", err)
	}
	return nil
}

// ReplaceModule swaps a commissioned module's hardware: newID, a discovered
// module, takes over oldID's door (or location, for a console), type and
// display name, and oldID is revoked, in one transaction. Grants belong to
// doors, so nobody's access changes. Nothing is rebound: the old module keeps
// its door and is revoked for good. A failure leaves both as they were.
func (s *AdminService) ReplaceModule(ctx context.Context, oldID, newID, actorUUID string) (*types.ModuleInfo, error) {
	oldID, newID = strings.TrimSpace(oldID), strings.TrimSpace(newID)
	var old *store.ModuleRecord
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		old, err = s.replaceModule(ctx, oldID, newID)
		return err
	}, func(err error) []store.AuditEntry {
		details := map[string]any{"new_module_id": newID}
		if old != nil {
			details["door_id"], details["location"] = old.DoorID, old.Location
		}
		es := []store.AuditEntry{adminEntry(actorUUID, ActionModuleReplace, "module", oldID, err, details)}
		if err != nil {
			return es
		}
		return append(es,
			adminEntry(actorUUID, ActionModuleCommission, "module", newID, nil, map[string]any{
				"door_id": old.DoorID, "module_type": string(old.ModuleType),
				"display_name": old.DisplayName, "location": old.Location, "replaces": oldID,
			}),
			adminEntry(actorUUID, ActionModuleRevoke, "module", oldID, nil, map[string]any{"replaced_by": newID}))
	})
	if err != nil {
		return nil, err
	}

	rec, err := s.moduleStore.GetModule(ctx, newID)
	if err != nil {
		return nil, fmt.Errorf("get module after replace: %w", err)
	}
	return moduleRecordToInfo(rec), nil
}

// replaceModule checks both modules, to say which one is in the wrong
// state, then swaps them; the store checks again inside its transaction.
// It returns the old module as it was.
func (s *AdminService) replaceModule(ctx context.Context, oldID, newID string) (*store.ModuleRecord, error) {
	if oldID == "" || newID == "" {
		return nil, ErrModuleIDRequired
	}
	if oldID == newID {
		return nil, ErrReplaceSameModule
	}
	newType, ok := ModuleTypeFromID(newID)
	if !ok {
		return nil, ErrModuleIDFormat
	}
	// GetModule returns a nil record, not an error, for an unknown module.
	old, err := s.moduleStore.GetModule(ctx, oldID)
	if err != nil {
		return nil, fmt.Errorf("replace module: %w", err)
	}
	if old == nil {
		return nil, ErrModuleNotFound
	}
	switch {
	case old.RevokedAt != nil:
		return old, ErrModuleRevoked
	case old.CommissionedAt == nil:
		return old, ErrModuleNotCommissioned
	case old.ModuleType != newType:
		// The replacement takes over the old module's door or location,
		// which only fits hardware running the same firmware variant.
		return old, ErrModuleTypeMismatch
	}
	repl, err := s.moduleStore.GetModule(ctx, newID)
	if err != nil {
		return old, fmt.Errorf("replace module: %w", err)
	}
	if repl == nil {
		return old, ErrModuleNotFound
	}
	if repl.CommissionedAt != nil || repl.RevokedAt != nil {
		return old, ErrReplacementNotDiscovered
	}
	if err := s.moduleStore.ReplaceModule(ctx, oldID, newID); err != nil {
		return old, fmt.Errorf("replace module: %w", err)
	}
	return old, nil
}

// ── Credential hashing ───────────────────────────────────────────────────────

// HashCardUID computes the canonical credential hash for storage and lookup.
// Algorithm: HMAC-SHA256(secret, rawUID) when secret is non-empty; SHA-256(rawUID) otherwise.
// Input: rawUID must be the raw RFID UID bytes (e.g. {0x04, 0xA3, 0x2B, 0x1C}) — not a
// formatted string.  Use ParseCardUID to convert a colon-hex string first.
// This is the sole server-side hashing function; every enrollment and lookup path calls it.
func HashCardUID(rawUID []byte, secret []byte) []byte {
	if len(secret) > 0 {
		mac := hmac.New(sha256.New, secret)
		mac.Write(rawUID)
		return mac.Sum(nil)
	}
	h := sha256.Sum256(rawUID)
	return h[:]
}

// ── Doors ───────────────────────────────────────────────────────────────────

// RegisterDoor creates a door.
func (s *AdminService) RegisterDoor(ctx context.Context, req types.RegisterDoorRequest, actorUUID string) (*types.DoorInfo, error) {
	var info *types.DoorInfo
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		info, err = s.registerDoor(ctx, req)
		return err
	}, func(err error) []store.AuditEntry {
		return []store.AuditEntry{adminEntry(actorUUID, ActionDoorRegister, "door", req.DoorID, err,
			map[string]any{"name": strings.TrimSpace(req.Name)})}
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

func (s *AdminService) registerDoor(ctx context.Context, req types.RegisterDoorRequest) (*types.DoorInfo, error) {
	doorID := strings.TrimSpace(req.DoorID)
	if doorID == "" {
		return nil, ErrDoorIDRequired
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, ErrDoorNameRequired
	}

	if err := s.moduleStore.RegisterDoor(ctx, doorID, name, req.Location); err != nil {
		if errors.Is(err, store.ErrDoorIDTaken) {
			return nil, err
		}
		return nil, fmt.Errorf("register door: %w", err)
	}

	return &types.DoorInfo{
		DoorID:    doorID,
		Name:      name,
		Location:  req.Location,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

func (s *AdminService) ListDoors(ctx context.Context) ([]types.DoorInfo, error) {
	recs, err := s.moduleStore.ListDoors(ctx)
	if err != nil {
		return nil, err
	}

	infos := make([]types.DoorInfo, len(recs))
	for i := range recs {
		infos[i] = doorRecordToInfo(&recs[i])
	}
	return infos, nil
}

// GetDoor returns one door, retired or not.
func (s *AdminService) GetDoor(ctx context.Context, doorID string) (*types.DoorInfo, error) {
	rec, err := s.moduleStore.GetDoor(ctx, strings.TrimSpace(doorID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrDoorNotFound
		}
		return nil, err
	}
	info := doorRecordToInfo(rec)
	return &info, nil
}

// RetireDoor permanently retires a door. Allowed only once no active module
// is bound to it; every active grant on the door is revoked in the same
// transaction and kept as history. The door ID is never reused.
func (s *AdminService) RetireDoor(ctx context.Context, doorID, actorUUID string) (int, error) {
	var (
		n       int
		demoted []string
	)
	err := audited(ctx, s.auditStore, func(ctx context.Context) error {
		var err error
		n, demoted, err = s.retireDoor(ctx, doorID, actorUUID)
		return err
	}, func(err error) []store.AuditEntry {
		var details map[string]any
		if err == nil {
			details = map[string]any{"revoked_grants": n}
		}
		es := []store.AuditEntry{adminEntry(actorUUID, ActionDoorRetire, "door", doorID, err, details)}
		if err != nil {
			return es
		}
		// A credential waiting for its first scan that lost its only door goes
		// back to waiting for one.
		for _, m := range demoted {
			es = append(es, credentialStateEntry(actorUUID, m,
				store.CredentialStatePendingPermission, store.CredentialStateCreated, stateWhyDoorRetired))
		}
		return es
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (s *AdminService) retireDoor(ctx context.Context, doorID, actorUUID string) (int, []string, error) {
	doorID = strings.TrimSpace(doorID)
	if doorID == "" {
		return 0, nil, ErrDoorIDRequired
	}
	n, demoted, err := s.moduleStore.RetireDoor(ctx, doorID, actorUUID)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			return 0, nil, ErrDoorNotFound
		case errors.Is(err, store.ErrDoorRetired), errors.Is(err, store.ErrDoorHasActiveModules):
			return 0, nil, err
		}
		return 0, nil, fmt.Errorf("retire door: %w", err)
	}
	return n, demoted, nil
}

// ── helpers ─────────────────────────────────────────────────────────────────

func deriveModuleStatus(rec *store.ModuleRecord) types.ModuleStatus {
	if rec.RevokedAt != nil {
		return types.ModuleStatusRevoked
	}
	if rec.CommissionedAt == nil {
		return types.ModuleStatusDiscovered
	}
	return types.ModuleStatusActive
}

func moduleRecordToInfo(rec *store.ModuleRecord) *types.ModuleInfo {
	if rec == nil {
		return nil
	}
	info := &types.ModuleInfo{
		ModuleID:      rec.ModuleID,
		DoorID:        rec.DoorID,
		DisplayName:   rec.DisplayName,
		Location:      rec.Location,
		ModuleType:    string(rec.ModuleType),
		Status:        deriveModuleStatus(rec),
		Enabled:       rec.Enabled,
		Commissioned:  rec.CommissionedAt != nil,
		LastIP:        rec.LastIP,
		LastFWVersion: rec.LastFWVersion,
		LastWiFiRSSI:  rec.LastWiFiRSSI,
		CreatedAt:     rec.CreatedAt.Format(time.RFC3339),
	}
	if rec.CommissionedAt != nil {
		info.CommissionedAt = rec.CommissionedAt.Format(time.RFC3339)
	} else if t, ok := ModuleTypeFromID(rec.ModuleID); ok {
		// A discovered module's row carries the column default; its ID says
		// what it really is, and is the type it will be commissioned as.
		info.ModuleType = string(t)
	}
	if rec.RevokedAt != nil {
		info.RevokedAt = rec.RevokedAt.Format(time.RFC3339)
	}
	if rec.LastSeenAt != nil {
		info.LastSeenAt = rec.LastSeenAt.Format(time.RFC3339)
		info.LastSeenTime = rec.LastSeenAt
	}
	return info
}

func doorRecordToInfo(rec *store.DoorRecord) types.DoorInfo {
	info := types.DoorInfo{
		DoorID:    rec.DoorID,
		Name:      rec.Name,
		Location:  rec.Location,
		Retired:   rec.RetiredAt != nil,
		CreatedAt: rec.CreatedAt.Format(time.RFC3339),
	}
	if rec.RetiredAt != nil {
		info.RetiredAt = rec.RetiredAt.Format(time.RFC3339)
	}
	return info
}
