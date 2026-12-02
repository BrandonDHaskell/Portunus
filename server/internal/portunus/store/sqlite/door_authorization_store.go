package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type DoorAuthorizationStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewDoorAuthorizationStore(db *sql.DB, writer *dbpkg.Worker) *DoorAuthorizationStore {
	return &DoorAuthorizationStore{db: db, writer: writer}
}

func (s *DoorAuthorizationStore) GrantAuthorization(ctx context.Context,
	memberUUID, doorID, grantedByUUID string,
	expiresAt *time.Time,
) (bool, error) {
	now := time.Now().UTC().UnixMilli()
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}

	promoted := false
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		promoted = false
		var existing int
		err := tx.QueryRowContext(ctx, `
SELECT 1 FROM door_authorizations
 WHERE member_uuid = ? AND door_id = ? AND revoked_at_ms IS NULL;
`, memberUUID, doorID).Scan(&existing)
		if err == nil {
			return store.ErrAuthorizationAlreadyExists
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("GrantAuthorization conflict check: %w", err)
		}

		_, err = tx.ExecContext(ctx, `
INSERT INTO door_authorizations(
  member_uuid, door_id, granted_at_ms, granted_by_uuid, expires_at_ms)
VALUES (?, ?, ?, ?, ?);
`, memberUUID, doorID, now, grantedByUUID, expiresAtMs)
		if err != nil {
			return fmt.Errorf("GrantAuthorization insert: %w", err)
		}
		promoted, err = promoteCreated(ctx, tx, memberUUID, now)
		return err
	})
	return promoted && err == nil, err
}

func (s *DoorAuthorizationStore) RevokeAuthorization(ctx context.Context,
	memberUUID, doorID, revokedByUUID string,
) (bool, error) {
	now := time.Now().UTC().UnixMilli()
	var demoted []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE door_authorizations
   SET revoked_at_ms = ?, revoked_by_uuid = ?, revoked_reason = 'account'
 WHERE member_uuid = ? AND door_id = ? AND revoked_at_ms IS NULL;
`, now, revokedByUUID, memberUUID, doorID)
		if err != nil {
			return fmt.Errorf("RevokeAuthorization: %w", err)
		}
		if err := requireOneRow(res, "RevokeAuthorization"); err != nil {
			return err
		}
		demoted, err = demoteWithoutDoors(ctx, tx, []string{memberUUID}, now)
		return err
	})
	return err == nil && len(demoted) > 0, err
}

func (s *DoorAuthorizationStore) GetAuthorization(ctx context.Context,
	memberUUID, doorID string,
) (*store.DoorAuthorizationRecord, error) {
	row := s.db.QueryRowContext(ctx,
		doorAuthSelectSQL+` WHERE member_uuid = ? AND door_id = ? ORDER BY granted_at_ms DESC, authorization_id DESC LIMIT 1;`,
		memberUUID, doorID)
	rec, err := scanDoorAuthRow(row)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return rec, err
}

func (s *DoorAuthorizationStore) ListByMember(ctx context.Context, memberUUID string) ([]store.DoorAuthorizationRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		doorAuthSelectSQL+` WHERE member_uuid = ? ORDER BY granted_at_ms DESC, authorization_id DESC;`, memberUUID)
	if err != nil {
		return nil, fmt.Errorf("ListByMember: %w", err)
	}
	return scanDoorAuthRows(rows)
}

func (s *DoorAuthorizationStore) ListByDoor(ctx context.Context, doorID string) ([]store.DoorAuthorizationRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		doorAuthSelectSQL+` WHERE door_id = ? ORDER BY granted_at_ms DESC, authorization_id DESC;`, doorID)
	if err != nil {
		return nil, fmt.Errorf("ListByDoor: %w", err)
	}
	return scanDoorAuthRows(rows)
}

func (s *DoorAuthorizationStore) HasActiveAuthorization(ctx context.Context, memberUUID, doorID string) (int64, bool, error) {
	var id int64
	now := time.Now().UTC().UnixMilli()
	err := s.db.QueryRowContext(ctx, `
SELECT authorization_id FROM door_authorizations
 WHERE member_uuid = ? AND door_id = ?
   AND revoked_at_ms IS NULL
   AND (expires_at_ms IS NULL OR expires_at_ms > ?)
 LIMIT 1;
`, memberUUID, doorID, now).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("HasActiveAuthorization: %w", err)
	}
	return id, true, nil
}

func (s *DoorAuthorizationStore) ResolveModuleDoor(ctx context.Context, moduleID string) (store.ModuleDoorBinding, error) {
	var (
		moduleType string
		doorID     sql.NullString
		retiredMs  sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
SELECT m.module_type, m.door_id, d.retired_at_ms
FROM modules m
LEFT JOIN doors d ON d.door_id = m.door_id
WHERE m.module_id = ?;
`, moduleID).Scan(&moduleType, &doorID, &retiredMs)
	if err == sql.ErrNoRows {
		return store.ModuleDoorBinding{}, store.ErrNotFound
	}
	if err != nil {
		return store.ModuleDoorBinding{}, fmt.Errorf("ResolveModuleDoor: %w", err)
	}
	return store.ModuleDoorBinding{
		ModuleType:  store.ModuleType(moduleType),
		DoorID:      doorID.String,
		DoorRetired: retiredMs.Valid,
	}, nil
}

