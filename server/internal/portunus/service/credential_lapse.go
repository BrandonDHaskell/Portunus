package service

import (
	"context"
	"log"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// credentialLapse reports why c has lapsed at now (hard expiry first, then
// inactivity), or InactiveReasonNone. It mirrors the expiry sweep's SQL in
// store/sqlite, so a scan denies exactly the credentials the next sweep would
// move to inactive. Only active and pending credentials can lapse.
func credentialLapse(c *store.CredentialRecord, now time.Time) store.InactiveReason {
	if c.State != store.CredentialStateActive && c.State != store.CredentialStatePendingPermission {
		return store.InactiveReasonNone
	}
	// The database keeps milliseconds; compare at the same resolution.
	now = now.Truncate(time.Millisecond)
	if c.ExpiresAt != nil && !c.ExpiresAt.After(now) {
		return store.InactiveReasonHardExpiry
	}
	if c.InactivityLimitDays != nil {
		from := c.StateChangedAt
		if c.LastAccessAt != nil && c.LastAccessAt.After(from) {
			from = *c.LastAccessAt
		}
		if !from.Add(time.Duration(*c.InactivityLimitDays) * 24 * time.Hour).After(now) {
			return store.InactiveReasonInactivity
		}
	}
	return store.InactiveReasonNone
}

// inactivateLapsed records a lapse found at scan time: it moves the credential
// to inactive with the sweep's own guarded statement and audits it as the
// sweep does. The caller has already denied; a failed write is only logged,
// and the next sweep retries it.
func inactivateLapsed(ctx context.Context, cs store.CredentialStore, as store.AuditStore,
	logger *log.Logger, credentialID string, now time.Time,
) {
	reason, err := cs.InactivateIfLapsed(ctx, credentialID, now)
	if err != nil {
		if logger != nil {
			logger.Printf("WARN inactivate lapsed credential %s: %v", credentialID, err)
		}
		return
	}
	if reason == store.InactiveReasonNone {
		// Already moved by the sweep or another scan, which audited it.
		return
	}
	writeAudit(ctx, as, store.AuditEntry{
		Action:       ActionCredentialExpire,
		ResourceType: "credential",
		ResourceID:   credentialID,
		Result:       "success",
		Details:      auditDetails(map[string]any{"reason": expireAuditReason(reason), "via": "scan"}),
	})
}

// expireAuditReason names a lapse in credential.expire audit details, as the
// sweep always has.
func expireAuditReason(r store.InactiveReason) string {
	if r == store.InactiveReasonHardExpiry {
		return "hard_deadline"
	}
	return string(r)
}
