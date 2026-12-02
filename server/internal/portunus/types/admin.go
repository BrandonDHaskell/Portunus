package types

import "time"

// ── Module admin types ──────────────────────────────────────────────────────

// ModuleStatus is the derived lifecycle state of a module, computed from the
// enabled, commissioned_at_ms, and revoked_at_ms columns.
//
//	discovered — seen by the server (auto-created on first heartbeat) but never
//	             commissioned by an admin. The device is not trusted.
//	active     — commissioned, enabled, and not revoked. The device is trusted
//	             and access decisions are made for its requests.
//	revoked    — explicitly revoked by an admin. The device is no longer trusted
//	             regardless of the enabled flag.
type ModuleStatus string

const (
	ModuleStatusDiscovered ModuleStatus = "discovered"
	ModuleStatusActive     ModuleStatus = "active"
	ModuleStatusRevoked    ModuleStatus = "revoked"
)

// CommissionModuleRequest commissions a discovered module. The module ID
// comes from the route. An ACU needs a door; a PEU has no door and needs a
// location instead. The door and type are fixed from then on.
type CommissionModuleRequest struct {
	DoorID      string `json:"door_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Location    string `json:"location,omitempty"`
	ModuleType  string `json:"module_type,omitempty"`
}

// UpdateModuleDetailsRequest changes the human-facing fields of a module.
type UpdateModuleDetailsRequest struct {
	DisplayName string `json:"display_name"`
	Location    string `json:"location"`
}

type ModuleInfo struct {
	ModuleID       string       `json:"module_id"`
	DoorID         string       `json:"door_id,omitempty"`
	DisplayName    string       `json:"display_name,omitempty"`
	Location       string       `json:"location,omitempty"`
	ModuleType     string       `json:"module_type"`
	Status         ModuleStatus `json:"status"`
	Enabled        bool         `json:"enabled"`
	Commissioned   bool         `json:"commissioned"`
	CommissionedAt string       `json:"commissioned_at,omitempty"`
	RevokedAt      string       `json:"revoked_at,omitempty"`
	LastSeenAt     string       `json:"last_seen_at,omitempty"`
	// LastSeenTime is LastSeenAt as a time, for display; nil if never seen.
	LastSeenTime  *time.Time `json:"-"`
	LastIP        string     `json:"last_ip,omitempty"`
	LastFWVersion string     `json:"last_fw_version,omitempty"`
	LastWiFiRSSI  *int       `json:"last_wifi_rssi,omitempty"`
	CreatedAt     string     `json:"created_at"`
}

type ListModulesResponse struct {
	OK      bool         `json:"ok"`
	Modules []ModuleInfo `json:"modules"`
}

// ── Door admin types ────────────────────────────────────────────────────────

type RegisterDoorRequest struct {
	DoorID   string `json:"door_id"`
	Name     string `json:"name"`
	Location string `json:"location,omitempty"`
}

type DoorInfo struct {
	DoorID    string `json:"door_id"`
	Name      string `json:"name"`
	Location  string `json:"location,omitempty"`
	Retired   bool   `json:"retired"`
	RetiredAt string `json:"retired_at,omitempty"`
	CreatedAt string `json:"created_at"`
}

// RetireDoorResponse reports a permanent door retirement.
type RetireDoorResponse struct {
	OK            bool   `json:"ok"`
	DoorID        string `json:"door_id"`
	RevokedGrants int    `json:"revoked_grants"`
}

type ListDoorsResponse struct {
	OK    bool       `json:"ok"`
	Doors []DoorInfo `json:"doors"`
}
