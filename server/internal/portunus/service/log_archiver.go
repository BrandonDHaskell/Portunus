package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// ActionLogArchive is the audit action of one archive run.
const ActionLogArchive = "log.archive"

// LogArchiveConfig sets each log's age threshold in days; 0 keeps that log
// in the main database.
type LogArchiveConfig struct {
	AccessLogAfterDays int
	AuditLogAfterDays  int
}

// LogArchiver is the nightly job that moves log rows older than their
// threshold into one archive file per year (docs/log_archive_plan.md 4.3).
// A row leaves the main database only after the archive file was shown to
// hold an identical copy. On any doubt it stops, and the rows wait.
type LogArchiver struct {
	src    store.LogArchiveSource
	open   func(ctx context.Context, year int) (store.LogArchiveFile, error)
	audit  store.AuditStore
	cfg    LogArchiveConfig
	logger *log.Logger
	batch  int
	pause  time.Duration
	now    func() time.Time
}

// NewLogArchiver wires the job. open opens (creating and migrating) the
// year's archive file.
func NewLogArchiver(src store.LogArchiveSource, open func(ctx context.Context, year int) (store.LogArchiveFile, error),
	audit store.AuditStore, cfg LogArchiveConfig, logger *log.Logger,
) *LogArchiver {
	return &LogArchiver{src: src, open: open, audit: audit, cfg: cfg, logger: logger,
		batch: 500, pause: 20 * time.Millisecond, now: time.Now}
}

// Config returns the thresholds the job runs with.
func (a *LogArchiver) Config() LogArchiveConfig { return a.cfg }

// Enabled reports whether either log has a threshold.
func (a *LogArchiver) Enabled() bool {
	return a.cfg.AccessLogAfterDays > 0 || a.cfg.AuditLogAfterDays > 0
}

func (a *LogArchiver) days(t store.LogTable) int {
	if t == store.LogAccessEvents {
		return a.cfg.AccessLogAfterDays
	}
	return a.cfg.AuditLogAfterDays
}

// Cutoff is the time before which t's rows are archived; zero when t is kept.
func (a *LogArchiver) Cutoff(t store.LogTable) time.Time {
	d := a.days(t)
	if d <= 0 {
		return time.Time{}
	}
	return a.now().UTC().AddDate(0, 0, -d)
}

// Backlog counts each log's rows past its threshold, still in the main
// database.
func (a *LogArchiver) Backlog(ctx context.Context) (map[store.LogTable]int64, error) {
	out := map[store.LogTable]int64{}
	for _, t := range store.LogTables {
		cut := a.Cutoff(t)
		if cut.IsZero() {
			continue
		}
		n, err := a.src.CountLogRowsBefore(ctx, t, cut)
		if err != nil {
			return nil, err
		}
		out[t] = n
	}
	return out, nil
}

type logRunStats struct {
	Moved        int64  `json:"moved"`
	Oldest       string `json:"oldest,omitempty"`
	Newest       string `json:"newest,omitempty"`
	Batches      int    `json:"batches"`
	BatchesHash  string `json:"batches_sha256,omitempty"` // over the batch hashes, in order
	batchHashes  []string
	oldest, last time.Time
}

// Run is the nightly job. It returns nil when every log is done, and an
// error when it stopped (the time limit is reported, not returned, as the
// runner marks the run incomplete).
func (a *LogArchiver) Run(ctx context.Context) error {
	if !a.Enabled() {
		return nil
	}
	runID := uuid.NewString()
	started := a.now()
	files := map[int]store.LogArchiveFile{}
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	stats := map[store.LogTable]*logRunStats{}
	var runErr error
	for _, t := range store.LogTables {
		cut := a.Cutoff(t)
		if cut.IsZero() {
			continue
		}
		st := &logRunStats{}
		stats[t] = st
		if runErr = a.moveTable(ctx, t, cut, runID, files, st); runErr != nil {
			break
		}
	}
	incomplete := errors.Is(runErr, context.DeadlineExceeded)
	a.record(ctx, runID, started, stats, files, runErr, incomplete)
	if incomplete || errors.Is(runErr, context.Canceled) {
		return nil
	}
	return runErr
}

