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

type ModuleAdminStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewModuleAdminStore(db *sql.DB, writer *dbpkg.Worker) *ModuleAdminStore {
	return &ModuleAdminStore{db: db, writer: writer}
}

// moduleLifecycle reads the commissioned/revoked state of one module inside a
// transaction, mapping a missing row to ErrNotFound.
func moduleLifecycle(ctx context.Context, tx *sql.Tx, moduleID string) (commissioned, revoked bool, err error) {
	var commissionedMs, revokedMs sql.NullInt64
	err = tx.QueryRowContext(ctx, `
SELECT commissioned_at_ms, revoked_at_ms FROM modules WHERE module_id = ?;
`, moduleID).Scan(&commissionedMs, &revokedMs)
	if err == sql.ErrNoRows {
		return false, false, store.ErrNotFound
	}
	if err != nil {
		return false, false, fmt.Errorf("module lifecycle %s: %w", moduleID, err)
	}
	return commissionedMs.Valid, revokedMs.Valid, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *ModuleAdminStore) CommissionModule(ctx context.Context, moduleID, doorID string, details store.ModuleDetails, moduleType store.ModuleType) error {
	moduleID = strings.TrimSpace(moduleID)
	if moduleID == "" {
		return fmt.Errorf("module_id is required")
	}
	now := time.Now().UTC().UnixMilli()

	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		commissioned, revoked, err := moduleLifecycle(ctx, tx, moduleID)
		if err != nil {
			return err
		}
		if revoked {
			return store.ErrModuleRevoked
		}
		if commissioned {
			return store.ErrModuleAlreadyCommissioned
		}
		// Checked again inside the write (DB-INT-04); also refused by
		// trg_modules_door_in_service.
		if doorID != "" {
			var retired sql.NullInt64
			err := tx.QueryRowContext(ctx, `SELECT retired_at_ms FROM doors WHERE door_id = ?;`, doorID).Scan(&retired)
			if err != nil && err != sql.ErrNoRows {
				return fmt.Errorf("CommissionModule door: %w", err)
			}
			if retired.Valid {
				return store.ErrDoorRetired
			}
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE modules
SET door_id            = ?,
    display_name       = ?,
    location           = ?,
    module_type        = ?,
    enabled            = 1,
    commissioned_at_ms = ?,
    updated_at_ms      = ?
WHERE module_id = ?;
`, nullIfEmpty(doorID), details.DisplayName, nullIfEmpty(details.Location), string(moduleType), now, now, moduleID); err != nil {
			return fmt.Errorf("CommissionModule %s: %w", moduleID, err)
		}
		return nil
	})
}

func (s *ModuleAdminStore) ReplaceModule(ctx context.Context, oldID, newID string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		commissioned, revoked, err := moduleLifecycle(ctx, tx, oldID)
		if err != nil {
			return fmt.Errorf("old module: %w", err)
		}
		if revoked {
			return fmt.Errorf("old module: %w", store.ErrModuleRevoked)
		}
		if !commissioned {
			return fmt.Errorf("old module: %w", store.ErrModuleNotCommissioned)
		}
		commissioned, revoked, err = moduleLifecycle(ctx, tx, newID)
		if err != nil {
			return fmt.Errorf("new module: %w", err)
		}
		if revoked {
			return fmt.Errorf("new module: %w", store.ErrModuleRevoked)
		}
		if commissioned {
			return fmt.Errorf("new module: %w", store.ErrModuleAlreadyCommissioned)
		}

		// Commission first, then revoke: within the transaction the order
		// only matters for clarity, and a failure at either step rolls both
		// back, leaving the old module in service.
		if _, err := tx.ExecContext(ctx, `
UPDATE modules
SET (door_id, display_name, location, module_type) =
      (SELECT door_id, display_name, location, module_type FROM modules WHERE module_id = ?),
    enabled            = 1,
    commissioned_at_ms = ?,
    updated_at_ms      = ?
WHERE module_id = ?;
`, oldID, now, now, newID); err != nil {
			return fmt.Errorf("ReplaceModule commission %s: %w", newID, err)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE modules
SET enabled       = 0,
    revoked_at_ms = ?,
    updated_at_ms = ?
WHERE module_id = ?;
`, now, now, oldID); err != nil {
			return fmt.Errorf("ReplaceModule revoke %s: %w", oldID, err)
		}
		return nil
	})
}

