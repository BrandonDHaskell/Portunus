package types

import "time"

// AuditLogEntry is one audit entry ready to display: the actor's username
// and the resource's name are resolved where they can be.
type AuditLogEntry struct {
	ID         string    `json:"id"`
	OccurredAt time.Time `json:"occurred_at"`

	ActorUUID     string `json:"actor_uuid,omitempty"`
	ActorType     string `json:"actor_type"`               // admin, member or system
	ActorUsername string `json:"actor_username,omitempty"` // for an admin actor

	Action       string `json:"action"`
	ResourceType string `json:"resource_type,omitempty"`
	ResourceID   string `json:"resource_id,omitempty"`
	ResourceName string `json:"resource_name,omitempty"` // door or role name, module display name, member label, username

	// MemberUUID and MemberLabel name the member a door grant entry is
	// about (its resource is the door; the member is in Details).
	MemberUUID  string `json:"member_uuid,omitempty"`
	MemberLabel string `json:"member_label,omitempty"`

	Result  string `json:"result"`
	Details string `json:"details,omitempty"` // as recorded: JSON for most actions, plain text for some older ones
	IP      string `json:"ip_address,omitempty"`
}

// AuditCursor is a position in the audit log's newest-first order.
type AuditCursor struct {
	OccurredAtMS int64
	ID           string
}

// AuditLogQuery selects audit entries; set fields combine with AND.
type AuditLogQuery struct {
	ActorUUID string
	Action    string
	// ResourceType and ResourceID match the entry's resource. "member"
	// also matches the expiry worker's "member_access" entries.
	ResourceType string
	ResourceID   string
	// SubjectKind and SubjectID select a History panel's entries, which
	// include more than the resource (see store.AuditSubject).
	SubjectKind string
	SubjectID   string
	Result      string    // success or failure; "" for both
	Since       time.Time // inclusive
	Until       time.Time // exclusive
	Before      *AuditCursor
	Limit       int // 1 to 200; 0 means 50
}

// AuditLogPage is one page, newest first. Next is the cursor for the next
// (older) page, or nil on the last page.
type AuditLogPage struct {
	Entries []AuditLogEntry
	Next    *AuditCursor
}
