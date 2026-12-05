package service

import (
	"context"
	"fmt"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// ActionLogRestore is the audit action of a host restore from an archive.
const ActionLogRestore = "log.restore"

// LogRestore is what a restore puts back: rows of tables with
// From <= time < To, from one archive file (named for the audit entry).
type LogRestore struct {
	Tables      []store.LogTable
	From, To    time.Time
	ArchiveName string
}

// RestoreLogs copies archived rows back into the main database under their
// original keys and verifies each batch the way the archive job does: the
// main database must then hold rows identical to the archive's. The archive
// keeps its copy. A restored row still past its threshold is archived again
// by the next nightly run (log archive plan S17). It returns the rows checked
// per table, and records one log.restore entry as a host command.
func RestoreLogs(ctx context.Context, src store.LogArchiveSource, file store.LogArchiveFile, audit store.AuditStore,
	actor HostActor, req LogRestore,
) (map[store.LogTable]int64, error) {
	counts := map[store.LogTable]int64{}
	var runErr error
	for _, t := range req.Tables {
		if runErr = restoreTable(ctx, src, file, t, req, counts); runErr != nil {
			break
		}
	}
	d := map[string]any{
		"os_user": actor.OSUser, "host": actor.Host, "archive": req.ArchiveName,
		"from": req.From.UTC().Format(time.RFC3339), "to": req.To.UTC().Format(time.RFC3339),
	}
	restored := map[string]int64{}
	for t, n := range counts {
		restored[string(t)] = n
	}
	d["restored"] = restored
	e := store.AuditEntry{ActorType: store.ActorTypeCLI, Action: ActionLogRestore, ResourceType: "log_archive", ResourceID: req.ArchiveName}
	if runErr != nil {
		e.Result, d["reason"] = "failure", runErr.Error()
	}
	e.Details = auditDetails(d)
	if audit != nil {
		if err := audit.RecordAuditEntry(context.WithoutCancel(ctx), fillAudit(ctx, []store.AuditEntry{e})[0]); err != nil && runErr == nil {
			runErr = fmt.Errorf("rows restored, but the audit entry was not written: %w", err)
		}
	}
	return counts, runErr
}

func restoreTable(ctx context.Context, src store.LogArchiveSource, file store.LogArchiveFile, t store.LogTable,
	req LogRestore, counts map[store.LogTable]int64,
) error {
	var page store.LogPage
	for {
		rows, err := file.LogRowsBetween(ctx, t, req.From, req.To, page, 500)
		if err != nil {
			return fmt.Errorf("read %s from the archive: %w", t, err)
		}
		if len(rows) == 0 {
			return nil
		}
		want, err := store.HashLogRows(rows)
		if err != nil {
			return err
		}
		back, err := src.RestoreLogRows(ctx, t, rows)
		if err != nil {
			return fmt.Errorf("restore %s: %w", t, err)
		}
		got, err := store.HashLogRows(back)
		if err != nil {
			return err
		}
		if len(back) != len(rows) || got != want {
			return fmt.Errorf("restore %s: the main database holds a different row under an archived key; stopped", t)
		}
		counts[t] += int64(len(rows))
		last := rows[len(rows)-1]
		page = store.LogPage{At: last.At, Key: last.Key}
	}
}