func (s *ModuleAdminStore) UpdateModuleDetails(ctx context.Context, moduleID string, details store.ModuleDetails) (store.ModuleDetails, error) {
	moduleID = strings.TrimSpace(moduleID)
	now := time.Now().UTC().UnixMilli()

	var prev store.ModuleDetails
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var name, loc sql.NullString
		var revokedMs sql.NullInt64
		err := tx.QueryRowContext(ctx, `
SELECT display_name, location, revoked_at_ms FROM modules WHERE module_id = ?;
`, moduleID).Scan(&name, &loc, &revokedMs)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("UpdateModuleDetails read: %w", err)
		}
		if revokedMs.Valid {
			return store.ErrModuleRevoked
		}
		prev = store.ModuleDetails{DisplayName: name.String, Location: loc.String}
		if _, err := tx.ExecContext(ctx, `
UPDATE modules SET display_name = ?, location = ?, updated_at_ms = ?
WHERE module_id = ?;
`, details.DisplayName, nullIfEmpty(details.Location), now, moduleID); err != nil {
			return fmt.Errorf("UpdateModuleDetails: %w", err)
		}
		return nil
	})
	return prev, err
}

func (s *ModuleAdminStore) RevokeModule(ctx context.Context, moduleID string) error {
	moduleID = strings.TrimSpace(moduleID)
	now := time.Now().UTC().UnixMilli()

	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, revoked, err := moduleLifecycle(ctx, tx, moduleID)
		if err != nil {
			return err
		}
		if revoked {
			return store.ErrModuleRevoked
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE modules
SET enabled       = 0,
    revoked_at_ms = ?,
    updated_at_ms = ?
WHERE module_id = ?;
`, now, now, moduleID); err != nil {
			return fmt.Errorf("RevokeModule: %w", err)
		}
		return nil
	})
}

const moduleSelectSQL = `
SELECT module_id, door_id, display_name, location, module_type, enabled,
       commissioned_at_ms, revoked_at_ms, last_seen_at_ms,
       last_ip, last_fw_version, last_wifi_rssi, created_at_ms
FROM modules`

func (s *ModuleAdminStore) GetModule(ctx context.Context, moduleID string) (*store.ModuleRecord, error) {
	rec, err := scanModule(dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, moduleSelectSQL+` WHERE module_id = ?;`, moduleID))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return rec, err
}

func (s *ModuleAdminStore) ListModules(ctx context.Context) ([]store.ModuleRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, moduleSelectSQL+` ORDER BY created_at_ms DESC;`)
	if err != nil {
		return nil, fmt.Errorf("ListModules: %w", err)
	}
	defer rows.Close()

	var modules []store.ModuleRecord
	for rows.Next() {
		rec, err := scanModule(rows)
		if err != nil {
			return nil, fmt.Errorf("ListModules scan: %w", err)
		}
		modules = append(modules, *rec)
	}
	return modules, rows.Err()
}

func (s *ModuleAdminStore) RegisterDoor(ctx context.Context, doorID, name, location string) error {
	now := time.Now().UTC().UnixMilli()

	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// A plain insert: an ID that was ever used, even by a retired door,
		// is never handed out again.
		res, err := tx.ExecContext(ctx, `
INSERT INTO doors(door_id, name, location, created_at_ms, updated_at_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(door_id) DO NOTHING;
`, doorID, name, location, now, now)
		if err != nil {
			return fmt.Errorf("RegisterDoor: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrDoorIDTaken
		}
		return nil
	})
}

const doorSelectSQL = `
SELECT door_id, name, COALESCE(location,''), created_at_ms, retired_at_ms
FROM doors`

func (s *ModuleAdminStore) GetDoor(ctx context.Context, doorID string) (*store.DoorRecord, error) {
	rec, err := scanDoor(dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, doorSelectSQL+` WHERE door_id = ?;`, doorID))
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("GetDoor: %w", err)
	}
	return rec, nil
}

func (s *ModuleAdminStore) ListDoors(ctx context.Context) ([]store.DoorRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, doorSelectSQL+` ORDER BY created_at_ms DESC;`)
	if err != nil {
		return nil, fmt.Errorf("ListDoors: %w", err)
	}
	defer rows.Close()

	var doors []store.DoorRecord
	for rows.Next() {
		rec, err := scanDoor(rows)
		if err != nil {
			return nil, fmt.Errorf("ListDoors scan: %w", err)
		}
		doors = append(doors, *rec)
	}
	return doors, rows.Err()
}

func (s *ModuleAdminStore) RetireDoor(ctx context.Context, doorID, actorUUID string) (int, []string, error) {
	now := time.Now().UTC().UnixMilli()
	var revokedGrants int
	var demoted []string

	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var retiredMs sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT retired_at_ms FROM doors WHERE door_id = ?;`, doorID).Scan(&retiredMs)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("RetireDoor read: %w", err)
		}
		if retiredMs.Valid {
			return store.ErrDoorRetired
		}

		var active int
		if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM modules
WHERE door_id = ? AND commissioned_at_ms IS NOT NULL AND revoked_at_ms IS NULL;
`, doorID).Scan(&active); err != nil {
			return fmt.Errorf("RetireDoor active modules: %w", err)
		}
		if active > 0 {
			return store.ErrDoorHasActiveModules
		}

		rows, err := tx.QueryContext(ctx, `
UPDATE door_grants
   SET revoked_at_ms = ?, revoked_by_uuid = ?, revoked_reason = 'door_retired'
 WHERE door_id = ? AND revoked_at_ms IS NULL
RETURNING credential_id;
`, now, nullIfEmpty(actorUUID), doorID)
		if err != nil {
			return fmt.Errorf("RetireDoor revoke grants: %w", err)
		}
		var credentials []string
		for rows.Next() {
			var m string
			if err := rows.Scan(&m); err != nil {
				_ = rows.Close()
				return fmt.Errorf("RetireDoor revoke grants: %w", err)
			}
			credentials = append(credentials, m)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("RetireDoor revoke grants: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("RetireDoor revoke grants: %w", err)
		}
		revokedGrants = len(credentials)
		if demoted, err = demoteWithoutDoors(ctx, tx, credentials, now); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
UPDATE doors SET retired_at_ms = ?, retired_by_uuid = ?, updated_at_ms = ?
WHERE door_id = ?;
`, now, nullIfEmpty(actorUUID), now, doorID); err != nil {
			return fmt.Errorf("RetireDoor: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return revokedGrants, demoted, nil
}

// ── scan helpers ─────────────────────────────────────────────────────────────

func scanDoor(row rowScanner) (*store.DoorRecord, error) {
	var (
		id, name, loc string
		createdMs     int64
		retiredMs     sql.NullInt64
	)
	if err := row.Scan(&id, &name, &loc, &createdMs, &retiredMs); err != nil {
		return nil, err
	}
	rec := &store.DoorRecord{
		DoorID:    id,
		Name:      name,
		Location:  loc,
		CreatedAt: time.UnixMilli(createdMs).UTC(),
	}
	if retiredMs.Valid {
		t := time.UnixMilli(retiredMs.Int64).UTC()
		rec.RetiredAt = &t
	}
	return rec, nil
}

func scanModule(row rowScanner) (*store.ModuleRecord, error) {
	var (
		moduleID       string
		doorID         sql.NullString
		displayName    sql.NullString
		location       sql.NullString
		moduleType     string
		enabled        int
		commissionedMs sql.NullInt64
		revokedMs      sql.NullInt64
		seenMs         sql.NullInt64
		lastIP         sql.NullString
		lastFW         sql.NullString
		lastRSSI       sql.NullInt64
		createdMs      int64
	)
	if err := row.Scan(
		&moduleID, &doorID, &displayName, &location, &moduleType, &enabled,
		&commissionedMs, &revokedMs, &seenMs,
		&lastIP, &lastFW, &lastRSSI, &createdMs,
	); err != nil {
		return nil, err
	}

	rec := &store.ModuleRecord{
		ModuleID:      moduleID,
		DoorID:        doorID.String,
		DisplayName:   displayName.String,
		Location:      location.String,
		ModuleType:    store.ModuleType(moduleType),
		Enabled:       enabled == 1,
		CreatedAt:     time.UnixMilli(createdMs).UTC(),
		LastIP:        lastIP.String,
		LastFWVersion: lastFW.String,
	}
	if commissionedMs.Valid {
		t := time.UnixMilli(commissionedMs.Int64).UTC()
		rec.CommissionedAt = &t
	}
	if revokedMs.Valid {
		t := time.UnixMilli(revokedMs.Int64).UTC()
		rec.RevokedAt = &t
	}
	if seenMs.Valid {
		t := time.UnixMilli(seenMs.Int64).UTC()
		rec.LastSeenAt = &t
	}
	if lastRSSI.Valid {
		v := int(lastRSSI.Int64)
		rec.LastWiFiRSSI = &v
	}
	return rec, nil
}
