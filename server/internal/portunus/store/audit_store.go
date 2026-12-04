package store

import (
	"context"
	"time"
)

// ActorType identifies what kind of principal performed an audited action.
type ActorType string

const (
	ActorTypeAdmin      ActorType = "admin"
	ActorTypeCredential ActorType = "credential"
	ActorTypeSystem     ActorType = "system"
	// ActorTypeCLI is a host command such as admin reset-password, run with
	// no console session; its details name the OS user and host.
	ActorTypeCLI ActorType = "cli"
)

// AuditEntry is one row in audit_log. ID and OccurredAt are filled by the
// store if left zero. ActorUUID is empty for system actions. Details is a
// free-form JSON string with action-specific context.
type AuditEntry struct {
	ID           string
	OccurredAt   time.Time
	ActorUUID    string
	ActorType    ActorType
	Action       string
	ResourceType string
	ResourceID   string
	Details      string
	IPAddress    string
	Result       string // "success" or "failure"; defaults to "success"
}

// AuditStore writes and reads the audit_log table.
type AuditStore interface {
	// RecordAuditEntry appends one audit row. Best-effort: callers must not
	// fail the primary operation when this returns an error.
	RecordAuditEntry(ctx context.Context, e AuditEntry) error

	// ListAuditEntries returns recent entries, newest first, capped by limit.
	ListAuditEntries(ctx context.Context, limit int) ([]AuditEntry, error)
}

// AuditSubject names the thing an audit History panel is about. Its entries
// are not only those with it as the resource: a credential's door grants are
// recorded against the door, with the credential in the details.
type AuditSubject struct {
	Kind string // one of the AuditSubject* constants
	ID   string
}

// Audit History subjects.
const (
	AuditSubjectCredential = "credential" // its entries, and door grants naming it
	AuditSubjectDoor       = "door"       // its entries, and grants on it
	AuditSubjectModule     = "module"
	AuditSubjectAdminUser  = "admin_user"
	AuditSubjectRole       = "role"
)

// AuditCursor is a keyset position in newest-first order: entries strictly
// older than (OccurredAt, ID). Time orders the entries and the ID breaks
// ties: new IDs are UUIDv7, so same-millisecond entries keep their write
// order; older v4 IDs tie-break arbitrarily but stably.
type AuditCursor struct {
	OccurredAtMS int64
	ID           string
}

// AuditFilter selects audit entries; set fields combine with AND.
type AuditFilter struct {
	ActorUUID     string
	Action        string
	ResourceTypes []string // any of these; empty: any type
	ResourceID    string
	Subject       *AuditSubject
	Result        string    // "success" or "failure"; "" for both
	Since         time.Time // inclusive; zero: unbounded
	Until         time.Time // exclusive; zero: unbounded
	Before        *AuditCursor
	Limit         int // 0 or less means 50
}

// AuditReader lists audit entries, newest first.
type AuditReader interface {
	ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error)
}
