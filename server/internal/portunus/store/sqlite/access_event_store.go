package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type AccessEventStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewAccessEventStore(db *sql.DB, writer *dbpkg.Worker) *AccessEventStore {
	return &AccessEventStore{db: db, writer: writer}
}

func (s *AccessEventStore) ListEventsByCredential(ctx context.Context, credentialHash []byte, limit int) ([]store.AccessEventRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, `
SELECT module_id, received_at_ms, requested_at_ms, door_closed,
       credential_hash, decision_granted, decision_reason, decided_at_ms
FROM access_events
WHERE credential_hash = ?
ORDER BY received_at_ms DESC
LIMIT ?;
`, credentialHash, limit)
	if err != nil {
		return nil, fmt.Errorf("ListEventsByCredential query: %w", err)
	}
	defer rows.Close()

	var out []store.AccessEventRecord
	for rows.Next() {
		var rec store.AccessEventRecord
		var receivedMs, decidedMs int64
		var requestedMs sql.NullInt64
		var doorClosed sql.NullInt64
		var granted int
		var credHash []byte

		if err := rows.Scan(
			&rec.ModuleID, &receivedMs, &requestedMs, &doorClosed,
			&credHash, &granted, &rec.Reason, &decidedMs,
		); err != nil {
			return nil, fmt.Errorf("ListEventsByCredential scan: %w", err)
		}

		rec.ReceivedAt = time.UnixMilli(receivedMs).UTC()
		rec.DecidedAt = time.UnixMilli(decidedMs).UTC()
		if requestedMs.Valid {
			t := time.UnixMilli(requestedMs.Int64).UTC()
			rec.RequestedAt = &t
		}
		if doorClosed.Valid {
			b := doorClosed.Int64 != 0
			rec.DoorClosed = &b
		}
		rec.Granted = granted != 0
		rec.CredentialHash = credHash
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *AccessEventStore) RecordEvent(ctx context.Context, rec store.AccessEventRecord) error {
	if rec.ReceivedAt.IsZero() {
		rec.ReceivedAt = time.Now().UTC()
	}
	if rec.DecidedAt.IsZero() {
		rec.DecidedAt = time.Now().UTC()
	}

	receivedMs := rec.ReceivedAt.UTC().UnixMilli()
	decidedMs := rec.DecidedAt.UTC().UnixMilli()

	var requestedMs any
	if rec.RequestedAt != nil {
		requestedMs = rec.RequestedAt.UTC().UnixMilli()
	}

	var doorClosed any
	if rec.DoorClosed != nil {
		if *rec.DoorClosed {
			doorClosed = 1
		} else {
			doorClosed = 0
		}
	}

	var granted int
	if rec.Granted {
		granted = 1
	}

	var credentialHash any
	if len(rec.CredentialHash) == 32 {
		credentialHash = rec.CredentialHash
	}

	var credentialID any
	if rec.CredentialID != "" {
		credentialID = rec.CredentialID
	}

	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// Resolve door_id from the module's current assignment.
		// Returns NULL if the module has no door, which is fine — the column is nullable.
		var doorID any
		err := tx.QueryRowContext(ctx, `
SELECT door_id FROM modules WHERE module_id = ?;
`, rec.ModuleID).Scan(&doorID)
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("RecordEvent resolve door_id: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `
INSERT INTO access_events(
  module_id, door_id, received_at_ms, requested_at_ms, door_closed,
  credential_hash, decision_granted, decision_reason, decided_at_ms, credential_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
`,
			rec.ModuleID, doorID, receivedMs, requestedMs, doorClosed,
			credentialHash, granted, rec.Reason, decidedMs, credentialID,
		); err != nil {
			return fmt.Errorf("RecordEvent insert: %w", err)
		}

		return nil
	})
}

// eventColumns are the columns ListEvents scans, in order.
const eventColumns = `access_event_id, module_id, door_id, received_at_ms, requested_at_ms, door_closed,
       credential_hash, decision_granted, decision_reason, decided_at_ms, credential_id`

// eventWhere builds the WHERE clause shared by ListEvents and CountEvents.
func eventWhere(f store.AccessEventFilter) (string, []any) {
	var conds []string
	var args []any
	if f.Granted != nil {
		conds = append(conds, "decision_granted = ?")
		if *f.Granted {
			args = append(args, 1)
		} else {
			args = append(args, 0)
		}
	}
	if !f.Since.IsZero() {
		conds = append(conds, "received_at_ms >= ?")
		args = append(args, f.Since.UTC().UnixMilli())
	}
	if !f.Until.IsZero() {
		conds = append(conds, "received_at_ms < ?")
		args = append(args, f.Until.UTC().UnixMilli())
	}
	for _, c := range []struct{ col, v string }{
		{"door_id", f.DoorID}, {"module_id", f.ModuleID}, {"credential_id", f.CredentialID}, {"decision_reason", f.Reason},
	} {
		if c.v != "" {
			conds = append(conds, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	if f.Before > 0 {
		conds = append(conds, "access_event_id < ?")
		args = append(args, f.Before)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// ListEvents returns events matching f, newest first. Order is by
// access_event_id, which follows insertion and so the time each decision was
// recorded.
func (s *AccessEventStore) ListEvents(ctx context.Context, f store.AccessEventFilter) ([]store.AccessEventRecord, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	where, args := eventWhere(f)
	// where holds only fixed condition text; every value is a bound argument.
	query := `SELECT ` + eventColumns + ` FROM access_events ` + where + ` ORDER BY access_event_id DESC LIMIT ?` //nolint:gosec // G202: where is built from constant fragments
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("ListEvents query: %w", err)
	}
	defer rows.Close()

	var out []store.AccessEventRecord
	for rows.Next() {
		var rec store.AccessEventRecord
		var doorID, credentialID sql.NullString
		var receivedMs, decidedMs int64
		var requestedMs, doorClosed sql.NullInt64
		var granted int
		if err := rows.Scan(
			&rec.ID, &rec.ModuleID, &doorID, &receivedMs, &requestedMs, &doorClosed,
			&rec.CredentialHash, &granted, &rec.Reason, &decidedMs, &credentialID,
		); err != nil {
			return nil, fmt.Errorf("ListEvents scan: %w", err)
		}
		rec.DoorID = doorID.String
		rec.CredentialID = credentialID.String
		rec.ReceivedAt = time.UnixMilli(receivedMs).UTC()
		rec.DecidedAt = time.UnixMilli(decidedMs).UTC()
		if requestedMs.Valid {
			t := time.UnixMilli(requestedMs.Int64).UTC()
			rec.RequestedAt = &t
		}
		if doorClosed.Valid {
			b := doorClosed.Int64 != 0
			rec.DoorClosed = &b
		}
		rec.Granted = granted != 0
		out = append(out, rec)
	}
	return out, rows.Err()
}

// CountEvents counts events matching f (Limit is ignored).
func (s *AccessEventStore) CountEvents(ctx context.Context, f store.AccessEventFilter) (int, error) {
	where, args := eventWhere(f)
	var n int
	query := `SELECT COUNT(*) FROM access_events ` + where //nolint:gosec // G202: where is built from constant fragments
	if err := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("CountEvents: %w", err)
	}
	return n, nil
}
