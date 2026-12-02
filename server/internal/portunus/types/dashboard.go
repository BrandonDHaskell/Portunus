package types

import "time"

// ModuleState is a commissioned module's overall condition on the dashboard.
type ModuleState string

// Ordered from most to least urgent; the dashboard lists modules in this order.
const (
	// ModuleStateSignatureFailing: requests claiming this module failed HMAC
	// verification after its last verified contact. Its NVS secret most
	// likely differs from the server's, so it cannot be heard from at all.
	ModuleStateSignatureFailing ModuleState = "signature_failing"
	// ModuleStateStale: last contact was longer ago than the stale threshold.
	ModuleStateStale ModuleState = "stale"
	// ModuleStateFault: in contact, but reporting its reader or strike not OK.
	ModuleStateFault ModuleState = "fault"
	// ModuleStateNeverSeen: commissioned but has never made verified contact.
	ModuleStateNeverSeen ModuleState = "never_seen"
	ModuleStateOK        ModuleState = "ok"
)

// ModuleHealth is one commissioned, non-revoked module's row on the dashboard.
type ModuleHealth struct {
	ModuleID    string
	ModuleType  string
	DisplayName string
	DoorID      string // empty for a provisioning console
	Location    string // where a provisioning console is
	State       ModuleState

	// LastSeenAt is the last verified heartbeat or access request; nil if never.
	LastSeenAt *time.Time

	// Health from the latest stored heartbeat (HealthAt). Nil flags were not
	// reported, which is not the same as false. All nil when no heartbeat is
	// stored (never seen, or older than heartbeat retention).
	HealthAt      *time.Time
	ReaderOK      *bool
	StrikeOK      *bool
	DoorClosed    *bool
	DroppedEvents *int64

	// SignatureFailures counts failed verifications, when State is
	// ModuleStateSignatureFailing.
	SignatureFailures int64
}

// AccessEvent is a recorded door decision, for display.
type AccessEvent struct {
	ID         int64
	ModuleID   string
	DoorID     string
	ReceivedAt time.Time
	Granted    bool
	Reason     string
}
