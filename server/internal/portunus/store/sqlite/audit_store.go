package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type AuditStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewAuditStore(db *sql.DB, writer *dbpkg.Worker) *AuditStore {
	return &AuditStore{db: db, writer: writer}
}

func (s *AuditStore) RecordAuditEntry(ctx context.Context, e store.AuditEntry) error {
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return insertAudit(ctx, tx, e)
	})
}

func (s *AuditStore) Atomic(ctx context.Context, change func(ctx context.Context) ([]store.AuditEntry, error)) error {
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		entries, err := change(ctx)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := insertAudit(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

func insertAudit(ctx context.Context, tx *sql.Tx, e store.AuditEntry) error {
	if e.ID == "" {
		// A UUIDv7 sorts by creation time, strictly increasing within this
		// process, so entries written in the same millisecond still page in
		// the order they happened: the log orders by (occurred_at_ms, id).
		// Entries from before this change hold v4 ids, whose ties are
		// stable but arbitrary.
		id, err := uuid.NewV7()
		if err != nil {
			id = uuid.New()
		}
		e.ID = id.String()
	}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = time.Now().UTC()
	}
	if e.Result == "" {
		e.Result = "success"
	}
	if e.ActorType == "" {
		e.ActorType = store.ActorTypeSystem
	}

	var actorUUID any
	if e.ActorUUID != "" {
		actorUUID = e.ActorUUID
	}

	_, err := tx.ExecContext(ctx, `
INSERT INTO audit_log(
  id, occurred_at_ms,
  actor_uuid, actor_type,
  action, resource_type, resource_id,
  details, ip_address, result
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
`,
		e.ID, e.OccurredAt.UTC().UnixMilli(),
		actorUUID, string(e.ActorType),
		e.Action, nullStr(e.ResourceType), nullStr(e.ResourceID),
		nullStr(e.Details), nullStr(e.IPAddress), e.Result,
	)
	if err != nil {
		return fmt.Errorf("insert audit entry %s: %w", e.Action, err)
	}
	return nil
}

func (s *AuditStore) ListAuditEntries(ctx context.Context, limit int) ([]store.AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, `SELECT `+auditColumns+` FROM audit_log
ORDER BY occurred_at_ms DESC, id DESC
LIMIT ?;`, limit)
	if err != nil {
		return nil, fmt.Errorf("ListAuditEntries: %w", err)
	}
	defer rows.Close()

	return scanAuditRows(rows)
}

// auditColumns are the columns scanAuditRows reads, in order.
const auditColumns = `id, occurred_at_ms,
       COALESCE(actor_uuid, ''), actor_type,
       action,
       COALESCE(resource_type, ''), COALESCE(resource_id, ''),
       COALESCE(details, ''), COALESCE(ip_address, ''),
       result`

func scanAuditRows(rows *sql.Rows) ([]store.AuditEntry, error) {
	defer rows.Close()
	var entries []store.AuditEntry
	for rows.Next() {
		var (
			e          store.AuditEntry
			occurredMs int64
			actorType  string
		)
		if err := rows.Scan(
			&e.ID, &occurredMs,
			&e.ActorUUID, &actorType,
			&e.Action, &e.ResourceType, &e.ResourceID,
			&e.Details, &e.IPAddress, &e.Result,
		); err != nil {
			return nil, fmt.Errorf("audit scan: %w", err)
		}
		e.OccurredAt = time.UnixMilli(occurredMs).UTC()
		e.ActorType = store.ActorType(actorType)
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// auditSubjectConds are the fixed conditions for each History subject; the
// subject's ID is bound to every ?. A door grant's credential is only in its
// details, and older entries for console accounts hold plain text there, so
// the JSON is read only when it is valid (CASE guarantees the order).
var auditSubjectConds = map[string]string{
	store.AuditSubjectCredential: `((resource_type IN ('credential', 'credentials') AND resource_id = ?)
    OR (resource_type = 'door_grant'
        AND CASE WHEN json_valid(details) THEN json_extract(details, '$.credential_id') END = ?))`,
	store.AuditSubjectDoor:      `(resource_type IN ('door', 'door_grant') AND resource_id = ?)`,
	store.AuditSubjectModule:    `(resource_type = 'module' AND resource_id = ?)`,
	store.AuditSubjectAdminUser: `(resource_type = 'admin_user' AND resource_id = ?)`,
	store.AuditSubjectRole:      `(resource_type = 'role' AND resource_id = ?)`,
}

// ListAudit returns entries matching f, newest first.
func (s *AuditStore) ListAudit(ctx context.Context, f store.AuditFilter) ([]store.AuditEntry, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	var conds []string
	var args []any
	for _, c := range []struct{ col, v string }{
		{"actor_uuid", f.ActorUUID}, {"action", f.Action}, {"resource_id", f.ResourceID}, {"result", f.Result},
	} {
		if c.v != "" {
			conds = append(conds, c.col+" = ?")
			args = append(args, c.v)
		}
	}
	switch len(f.ResourceTypes) {
	case 0:
	case 1:
		conds = append(conds, "resource_type = ?")
		args = append(args, f.ResourceTypes[0])
	default:
		list, err := json.Marshal(f.ResourceTypes)
		if err != nil {
			return nil, fmt.Errorf("ListAudit: %w", err)
		}
		conds = append(conds, "resource_type IN (SELECT value FROM json_each(?))")
		args = append(args, string(list))
	}
	if f.Subject != nil {
		cond, ok := auditSubjectConds[f.Subject.Kind]
		if !ok {
			return nil, fmt.Errorf("ListAudit: unknown subject kind %q", f.Subject.Kind)
		}
		conds = append(conds, cond)
		for range strings.Count(cond, "?") {
			args = append(args, f.Subject.ID)
		}
	}
	if !f.Since.IsZero() {
		conds = append(conds, "occurred_at_ms >= ?")
		args = append(args, f.Since.UTC().UnixMilli())
	}
	if !f.Until.IsZero() {
		conds = append(conds, "occurred_at_ms < ?")
		args = append(args, f.Until.UTC().UnixMilli())
	}
	if f.Before != nil {
		conds = append(conds, "(occurred_at_ms, id) < (?, ?)")
		args = append(args, f.Before.OccurredAtMS, f.Before.ID)
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	// where holds only fixed condition text; every value is a bound argument.
	query := `SELECT ` + auditColumns + ` FROM audit_log ` + where + ` ORDER BY occurred_at_ms DESC, id DESC LIMIT ?` //nolint:gosec // G202: where is built from constant fragments
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("ListAudit: %w", err)
	}
	return scanAuditRows(rows)
}

// nullStr converts an empty string to nil for nullable TEXT columns.
func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}
