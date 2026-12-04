package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type HeartbeatStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewHeartbeatStore(db *sql.DB, writer *dbpkg.Worker) *HeartbeatStore {
	return &HeartbeatStore{db: db, writer: writer}
}

func (s *HeartbeatStore) UpsertHeartbeat(ctx context.Context, moduleID string, rec store.HeartbeatRecord) error {
	moduleID = strings.TrimSpace(moduleID)
	if moduleID == "" {
		return nil
	}

	if rec.ReceivedAt.IsZero() {
		rec.ReceivedAt = time.Now().UTC()
	}
	recvMs := rec.ReceivedAt.UTC().UnixMilli()

	// Map request -> DB columns
	fw := strings.TrimSpace(rec.Request.FirmwareVersion)
	if fw == "" {
		fw = "" // keep empty; you can switch to NULL if you prefer
	}

	var rssi any
	if rec.Request.RSSIDbm != nil {
		rssi = *rec.Request.RSSIDbm
	} else {
		rssi = nil
	}

	ip := strings.TrimSpace(rec.Request.IP)
	if ip == "" {
		ip = "" // keep empty; you can switch to NULL if you prefer
	}

	// UptimeSeconds -> uptime_ms
	uptimeMs := any(nil)
	// Device-supplied: a value whose milliseconds would overflow int64 is
	// stored as unknown rather than wrapping to a negative uptime.
	if s := rec.Request.UptimeSeconds; s != 0 && s <= math.MaxInt64/1000 {
		uptimeMs = int64(s) * 1000
	}

	var seq any
	if rec.Request.Sequence != 0 {
		seq = rec.Request.Sequence
	}

	var freeHeap any
	if rec.Request.FreeHeapBytes != 0 {
		freeHeap = rec.Request.FreeHeapBytes
	}

	// Health: NULL when not reported. dropped_events is always reported by
	// firmware that knows the field; 0 from older firmware also reads as 0.
	doorClosed := nullableBool(rec.Request.DoorClosed)
	readerOK := nullableBool(rec.Request.ReaderOK)
	strikeOK := nullableBool(rec.Request.StrikeOK)
	dropped := rec.Request.DroppedEvents

	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := ensureModule(ctx, tx, moduleID, recvMs); err != nil {
			return err
		}

		// Insert heartbeat event (append-only)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO module_heartbeats(
  module_id, received_at_ms, seq, uptime_ms, fw_version, wifi_rssi, ip, free_heap_bytes,
  door_closed, reader_ok, strike_ok, dropped_events
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
`, moduleID, recvMs, seq, uptimeMs, fw, rssi, ip, freeHeap,
			doorClosed, readerOK, strikeOK, dropped); err != nil {
			return fmt.Errorf("UpsertHeartbeat insert heartbeat: %w", err)
		}

		// Update module snapshot (fast “current status” queries)
		if _, err := tx.ExecContext(ctx, `
UPDATE modules
SET last_seen_at_ms = ?,
    last_ip = ?,
    last_fw_version = ?,
    last_wifi_rssi = ?,
    updated_at_ms = ?
WHERE module_id = ?;
`, recvMs, ip, fw, rssi, recvMs, moduleID); err != nil {
			return fmt.Errorf("UpsertHeartbeat update module snapshot: %w", err)
		}

		return nil
	})
}

// PruneOlderThan deletes heartbeat rows with received_at_ms before the given
// cutoff time.  Returns the number of rows deleted.
//
// Uses the idx_heartbeats_time index for an efficient range scan.
func (s *HeartbeatStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	cutoffMs := cutoff.UTC().UnixMilli()

	var deleted int64
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
DELETE FROM module_heartbeats
WHERE received_at_ms < ?;
`, cutoffMs)
		if err != nil {
			return fmt.Errorf("PruneOlderThan: %w", err)
		}
		deleted, _ = res.RowsAffected()
		return nil
	})
	return deleted, err
}

// nullableBool maps an optional bool to an SQLite 0/1 INTEGER, or NULL.
func nullableBool(b *bool) any {
	if b == nil {
		return nil
	}
	if *b {
		return 1
	}
	return 0
}

// LatestHealth returns each module's most recent stored heartbeat health.
// The inner query is answered from idx_heartbeats_module_time.
func (s *HeartbeatStore) LatestHealth(ctx context.Context) (map[string]store.ModuleHealthRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, `
SELECT h.module_id, h.received_at_ms, h.door_closed, h.reader_ok, h.strike_ok, h.dropped_events
FROM module_heartbeats h
JOIN (
  SELECT module_id, MAX(received_at_ms) AS latest
  FROM module_heartbeats
  GROUP BY module_id
) l ON l.module_id = h.module_id AND l.latest = h.received_at_ms
ORDER BY h.heartbeat_id;`)
	if err != nil {
		return nil, fmt.Errorf("LatestHealth query: %w", err)
	}
	defer rows.Close()

	out := map[string]store.ModuleHealthRecord{}
	for rows.Next() {
		var rec store.ModuleHealthRecord
		var receivedMs int64
		var doorClosed, readerOK, strikeOK, dropped sql.NullInt64
		if err := rows.Scan(&rec.ModuleID, &receivedMs, &doorClosed, &readerOK, &strikeOK, &dropped); err != nil {
			return nil, fmt.Errorf("LatestHealth scan: %w", err)
		}
		rec.ReceivedAt = time.UnixMilli(receivedMs).UTC()
		rec.DoorClosed = boolFromNull(doorClosed)
		rec.ReaderOK = boolFromNull(readerOK)
		rec.StrikeOK = boolFromNull(strikeOK)
		if dropped.Valid {
			n := dropped.Int64
			rec.DroppedEvents = &n
		}
		// Two heartbeats in the same millisecond: ORDER BY heartbeat_id
		// leaves the later one in the map.
		out[rec.ModuleID] = rec
	}
	return out, rows.Err()
}

// boolFromNull maps an SQLite 0/1 INTEGER to a bool, and NULL to nil.
func boolFromNull(v sql.NullInt64) *bool {
	if !v.Valid {
		return nil
	}
	b := v.Int64 != 0
	return &b
}
