package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// LogTable names a log the nightly job moves to the yearly archive.
type LogTable string

const (
	LogAccessEvents LogTable = "access_events"
	LogAudit        LogTable = "audit_log"
)

// LogTables are the archived logs, in the order the job moves them.
var LogTables = []LogTable{LogAccessEvents, LogAudit}

// logColumns are each log's columns in canonical order, key first: the main
// table's columns, and the archive file's apart from archived_at_ms and
// archive_run. A test checks them against both schemas.
var logColumns = map[LogTable][]string{
	LogAccessEvents: {"access_event_id", "module_id", "door_id", "received_at_ms", "requested_at_ms",
		"door_closed", "credential_hash", "decision_granted", "decision_reason", "decided_at_ms", "credential_id"},
	LogAudit: {"id", "occurred_at_ms", "actor_uuid", "actor_type", "action", "resource_type", "resource_id",
		"details", "ip_address", "result"},
}

// logTimeColumns are the column whose time picks a row's year and age.
var logTimeColumns = map[LogTable]string{LogAccessEvents: "received_at_ms", LogAudit: "occurred_at_ms"}

// LogColumns returns t's columns in canonical order, key first.
func LogColumns(t LogTable) []string { return logColumns[t] }

// LogTimeColumn returns the column holding a row's time.
func LogTimeColumn(t LogTable) string { return logTimeColumns[t] }

// LogRow is one log row: its key, its time, and every column value in
// LogColumns order (int64, string, []byte or nil).
type LogRow struct {
	Key    any
	At     time.Time
	Values []any
}

// ErrLogRowsChanged refuses removing rows that no longer match the copy the
// archive verified.
var ErrLogRowsChanged = errors.New("log rows changed since they were copied")

// HashLogRows is a SHA-256 over the rows' canonical content: each value with
// its type and length, NULL marked explicitly, in row order. It leaves out
// archived_at_ms and archive_run, so the main copy and the archive copy hash
// the same (log archive plan 4.3).
func HashLogRows(rows []LogRow) (string, error) {
	h := sha256.New()
	var n [8]byte
	for _, r := range rows {
		binary.BigEndian.PutUint64(n[:], uint64(len(r.Values)))
		h.Write(n[:])
		for _, v := range r.Values {
			var tag byte
			var b []byte
			switch x := v.(type) {
			case nil:
				tag = 'N'
			case int64:
				tag = 'I'
				b = binary.BigEndian.AppendUint64(nil, uint64(x)) //nolint:gosec // G115: a bit-for-bit reinterpretation for hashing, not arithmetic
			case string:
				tag, b = 'T', []byte(x)
			case []byte:
				tag, b = 'B', x
			default:
				return "", fmt.Errorf("hash log rows: unexpected %T", v)
			}
			h.Write([]byte{tag})
			binary.BigEndian.PutUint64(n[:], uint64(len(b)))
			h.Write(n[:])
			h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// LogArchiveSource is the main database's side of the nightly archive job.
// Every call is short and indexed: the main database has one connection,
// shared with door decisions.
type LogArchiveSource interface {
	// OldestLogRows returns up to limit rows older than before, oldest first.
	OldestLogRows(ctx context.Context, t LogTable, before time.Time, limit int) ([]LogRow, error)
	// RemoveLogRows deletes exactly rows, in one write that re-reads them and
	// refuses with ErrLogRowsChanged if any is missing or differs.
	RemoveLogRows(ctx context.Context, t LogTable, rows []LogRow) error
	// CountLogRowsBefore counts the rows older than before.
	CountLogRowsBefore(ctx context.Context, t LogTable, before time.Time) (int64, error)
	// RestoreLogRows puts archived rows back under their original keys,
	// keeping any the main database already holds, and returns what the
	// main database now holds for those keys, in the order given.
	RestoreLogRows(ctx context.Context, t LogTable, rows []LogRow) ([]LogRow, error)
}

// LogPage is where a paged read of an archive file stopped: the last row's
// time and key. The zero value starts at the beginning.
type LogPage struct {
	At  time.Time
	Key any
}

// LogArchiveFile is one year's archive file, open for one run.
type LogArchiveFile interface {
	// AddLogRows inserts rows, ignoring any the file already holds (a run
	// cut short between copy and remove is redone the next night).
	AddLogRows(ctx context.Context, t LogTable, rows []LogRow, runID string) error
	// LogRows reads back the rows with these keys, in the order given;
	// a key the file lacks is left out.
	LogRows(ctx context.Context, t LogTable, keys []any) ([]LogRow, error)
	// LogRowsBetween returns up to limit rows with from <= time < to, after
	// the page mark, in time and key order.
	LogRowsBetween(ctx context.Context, t LogTable, from, to time.Time, after LogPage, limit int) ([]LogRow, error)
	Close() error
}
