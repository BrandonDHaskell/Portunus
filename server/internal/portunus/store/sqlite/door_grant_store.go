package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type DoorGrantStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewDoorGrantStore(db *sql.DB, writer *dbpkg.Worker) *DoorGrantStore {
	return &DoorGrantStore{db: db, writer: writer}
}

func (s *DoorGrantStore) GrantAuthorization(ctx context.Context,
	credentialID, doorID, grantedByUUID string,
	expiresAt *time.Time, sched schedule.Schedule,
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
		// The service checks these too, before the write, for its messages;
		// checking them again here closes the gap between the two
		// (DB-INT-04). A grant on a retired door is also refused by
		// trg_door_grants_door_in_service.
		var retired sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT retired_at_ms FROM doors WHERE door_id = ?;`, doorID).Scan(&retired); err != nil {
			// A missing door fails the foreign key below; doors are never deleted.
			if err != sql.ErrNoRows {
				return fmt.Errorf("GrantAuthorization door: %w", err)
			}
		}
		if retired.Valid {
			return store.ErrDoorRetired
		}
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM credentials WHERE credential_id = ?;`, credentialID).Scan(&state); err != nil {
			if err == sql.ErrNoRows {
				return store.ErrNotFound
			}
			return fmt.Errorf("GrantAuthorization credential: %w", err)
		}
		switch store.CredentialState(state) {
		case store.CredentialStateInactive:
			return store.ErrGrantCredentialInactive
		case store.CredentialStateArchived:
			return store.ErrGrantCredentialArchived
		}
		var existing int
		err := tx.QueryRowContext(ctx, `
SELECT 1 FROM door_grants
 WHERE credential_id = ? AND door_id = ? AND revoked_at_ms IS NULL;
`, credentialID, doorID).Scan(&existing)
		if err == nil {
			return store.ErrAuthorizationAlreadyExists
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("GrantAuthorization conflict check: %w", err)
		}

		args := append([]any{credentialID, doorID, now, grantedByUUID, expiresAtMs}, scheduleArgs(sched)...)
		_, err = tx.ExecContext(ctx, insertGrantSQL, args...)
		if err != nil {
			return fmt.Errorf("GrantAuthorization insert: %w", err)
		}
		promoted, err = promoteCreated(ctx, tx, credentialID, now)
		return err
	})
	return promoted && err == nil, err
}

func (s *DoorGrantStore) SetGrantSchedule(ctx context.Context, credentialID, doorID string, sched schedule.Schedule) error {
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		args := append(scheduleArgs(sched), credentialID, doorID)
		res, err := tx.ExecContext(ctx, setScheduleSQL, args...)
		if err != nil {
			return fmt.Errorf("SetGrantSchedule: %w", err)
		}
		return requireOneRow(res, "SetGrantSchedule")
	})
}

func (s *DoorGrantStore) RevokeAuthorization(ctx context.Context,
	credentialID, doorID, revokedByUUID string,
) (bool, error) {
	now := time.Now().UTC().UnixMilli()
	var demoted []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE door_grants
   SET revoked_at_ms = ?, revoked_by_uuid = ?, revoked_reason = 'account'
 WHERE credential_id = ? AND door_id = ? AND revoked_at_ms IS NULL;
`, now, revokedByUUID, credentialID, doorID)
		if err != nil {
			return fmt.Errorf("RevokeAuthorization: %w", err)
		}
		if err := requireOneRow(res, "RevokeAuthorization"); err != nil {
			return err
		}
		demoted, err = demoteWithoutDoors(ctx, tx, []string{credentialID}, now)
		return err
	})
	return err == nil && len(demoted) > 0, err
}

func (s *DoorGrantStore) GetAuthorization(ctx context.Context,
	credentialID, doorID string,
) (*store.DoorGrantRecord, error) {
	row := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx,
		doorGrantSelectSQL+` WHERE credential_id = ? AND door_id = ? ORDER BY granted_at_ms DESC, grant_id DESC LIMIT 1;`,
		credentialID, doorID)
	rec, err := scanDoorGrantRow(row)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return rec, err
}

func (s *DoorGrantStore) ListByCredential(ctx context.Context, credentialID string) ([]store.DoorGrantRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx,
		doorGrantSelectSQL+` WHERE credential_id = ? ORDER BY granted_at_ms DESC, grant_id DESC;`, credentialID)
	if err != nil {
		return nil, fmt.Errorf("ListByCredential: %w", err)
	}
	return scanDoorGrantRows(rows)
}

func (s *DoorGrantStore) ListByDoor(ctx context.Context, doorID string) ([]store.DoorGrantRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx,
		doorGrantSelectSQL+` WHERE door_id = ? ORDER BY granted_at_ms DESC, grant_id DESC;`, doorID)
	if err != nil {
		return nil, fmt.Errorf("ListByDoor: %w", err)
	}
	return scanDoorGrantRows(rows)
}

func (s *DoorGrantStore) HasActiveAuthorization(ctx context.Context, credentialID, doorID string) (int64, bool, error) {
	var id int64
	now := time.Now().UTC().UnixMilli()
	err := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, `
SELECT grant_id FROM door_grants
 WHERE credential_id = ? AND door_id = ?
   AND revoked_at_ms IS NULL
   AND (expires_at_ms IS NULL OR expires_at_ms > ?)
 LIMIT 1;
`, credentialID, doorID, now).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("HasActiveAuthorization: %w", err)
	}
	return id, true, nil
}

func (s *DoorGrantStore) ResolveModuleDoor(ctx context.Context, moduleID string) (store.ModuleDoorBinding, error) {
	var (
		moduleType string
		doorID     sql.NullString
		retiredMs  sql.NullInt64
	)
	err := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, `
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

func (s *DoorGrantStore) DoorRetired(ctx context.Context, doorID string) (bool, error) {
	var retiredMs sql.NullInt64
	err := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, `SELECT retired_at_ms FROM doors WHERE door_id = ?;`, doorID).Scan(&retiredMs)
	if err == sql.ErrNoRows {
		return false, store.ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("DoorRetired: %w", err)
	}
	return retiredMs.Valid, nil
}

