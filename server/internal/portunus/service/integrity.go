package service

import (
	"log"
	"sync"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// IntegrityMonitor counts records found contradicting themselves, such as a
// credential that is not archived but carries an archive with no later
// restore. These should never happen: each one is logged at ERROR, counted,
// and shown on /admin/v1/health until the server restarts, and the record is
// treated as archived (audit Q6). Safe for concurrent use; a nil monitor
// only logs.
type IntegrityMonitor struct {
	mu     sync.Mutex
	total  int
	last   time.Time
	detail string
}

// IntegritySnapshot is the monitor's state for the health endpoint.
type IntegritySnapshot struct {
	Errors     int        `json:"errors"`
	LastError  *time.Time `json:"last_error,omitempty"`
	LastDetail string     `json:"last_detail,omitempty"`
}

// NewIntegrityMonitor returns an empty monitor.
func NewIntegrityMonitor() *IntegrityMonitor { return &IntegrityMonitor{} }

// Record logs and counts one contradiction.
func (m *IntegrityMonitor) Record(logger *log.Logger, detail string) {
	if logger == nil {
		logger = log.Default()
	}
	logger.Printf("ERROR integrity: %s", detail)
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.total++
	m.last = time.Now().UTC()
	m.detail = detail
}

// Snapshot returns the count and the most recent contradiction.
func (m *IntegrityMonitor) Snapshot() IntegritySnapshot {
	if m == nil {
		return IntegritySnapshot{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := IntegritySnapshot{Errors: m.total, LastDetail: m.detail}
	if !m.last.IsZero() {
		t := m.last
		s.LastError = &t
	}
	return s
}

// archiveMismatch reports how c contradicts itself about being archived, or
// "" when it does not: a credential in any other state whose most recent
// archive was never followed by a restore.
func archiveMismatch(c *store.CredentialRecord) string {
	if c.State == store.CredentialStateArchived || c.ArchivedAt == nil {
		return ""
	}
	if c.RestoredAt != nil && !c.RestoredAt.Before(*c.ArchivedAt) {
		return ""
	}
	return "credential " + c.CredentialID + " is " + string(c.State) +
		" but was archived at " + c.ArchivedAt.Format(time.RFC3339) + " and never restored"
}