func (a *LogArchiver) moveTable(ctx context.Context, t store.LogTable, cut time.Time, runID string,
	files map[int]store.LogArchiveFile, st *logRunStats,
) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := a.src.OldestLogRows(ctx, t, cut, a.batch)
		if err != nil {
			return fmt.Errorf("read %s: %w", t, err)
		}
		if len(rows) == 0 {
			return nil
		}
		// A batch spanning New Year goes to both years' files.
		for _, part := range splitByYear(rows) {
			if err := a.moveBatch(ctx, t, part, runID, files, st); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(a.pause): // let door requests through
		}
	}
}

func (a *LogArchiver) moveBatch(ctx context.Context, t store.LogTable, rows []store.LogRow, runID string,
	files map[int]store.LogArchiveFile, st *logRunStats,
) error {
	year := rows[0].At.Year()
	f, ok := files[year]
	if !ok {
		var err error
		if f, err = a.open(ctx, year); err != nil {
			return fmt.Errorf("open archive %d: %w", year, err)
		}
		files[year] = f
	}
	want, err := store.HashLogRows(rows)
	if err != nil {
		return err
	}
	if err := f.AddLogRows(ctx, t, rows, runID); err != nil {
		return fmt.Errorf("copy %s to archive %d: %w", t, year, err)
	}
	keys := make([]any, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	back, err := f.LogRows(ctx, t, keys)
	if err != nil {
		return fmt.Errorf("verify %s in archive %d: %w", t, year, err)
	}
	got, err := store.HashLogRows(back)
	if err != nil {
		return err
	}
	if len(back) != len(rows) || got != want {
		return fmt.Errorf("verify %s in archive %d: the archive copy differs; nothing removed", t, year)
	}
	if err := a.src.RemoveLogRows(ctx, t, rows); err != nil {
		return fmt.Errorf("remove archived %s: %w", t, err)
	}
	st.Moved += int64(len(rows))
	st.Batches++
	st.batchHashes = append(st.batchHashes, want)
	if st.oldest.IsZero() || rows[0].At.Before(st.oldest) {
		st.oldest = rows[0].At
	}
	if last := rows[len(rows)-1].At; last.After(st.last) {
		st.last = last
	}
	return nil
}

func splitByYear(rows []store.LogRow) [][]store.LogRow {
	var out [][]store.LogRow
	start := 0
	for i := 1; i <= len(rows); i++ {
		if i == len(rows) || rows[i].At.Year() != rows[start].At.Year() {
			out = append(out, rows[start:i])
			start = i
		}
	}
	return out
}

// record writes the run's log.archive entry. The rows it moved are already
// out of the main database, so the entry is written on its own; a failure
// to write it is logged.
func (a *LogArchiver) record(ctx context.Context, runID string, started time.Time,
	stats map[store.LogTable]*logRunStats, files map[int]store.LogArchiveFile, runErr error, incomplete bool,
) {
	logs := map[string]any{}
	for t, st := range stats {
		if len(st.batchHashes) > 0 {
			h, _ := store.HashLogRows([]store.LogRow{{Values: stringsToAny(st.batchHashes)}})
			st.BatchesHash = h
			st.Oldest, st.Newest = st.oldest.Format(time.RFC3339), st.last.Format(time.RFC3339)
		}
		logs[string(t)] = st
	}
	years := make([]int, 0, len(files))
	for y := range files {
		years = append(years, y)
	}
	d := map[string]any{
		"run_id": runID, "logs": logs, "archive_years": years,
		"duration_ms": a.now().Sub(started).Milliseconds(), "incomplete": incomplete,
	}
	e := store.AuditEntry{Action: ActionLogArchive, ResourceType: "log_archive", ResourceID: runID}
	if runErr != nil && !incomplete && !errors.Is(runErr, context.Canceled) {
		e.Result = "failure"
		d["reason"] = runErr.Error()
	}
	e.Details = auditDetails(d)
	// The run's context may be at its limit; the entry still goes in.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if a.audit != nil {
		if err := a.audit.RecordAuditEntry(wctx, fillAudit(wctx, []store.AuditEntry{e})[0]); err != nil && a.logger != nil {
			a.logger.Printf("log archive: audit entry for run %s not written: %v", runID, err)
		}
	}
	if a.logger != nil {
		a.logger.Printf("log archive: run %s: %v, incomplete=%v, err=%v", runID, summarize(stats), incomplete, runErr)
	}
}

func summarize(stats map[store.LogTable]*logRunStats) map[store.LogTable]int64 {
	out := map[store.LogTable]int64{}
	for t, st := range stats {
		out[t] = st.Moved
	}
	return out
}

func stringsToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