// ── query helpers ─────────────────────────────────────────────────────────────

var doorGrantSelectSQL = `
SELECT grant_id, credential_id, door_id,
       granted_at_ms, COALESCE(granted_by_uuid,''), COALESCE(granted_by_credential_id,''),
       expires_at_ms, revoked_at_ms, COALESCE(revoked_by_uuid,''),
       COALESCE(revoked_reason,''), ` + scheduleColumns + `
FROM door_grants`

func scanDoorGrantRow(row rowScanner) (*store.DoorGrantRecord, error) {
	var (
		id                   int64
		credentialID, doorID string
		grantedMs            int64
		grantedBy, revokedBy string
		grantedByCredential  string
		revokedReason        string
		expiresMs, revokedMs sql.NullInt64
	)
	var (
		applies int
		days    [7]struct {
			on            int
			start, length sql.NullInt64
		}
	)
	dest := []any{
		&id, &credentialID, &doorID,
		&grantedMs, &grantedBy, &grantedByCredential,
		&expiresMs, &revokedMs, &revokedBy, &revokedReason,
		&applies,
	}
	for i := range days {
		dest = append(dest, &days[i].on, &days[i].start, &days[i].length)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}

	rec := &store.DoorGrantRecord{
		GrantID:               id,
		CredentialID:          credentialID,
		DoorID:                doorID,
		GrantedAt:             time.UnixMilli(grantedMs).UTC(),
		GrantedByUUID:         grantedBy,
		GrantedByCredentialID: grantedByCredential,
		RevokedByUUID:         revokedBy,
		RevokedReason:         store.RevokedReason(revokedReason),
	}
	if expiresMs.Valid {
		t := time.UnixMilli(expiresMs.Int64).UTC()
		rec.ExpiresAt = &t
	}
	if revokedMs.Valid {
		t := time.UnixMilli(revokedMs.Int64).UTC()
		rec.RevokedAt = &t
	}
	rec.Schedule.Applies = applies == 1
	for i, d := range days {
		rec.Schedule.Days[i] = schedule.Day{On: d.on == 1, StartMinute: nullInt(d.start), DurationMinutes: nullInt(d.length)}
	}
	return rec, nil
}

// scheduleColumns are a grant's schedule columns in ISO day order;
// scheduleArgs gives the values in the same order.
var scheduleColumns, scheduleParams = func() (string, string) {
	cols := []string{"schedule_applies"}
	for _, d := range schedule.DayNames {
		cols = append(cols, d, d+"_start_minute", d+"_duration_minutes")
	}
	return strings.Join(cols, ", "), strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
}()

// insertGrantSQL and setScheduleSQL write a grant with its schedule columns.
var (
	//nolint:gosec // G202: scheduleColumns and scheduleParams are fixed text; values are bound
	insertGrantSQL = `
INSERT INTO door_grants(
  credential_id, door_id, granted_at_ms, granted_by_uuid, expires_at_ms, ` + scheduleColumns + `)
VALUES (?, ?, ?, ?, ?, ` + scheduleParams + `);`
	//nolint:gosec // G202: scheduleColumns and scheduleParams are fixed text; values are bound
	setScheduleSQL = `
UPDATE door_grants SET (` + scheduleColumns + `) = (` + scheduleParams + `)
 WHERE credential_id = ? AND door_id = ? AND revoked_at_ms IS NULL;`
)

// scheduleColumnsOf is scheduleColumns qualified by a table alias.
func scheduleColumnsOf(alias string) string {
	cols := strings.Split(scheduleColumns, ", ")
	for i, c := range cols {
		cols[i] = alias + "." + c
	}
	return strings.Join(cols, ", ")
}

func scheduleArgs(s schedule.Schedule) []any {
	args := []any{boolInt(s.Applies)}
	for _, d := range s.Days {
		args = append(args, boolInt(d.On), d.StartMinute, d.DurationMinutes)
	}
	return args
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullInt(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

func scanDoorGrantRows(rows *sql.Rows) ([]store.DoorGrantRecord, error) {
	defer rows.Close()
	var auths []store.DoorGrantRecord
	for rows.Next() {
		rec, err := scanDoorGrantRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan door_grants: %w", err)
		}
		auths = append(auths, *rec)
	}
	return auths, rows.Err()
}
