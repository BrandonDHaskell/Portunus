package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// ExpiryWorker periodically moves credentials through the lifecycle
// (docs/credential_lifecycle_plan.md §4.5):
//   - Hard deadline: active or pending credentials whose expires_at_ms has passed
//     become inactive (hard_expiry).
//   - Inactivity: active or pending credentials with no successful scan within
//     inactivity_limit_days, counted from the later of their last scan and
//     entering their state, become inactive (inactivity).
//   - Archive: credentials inactive for archiveAfterDays are archived, and their
//     grants revoked.
//   - Stale created: credentials still waiting for a door pendingTTLDays after
//     being created are archived.
//
// Modeled after HeartbeatPruner.
type ExpiryWorker struct {
	store            store.CredentialStore
	auditStore       store.AuditStore // may be nil; audit writes are best-effort
	interval         time.Duration
	pendingTTLDays   int
	archiveAfterDays int
	logger           *log.Logger
	integrity        *IntegrityMonitor // contradictory records; nil only logs
	bg               bgLoop
}

// SetIntegrityMonitor attaches the monitor that counts the contradictory
// records each sweep settles (see RepairArchiveMismatches).
func (w *ExpiryWorker) SetIntegrityMonitor(m *IntegrityMonitor) { w.integrity = m }

// ExpiryWorkerConfig holds configuration for NewExpiryWorker.
type ExpiryWorkerConfig struct {
	// IntervalMinutes is how often the worker runs. Defaults to 60.
	IntervalMinutes int
	// PendingTTLDays is how many days a credential may wait for a door (state
	// created) before it is archived. 0 disables the sweep.
	PendingTTLDays int
	// ArchiveAfterDays is how many days a credential stays inactive before it is
	// archived. 0 disables the sweep.
	ArchiveAfterDays int
}

// NewExpiryWorker creates a worker but does not start it.
// Call Start to begin the background loop.
func NewExpiryWorker(s store.CredentialStore, audit store.AuditStore, cfg ExpiryWorkerConfig, logger *log.Logger) *ExpiryWorker {
	interval := time.Duration(cfg.IntervalMinutes) * time.Minute
	if interval <= 0 {
		interval = 60 * time.Minute
	}
	return &ExpiryWorker{
		store:            s,
		auditStore:       audit,
		interval:         interval,
		pendingTTLDays:   max(cfg.PendingTTLDays, 0),
		archiveAfterDays: max(cfg.ArchiveAfterDays, 0),
		logger:           logger,
	}
}

// Start begins the background expiry loop. Runs an immediate sweep on startup,
// then repeats on the configured interval. The loop exits when ctx is cancelled
// or Stop is called.
func (w *ExpiryWorker) Start(ctx context.Context) {
	if !w.bg.start(ctx, w.loop) {
		return
	}
	w.logger.Printf("expiry worker started (interval=%dm, pendingTTL=%dd, archiveAfter=%dd)",
		int(w.interval.Minutes()), w.pendingTTLDays, w.archiveAfterDays)
}

// Stop signals the worker to exit and waits for it to finish.
func (w *ExpiryWorker) Stop() {
	w.bg.stop()
}

func (w *ExpiryWorker) loop(ctx context.Context) {

	w.sweep(ctx)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.sweep(ctx)
		}
	}
}

