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
// sweep does, in the same write. The caller has already denied; a failed write is only logged,
// and the next sweep retries it.
func inactivateLapsed(ctx context.Context, cs store.CredentialStore, as store.AuditStore,
	logger *log.Logger, credentialID string, now time.Time,
) {
	var reason store.InactiveReason
	err := audited(ctx, as, func(ctx context.Context) error {
		var err error
		reason, err = cs.InactivateIfLapsed(ctx, credentialID, now)
		return err
	}, func(err error) []store.AuditEntry {
		if err != nil || reason == store.InactiveReasonNone {
			// A failed write changed nothing; no lapse means the sweep or
			// another scan already moved it, and audited that.
			return nil
		}
		return []store.AuditEntry{{
			Action:       ActionCredentialExpire,
			ResourceType: "credential",
			ResourceID:   credentialID,
			Details:      auditDetails(map[string]any{"reason": expireAuditReason(reason), "via": "scan"}),
		}}
	})
	if err != nil && logger != nil {
		logger.Printf("WARN inactivate lapsed credential %s: %v", credentialID, err)
	}
}

// expireAuditReason names a lapse in credential.expire audit details, as the
// sweep always has.
func expireAuditReason(r store.InactiveReason) string {
	if r == store.InactiveReasonHardExpiry {
		return "hard_deadline"
	}
	return string(r)
}
