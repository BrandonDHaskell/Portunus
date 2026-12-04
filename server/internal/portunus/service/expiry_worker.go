package service

import (
	"context"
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

	w.inactivate(ctx, "hard-deadline", "hard_deadline", func(ctx context.Context) ([]string, error) {
		return w.store.InactivateByHardDeadline(ctx, now)
	})
	w.inactivate(ctx, "inactivity", "inactivity", func(ctx context.Context) ([]string, error) {
		return w.store.InactivateByInactivity(ctx, now)
	})

	w.repairArchiveMismatches(ctx, now)

	if w.archiveAfterDays > 0 {
		var archived []string
		err := audited(ctx, w.auditStore, func(ctx context.Context) error {
			var err error
			archived, err = w.store.ArchiveInactive(ctx, now, w.archiveAfterDays)
			return err
		}, func(err error) []store.AuditEntry {
			if err != nil {
				return nil
			}
			es := make([]store.AuditEntry, 0, len(archived))
			for _, m := range archived {
				es = append(es, store.AuditEntry{
					Action:       ActionCredentialArchive,
					ResourceType: "credential",
					ResourceID:   m,
					Details:      auditDetails(map[string]any{"reason": "inactive_threshold", "after_days": w.archiveAfterDays}),
				})
			}
			return es
		})
		if err != nil {
			w.logger.Printf("expiry worker: archive sweep error: %v", err)
		} else if len(archived) > 0 {
			w.logger.Printf("expiry worker: archived %d inactive credential(s)", len(archived))
		}
	}

	if w.pendingTTLDays == 0 {
		return
	}

	var archived int64
	err := audited(ctx, w.auditStore, func(ctx context.Context) error {
		var err error
		archived, err = w.store.ArchiveStaleCreated(ctx, now, w.pendingTTLDays)
		return err
	}, func(err error) []store.AuditEntry {
		if err != nil || archived == 0 {
			return nil
		}
		return []store.AuditEntry{{
			Action:       ActionArchiveStalePending,
			ResourceType: "credentials",
			Details:      auditDetails(map[string]any{"count": archived, "ttl_days": w.pendingTTLDays}),
		}}
	})
	if err != nil {
		w.logger.Printf("expiry worker: stale-created sweep error: %v", err)
		return
	}
	if archived > 0 {
		w.logger.Printf("expiry worker: archived %d credential(s) that never got a door", archived)
	}
}

// repairArchiveMismatches settles records that contradict themselves about
// being archived as archived (audit Q6), raises each one, and audits the
// change it made in the same write.
func (w *ExpiryWorker) repairArchiveMismatches(ctx context.Context, now time.Time) {
	var found []store.ArchiveMismatch
	err := audited(ctx, w.auditStore, func(ctx context.Context) error {
		var err error
		found, err = w.store.RepairArchiveMismatches(ctx, now)
		return err
	}, func(err error) []store.AuditEntry {
		if err != nil {
			return nil
		}
		es := make([]store.AuditEntry, 0, len(found))
		for _, m := range found {
			if m.DoorID == "" {
				es = append(es, store.AuditEntry{
					Action:       ActionCredentialArchive,
					ResourceType: "credential",
					ResourceID:   m.CredentialID,
					Details:      auditDetails(map[string]any{"reason": "inconsistent_record", "was_state": string(m.WasState)}),
				})
				continue
			}
			es = append(es, store.AuditEntry{
				Action:       ActionDoorGrantRevoked,
				ResourceType: "door_grant",
				ResourceID:   m.DoorID,
				Details:      auditDetails(map[string]any{"credential_id": m.CredentialID, "door_id": m.DoorID, "via": "inconsistent_record"}),
			})
		}
		return es
	})
	if err != nil {
		w.logger.Printf("expiry worker: archive consistency sweep error: %v", err)
		return
	}
	for _, m := range found {
		if m.DoorID == "" {
			w.integrity.Record(w.logger, "credential "+m.CredentialID+" was "+string(m.WasState)+
				" with an archive never restored; archived again")
			continue
		}
		w.integrity.Record(w.logger, "archived credential "+m.CredentialID+" held an active grant on door "+m.DoorID+"; revoked")
	}
}

// inactivate runs one inactivation sweep and records each credential it
// deactivated in the same write, so every loss of access shows up in the
// audit log, and in that credential's History, not only admin actions.
func (w *ExpiryWorker) inactivate(ctx context.Context, what, reason string, sweep func(ctx context.Context) ([]string, error)) {
	var inactive []string
	err := audited(ctx, w.auditStore, func(ctx context.Context) error {
		var err error
		inactive, err = sweep(ctx)
		return err
	}, func(err error) []store.AuditEntry {
		if err != nil {
			return nil
		}
		es := make([]store.AuditEntry, 0, len(inactive))
		for _, m := range inactive {
			es = append(es, store.AuditEntry{
				Action:       ActionCredentialExpire,
				ResourceType: "credential",
				ResourceID:   m,
				Details:      auditDetails(map[string]any{"reason": reason}),
			})
		}
		return es
	})
	if err != nil {
		w.logger.Printf("expiry worker: %s sweep error: %v", what, err)
	} else if len(inactive) > 0 {
		w.logger.Printf("expiry worker: %d credential(s) inactive by %s", len(inactive), what)
	}
}