func (w *ExpiryWorker) sweep(ctx context.Context) {
	now := time.Now().UTC()

	inactive, err := w.store.InactivateByHardDeadline(ctx, now)
	if err != nil {
		w.logger.Printf("expiry worker: hard-deadline sweep error: %v", err)
	} else if len(inactive) > 0 {
		w.logger.Printf("expiry worker: %d credential(s) inactive by hard deadline", len(inactive))
		w.auditExpiry(ctx, inactive, "hard_deadline")
	}

	inactive, err = w.store.InactivateByInactivity(ctx, now)
	if err != nil {
		w.logger.Printf("expiry worker: inactivity sweep error: %v", err)
	} else if len(inactive) > 0 {
		w.logger.Printf("expiry worker: %d credential(s) inactive by inactivity", len(inactive))
		w.auditExpiry(ctx, inactive, "inactivity")
	}

	w.repairArchiveMismatches(ctx, now)

	if w.archiveAfterDays > 0 {
		archived, err := w.store.ArchiveInactive(ctx, now, w.archiveAfterDays)
		if err != nil {
			w.logger.Printf("expiry worker: archive sweep error: %v", err)
		} else if len(archived) > 0 {
			w.logger.Printf("expiry worker: archived %d inactive credential(s)", len(archived))
			for _, m := range archived {
				writeAudit(ctx, w.auditStore, store.AuditEntry{
					Action:       ActionCredentialArchive,
					ResourceType: "credential",
					ResourceID:   m,
					Result:       "success",
					Details:      auditDetails(map[string]any{"reason": "inactive_threshold", "after_days": w.archiveAfterDays}),
				})
			}
		}
	}

	if w.pendingTTLDays == 0 {
		return
	}

	archived, err := w.store.ArchiveStaleCreated(ctx, now, w.pendingTTLDays)
	if err != nil {
		w.logger.Printf("expiry worker: stale-created sweep error: %v", err)
		return
	}
	if archived == 0 {
		return
	}
	w.logger.Printf("expiry worker: archived %d credential(s) that never got a door", archived)
	if w.auditStore != nil {
		entry := store.AuditEntry{
			ActorType:    store.ActorTypeSystem,
			Action:       ActionArchiveStalePending,
			ResourceType: "credentials",
			Details:      fmt.Sprintf(`{"count":%d,"ttl_days":%d}`, archived, w.pendingTTLDays),
			Result:       "success",
		}
		if err := w.auditStore.RecordAuditEntry(ctx, entry); err != nil {
			w.logger.Printf("expiry worker: audit write error: %v", err)
		}
	}
}

// repairArchiveMismatches settles records that contradict themselves about
// being archived as archived (audit Q6), raises each one, and audits the
// change it made.
func (w *ExpiryWorker) repairArchiveMismatches(ctx context.Context, now time.Time) {
	found, err := w.store.RepairArchiveMismatches(ctx, now)
	if err != nil {
		w.logger.Printf("expiry worker: archive consistency sweep error: %v", err)
		return
	}
	for _, m := range found {
		if m.DoorID == "" {
			w.integrity.Record(w.logger, "credential "+m.CredentialID+" was "+string(m.WasState)+
				" with an archive never restored; archived again")
			writeAudit(ctx, w.auditStore, store.AuditEntry{
				Action:       ActionCredentialArchive,
				ResourceType: "credential",
				ResourceID:   m.CredentialID,
				Details:      auditDetails(map[string]any{"reason": "inconsistent_record", "was_state": string(m.WasState)}),
			})
			continue
		}
		w.integrity.Record(w.logger, "archived credential "+m.CredentialID+" held an active grant on door "+m.DoorID+"; revoked")
		writeAudit(ctx, w.auditStore, store.AuditEntry{
			Action:       ActionDoorGrantRevoked,
			ResourceType: "door_grant",
			ResourceID:   m.DoorID,
			Details:      auditDetails(map[string]any{"credential_id": m.CredentialID, "door_id": m.DoorID, "via": "inconsistent_record"}),
		})
	}
}

// auditExpiry records each credential deactivated automatically, so every loss
// of access shows up in the audit log, and in that credential's History, not
// only admin actions.
func (w *ExpiryWorker) auditExpiry(ctx context.Context, credentials []string, reason string) {
	for _, m := range credentials {
		writeAudit(ctx, w.auditStore, store.AuditEntry{
			Action:       ActionCredentialExpire,
			ResourceType: "credential",
			ResourceID:   m,
			Details:      auditDetails(map[string]any{"reason": reason}),
		})
	}
}
