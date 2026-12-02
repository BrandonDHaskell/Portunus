package types

import "time"

// AccessLogEntry is one recorded door decision, ready to display: the door's
// name and the member's label are resolved. It never carries the credential
// hash.
type AccessLogEntry struct {
	ID          int64     `json:"id"`
	ReceivedAt  time.Time `json:"received_at"`
	DoorID      string    `json:"door_id,omitempty"`
	DoorName    string    `json:"door_name,omitempty"`
	ModuleID    string    `json:"module_id"`
	MemberUUID  string    `json:"member_uuid,omitempty"`
	MemberLabel string    `json:"member_label,omitempty"`
	Granted     bool      `json:"granted"`
	Reason      string    `json:"reason"`
}

// AccessLogQuery selects access log entries; set fields combine with AND.
type AccessLogQuery struct {
	DoorID     string
	ModuleID   string
	MemberUUID string
	Reason     string
	Granted    *bool     // nil: both
	Since      time.Time // inclusive; zero: unbounded
	Until      time.Time // exclusive; zero: unbounded
	Before     int64     // keyset cursor: entries older than this id; 0: newest
	Limit      int       // 1 to 200; 0 means 50
}

// AccessLogPage is one page of entries, newest first. NextBefore is the
// cursor for the next (older) page, or 0 when this is the last.
type AccessLogPage struct {
	Entries    []AccessLogEntry
	NextBefore int64
}
