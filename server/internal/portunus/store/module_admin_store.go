package store

import (
	"context"
	"time"
)

// ModuleType is the server-set classification of a commissioned module.
type ModuleType string

const (
	// ModuleTypeACU is an Access Control Unit: a door unit that runs the
	// access decision and writes access_events.
	ModuleTypeACU ModuleType = "access_control_unit"
	// ModuleTypePEU is a Provisioning & Enrollment Unit: an enrolment console
	// that drives the two-scan provisioning flow.
	ModuleTypePEU ModuleType = "provisioning_enrollment_unit"
)

// ModuleRecord represents a full row from the modules table.
type ModuleRecord struct {
	ModuleID       string
	DoorID         string
	DisplayName    string
	Location       string // human description of where a PEU is; empty for ACUs
	ModuleType     ModuleType
	Enabled        bool
	CommissionedAt *time.Time
	RevokedAt      *time.Time
	LastSeenAt     *time.Time
	LastIP         string
	LastFWVersion  string
	LastWiFiRSSI   *int
	CreatedAt      time.Time
}

// DoorRecord represents a row in the doors table.
type DoorRecord struct {
	DoorID    string
	Name      string
	Location  string
	CreatedAt time.Time
	RetiredAt *time.Time
}

// ModuleDetails are the human-facing fields of a module, the only ones that
// can change after commissioning.
type ModuleDetails struct {
	DisplayName string
	Location    string
}

// ModuleAdminStore extends DeviceStore with admin operations. Modules and
// doors are never deleted, so an ID can never come back.
type ModuleAdminStore interface {
	ModulePager

	// CommissionModule commissions a discovered module (one that has
	// reported in but was never commissioned or revoked) with its fixed type
	// and door. doorID is empty for a PEU. Returns ErrNotFound,
	// ErrModuleAlreadyCommissioned or ErrModuleRevoked otherwise.
	CommissionModule(ctx context.Context, moduleID, doorID string, details ModuleDetails, moduleType ModuleType) error

	// UpdateModuleDetails changes a module's display name and location and
	// returns the previous values. Returns ErrNotFound or ErrModuleRevoked.
	UpdateModuleDetails(ctx context.Context, moduleID string, details ModuleDetails) (ModuleDetails, error)

	// ReplaceModule swaps hardware in one transaction: newID, a discovered
	// module, is commissioned with oldID's door (or location), type and
	// display name, then oldID is revoked. Nothing is rebound: oldID keeps
	// its door for history. Errors: ErrNotFound, ErrModuleNotCommissioned or
	// ErrModuleRevoked for oldID; ErrModuleAlreadyCommissioned or
	// ErrModuleRevoked for newID. Any failure leaves both unchanged.
	ReplaceModule(ctx context.Context, oldID, newID string) error

	// RevokeModule permanently revokes a module (sets revoked_at_ms,
	// enabled=0). Returns ErrNotFound or ErrModuleRevoked.
	RevokeModule(ctx context.Context, moduleID string) error

	// GetModule returns a single module by ID. Returns nil if not found.
	GetModule(ctx context.Context, moduleID string) (*ModuleRecord, error)

	// ListModules returns all modules.
	ListModules(ctx context.Context) ([]ModuleRecord, error)

	// RegisterDoor creates a door. Returns ErrDoorIDTaken if the ID has ever
	// been used, including by a retired door.
	RegisterDoor(ctx context.Context, doorID, name, location string) error

	// GetDoor returns a single door by ID, or ErrNotFound.
	GetDoor(ctx context.Context, doorID string) (*DoorRecord, error)

	// ListDoors returns all doors, retired ones included.
	ListDoors(ctx context.Context) ([]DoorRecord, error)

	// RetireDoor permanently retires a door and revokes every active grant on
	// it (revoked_reason door_retired), in one transaction, returning how many
	// grants were revoked and the pending_permission_assignment credentials it
	// left with no door, who move back to created (sorted). Returns
	// ErrNotFound, ErrDoorRetired, or ErrDoorHasActiveModules while a
	// commissioned, unrevoked module is bound to it.
	RetireDoor(ctx context.Context, doorID, actorUUID string) (revokedGrants int, demoted []string, err error)
}
