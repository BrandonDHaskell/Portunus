package store

import (
	"context"
	"time"
)

// AccessEventRecord captures a single access decision for the audit log.
type AccessEventRecord struct {
	// ID and DoorID are filled on read; RecordEvent ignores them (the door is
	// resolved from the module's binding at insert time).
	ID       int64
	DoorID   string
	ModuleID string
	// CredentialID is the credential whose credential matched, granted or denied;
	// "" when no credential was identified (unknown card, unknown module, ...).
	CredentialID   string
	ReceivedAt     time.Time
	RequestedAt    *time.Time // optional device-reported timestamp
	DoorClosed     *bool
	CredentialHash []byte // SHA-256 of the credential
	Granted        bool
	Reason         string
	DecidedAt      time.Time
}

// AccessEventStore persists access decisions as an append-only audit log.
type AccessEventStore interface {
	RecordEvent(ctx context.Context, rec AccessEventRecord) error
	// ListEventsByCredential returns the most recent events for the given
	// credential hash, newest-first, capped at limit rows.
	ListEventsByCredential(ctx context.Context, credentialHash []byte, limit int) ([]AccessEventRecord, error)
}

// AccessEventFilter selects access events. The zero value selects all; set
// fields combine with AND.
type AccessEventFilter struct {
	Granted      *bool     // nil: both granted and denied
	Since        time.Time // zero: no lower bound; otherwise received at or after
	Until        time.Time // zero: no upper bound; otherwise received before
	DoorID       string
	ModuleID     string
	CredentialID string
	Reason       string
	// Before is a keyset cursor: only events with a smaller access_event_id,
	// that is, recorded earlier. 0 starts at the newest.
	Before int64
	Limit  int // ListEvents only; 0 or less means 50
}

// AccessEventReader lists and counts recorded access decisions, newest first.
// It is separate from AccessEventStore so the decision path does not depend on
// reads it never makes.
type AccessEventReader interface {
	ListEvents(ctx context.Context, f AccessEventFilter) ([]AccessEventRecord, error)
	CountEvents(ctx context.Context, f AccessEventFilter) (int, error)
}