func (s *DoorAuthorizationStore) DoorRetired(ctx context.Context, doorID string) (bool, error) {
	var retiredMs sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT retired_at_ms FROM doors WHERE door_id = ?;`, doorID).Scan(&retiredMs)
	if err == sql.ErrNoRows {
		return false, store.ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("DoorRetired: %w", err)
	}
	return retiredMs.Valid, nil
}

// ── query helpers ─────────────────────────────────────────────────────────────

const doorAuthSelectSQL = `
SELECT authorization_id, member_uuid, door_id,
       granted_at_ms, COALESCE(granted_by_uuid,''),
       expires_at_ms, revoked_at_ms, COALESCE(revoked_by_uuid,''),
       COALESCE(revoked_reason,'')
FROM door_authorizations`

func scanDoorAuthRow(row rowScanner) (*store.DoorAuthorizationRecord, error) {
	var (
		id                   int64
		memberUUID, doorID   string
		grantedMs            int64
		grantedBy, revokedBy string
		revokedReason        string
		expiresMs, revokedMs sql.NullInt64
	)
	err := row.Scan(
		&id, &memberUUID, &doorID,
		&grantedMs, &grantedBy,
		&expiresMs, &revokedMs, &revokedBy, &revokedReason,
	)
	if err != nil {
		return nil, err
	}

	rec := &store.DoorAuthorizationRecord{
		AuthorizationID: id,
		MemberUUID:      memberUUID,
		DoorID:          doorID,
		GrantedAt:       time.UnixMilli(grantedMs).UTC(),
		GrantedByUUID:   grantedBy,
		RevokedByUUID:   revokedBy,
		RevokedReason:   store.RevokedReason(revokedReason),
	}
	if expiresMs.Valid {
		t := time.UnixMilli(expiresMs.Int64).UTC()
		rec.ExpiresAt = &t
	}
	if revokedMs.Valid {
		t := time.UnixMilli(revokedMs.Int64).UTC()
		rec.RevokedAt = &t
	}
	return rec, nil
}

func scanDoorAuthRows(rows *sql.Rows) ([]store.DoorAuthorizationRecord, error) {
	defer rows.Close()
	var auths []store.DoorAuthorizationRecord
	for rows.Next() {
		rec, err := scanDoorAuthRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan door_authorizations: %w", err)
		}
		auths = append(auths, *rec)
	}
	return auths, rows.Err()
}
