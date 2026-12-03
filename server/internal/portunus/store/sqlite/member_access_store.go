package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type MemberAccessStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewMemberAccessStore(db *sql.DB, writer *dbpkg.Worker) *MemberAccessStore {
	return &MemberAccessStore{db: db, writer: writer}
}

func (s *MemberAccessStore) CreateMember(ctx context.Context,
	uuid, createdByUUID string,
	expiresAt *time.Time, inactivityLimitDays *int,
) error {
	now := time.Now().UTC().UnixMilli()
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO member_access(
  uuid, enabled,
  expires_at_ms, inactivity_limit_days,
  created_at_ms, created_by_uuid,
  lifecycle_state, state_changed_at_ms)
VALUES (?, 1, ?, ?, ?, ?, 'created', ?);
`, uuid, expiresAtMs, inactivityLimitDays, now, nullIfEmpty(createdByUUID), now)
		if err != nil {
			return fmt.Errorf("CreateMember: %w", err)
		}
		return nil
	})
}

func (s *MemberAccessStore) CreateSponsoredMember(ctx context.Context, uuid string, credentialHash []byte, sponsorUUID, moduleID string) error {
	if len(credentialHash) != 32 {
		return fmt.Errorf("credential_hash must be 32 bytes, got %d", len(credentialHash))
	}
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var existing string
		err := tx.QueryRowContext(ctx, `SELECT uuid FROM member_access WHERE credential_hash = ?;`, credentialHash).Scan(&existing)
		if err == nil {
			return store.ErrMemberCredentialConflict
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("CreateSponsoredMember conflict check: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO member_access(
  uuid, credential_hash, enabled, created_at_ms,
  lifecycle_state, state_changed_at_ms, sponsored_by_uuid, enrolled_at_module_id)
VALUES (?, ?, 1, ?, 'created', ?, ?, ?);
`, uuid, credentialHash, now, now, nullIfEmpty(sponsorUUID), nullIfEmpty(moduleID)); err != nil {
			return fmt.Errorf("CreateSponsoredMember: %w", err)
		}
		return nil
	})
}

func (s *MemberAccessStore) GetMember(ctx context.Context, uuid string) (*store.MemberAccessRecord, error) {
	row := s.db.QueryRowContext(ctx, memberAccessSelectSQL+` WHERE uuid = ?;`, uuid)
	rec, err := scanMemberAccessRow(row)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return rec, err
}

func (s *MemberAccessStore) GetMemberByCredential(ctx context.Context, credentialHash []byte) (*store.MemberAccessRecord, error) {
	row := s.db.QueryRowContext(ctx, memberAccessSelectSQL+` WHERE credential_hash = ?;`, credentialHash)
	rec, err := scanMemberAccessRow(row)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return rec, err
}

func (s *MemberAccessStore) ListMembers(ctx context.Context) ([]store.MemberAccessRecord, error) {
	rows, err := s.db.QueryContext(ctx, memberAccessSelectSQL+` ORDER BY created_at_ms DESC;`)
	if err != nil {
		return nil, fmt.Errorf("ListMembers: %w", err)
	}
	return scanMemberAccessRows(rows)
}

// MemberLabels looks the UUIDs up in one query: they are bound as a single
// JSON array and expanded by json_each, so no SQL is built from them.
func (s *MemberAccessStore) MemberLabels(ctx context.Context, uuids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(uuids) == 0 {
		return out, nil
	}
	list, err := json.Marshal(uuids)
	if err != nil {
		return nil, fmt.Errorf("MemberLabels: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT uuid, label FROM member_access
WHERE label IS NOT NULL AND uuid IN (SELECT value FROM json_each(?));`, string(list))
	if err != nil {
		return nil, fmt.Errorf("MemberLabels: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			return nil, fmt.Errorf("MemberLabels scan: %w", err)
		}
		out[id] = label
	}
	return out, rows.Err()
}

func (s *MemberAccessStore) ListCreated(ctx context.Context) ([]store.MemberAccessRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		memberAccessSelectSQL+` WHERE lifecycle_state = 'created' ORDER BY created_at_ms ASC;`)
	if err != nil {
		return nil, fmt.Errorf("ListCreated: %w", err)
	}
	return scanMemberAccessRows(rows)
}

func (s *MemberAccessStore) SetEnabled(ctx context.Context, uuid string, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE member_access SET enabled = ? WHERE uuid = ?;`, v, uuid)
		if err != nil {
			return fmt.Errorf("SetEnabled: %w", err)
		}
		return requireOneRow(res, "SetEnabled")
	})
}

func (s *MemberAccessStore) AttachCredential(ctx context.Context, uuid string, credentialHash []byte) error {
	if len(credentialHash) != 32 {
		return fmt.Errorf("credential_hash must be 32 bytes, got %d", len(credentialHash))
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// Pre-check for a meaningful duplicate error before hitting the UNIQUE constraint.
		var existingUUID string
		err := tx.QueryRowContext(ctx,
			`SELECT uuid FROM member_access WHERE credential_hash = ?;`, credentialHash,
		).Scan(&existingUUID)
		if err == nil {
			return store.ErrMemberCredentialConflict
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("AttachCredential conflict check: %w", err)
		}

		res, err := tx.ExecContext(ctx,
			`UPDATE member_access SET credential_hash = ? WHERE uuid = ?;`, credentialHash, uuid)
		if err != nil {
			return fmt.Errorf("AttachCredential: %w", err)
		}
		return requireOneRow(res, "AttachCredential")
	})
}

func (s *MemberAccessStore) RecordGrantedAccess(ctx context.Context, uuid string, t time.Time) (bool, error) {
	ms := t.UTC().UnixMilli()
	activated := false
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM member_access WHERE uuid = ?;`, uuid).Scan(&state)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("RecordGrantedAccess: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE member_access SET last_access_at_ms = ? WHERE uuid = ?;`, ms, uuid); err != nil {
			return fmt.Errorf("RecordGrantedAccess: %w", err)
		}
		if state != string(store.MemberStatePendingPermission) {
			return nil
		}
		// The first successful scan since the member got its doors makes it
		// active; activated_at_ms keeps the very first one.
		if _, err := tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'active', state_changed_at_ms = ?,
       activated_at_ms = COALESCE(activated_at_ms, ?)
 WHERE uuid = ? AND lifecycle_state = 'pending_permission_assignment';
`, ms, ms, uuid); err != nil {
			return fmt.Errorf("RecordGrantedAccess activate: %w", err)
		}
		activated = true
		return nil
	})
	return activated && err == nil, err
}

func (s *MemberAccessStore) ArchiveMember(ctx context.Context, uuid, archivedByUUID string, clearLabel bool) ([]string, error) {
	now := time.Now().UTC().UnixMilli()
	var revoked []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'archived', inactive_reason = NULL, state_changed_at_ms = ?,
       archived_at_ms = ?, archived_by_uuid = ?,
       label = CASE WHEN ? THEN NULL ELSE label END
 WHERE uuid = ?;
`, now, now, nullIfEmpty(archivedByUUID), clearLabel, uuid)
		if err != nil {
			return fmt.Errorf("ArchiveMember: %w", err)
		}
		if err := requireOneRow(res, "ArchiveMember"); err != nil {
			return err
		}
		revoked, err = revokeArchivedGrants(ctx, tx, uuid, archivedByUUID, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return revoked, nil
}

// revokeArchivedGrants revokes a member's active grants because it was
// archived, recording that reason so a restore can give exactly these doors
// back. It returns their door IDs, sorted.
func revokeArchivedGrants(ctx context.Context, tx *sql.Tx, uuid, actorUUID string, nowMs int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
UPDATE door_authorizations
   SET revoked_at_ms = ?, revoked_by_uuid = ?, revoked_reason = 'member_archived'
 WHERE member_uuid = ? AND revoked_at_ms IS NULL
RETURNING door_id;
`, nowMs, nullIfEmpty(actorUUID), uuid)
	if err != nil {
		return nil, fmt.Errorf("revoke archived member's grants: %w", err)
	}
	defer rows.Close()
	var doors []string
	for rows.Next() {
		var door string
		if err := rows.Scan(&door); err != nil {
			return nil, fmt.Errorf("revoke archived member's grants: %w", err)
		}
		doors = append(doors, door)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("revoke archived member's grants: %w", err)
	}
	slices.Sort(doors)
	return doors, nil
}

func (s *MemberAccessStore) SetMemberLabel(ctx context.Context, uuid, label string) error {
	var v any // "" is stored as NULL: no label
	if label != "" {
		v = label
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE member_access SET label = ? WHERE uuid = ?;`, v, uuid)
		if err != nil {
			return fmt.Errorf("SetMemberLabel: %w", err)
		}
		return requireOneRow(res, "SetMemberLabel")
	})
}

func (s *MemberAccessStore) InactivateByHardDeadline(ctx context.Context, cutoff time.Time) ([]string, error) {
	ms := cutoff.UTC().UnixMilli()
	return s.expire(ctx, "InactivateByHardDeadline", `
UPDATE member_access
   SET lifecycle_state = 'inactive', inactive_reason = 'hard_expiry', state_changed_at_ms = ?
 WHERE lifecycle_state IN ('active', 'pending_permission_assignment')
   AND expires_at_ms IS NOT NULL
   AND expires_at_ms <= ?
RETURNING uuid;
`, ms, ms)
}

func (s *MemberAccessStore) InactivateByInactivity(ctx context.Context, now time.Time) ([]string, error) {
	// The clock runs from the later of the last scan and entering the
	// current state, so a member who just got doors, or was just reactivated,
	// gets the whole window.
	ms := now.UTC().UnixMilli()
	return s.expire(ctx, "InactivateByInactivity", `
UPDATE member_access
   SET lifecycle_state = 'inactive', inactive_reason = 'inactivity', state_changed_at_ms = ?
 WHERE lifecycle_state IN ('active', 'pending_permission_assignment')
   AND inactivity_limit_days IS NOT NULL
   AND MAX(COALESCE(last_access_at_ms, 0), state_changed_at_ms)
       + (inactivity_limit_days * 86400000) <= ?
RETURNING uuid;
`, ms, ms)
}

func (s *MemberAccessStore) ArchiveInactive(ctx context.Context, now time.Time, afterDays int) ([]string, error) {
	nowMs := now.UTC().UnixMilli()
	var archived []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		archived = nil
		rows, err := tx.QueryContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'archived', inactive_reason = NULL, state_changed_at_ms = ?,
       archived_at_ms = ?, archived_by_uuid = NULL
 WHERE lifecycle_state = 'inactive'
   AND state_changed_at_ms + ? <= ?
RETURNING uuid;
`, nowMs, nowMs, int64(afterDays)*86400000, nowMs)
		if err != nil {
			return fmt.Errorf("ArchiveInactive: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("ArchiveInactive: %w", err)
			}
			archived = append(archived, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("ArchiveInactive: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("ArchiveInactive: %w", err)
		}
		for _, id := range archived {
			if _, err := revokeArchivedGrants(ctx, tx, id, "", nowMs); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(archived)
	return archived, nil
}

// expire runs one expiry UPDATE ... RETURNING uuid and returns the members
// it expired, sorted, so each can be audited.
func (s *MemberAccessStore) expire(ctx context.Context, op, query string, args ...any) ([]string, error) {
	var expired []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		expired = nil
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("%s: %w", op, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("%s: %w", op, err)
			}
			expired = append(expired, id)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(expired)
	return expired, nil
}

func (s *MemberAccessStore) ReactivateMember(ctx context.Context, uuid string, expiresAt *time.Time, setExpiry bool) error {
	nowMs := time.Now().UTC().UnixMilli()
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM member_access WHERE uuid = ?;`, uuid).Scan(&state)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("ReactivateMember: %w", err)
		}
		if state != string(store.MemberStateInactive) {
			return store.ErrMemberNotInactive
		}
		_, err = tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'pending_permission_assignment', inactive_reason = NULL,
       state_changed_at_ms = ?,
       expires_at_ms = CASE WHEN ? THEN ? ELSE expires_at_ms END
 WHERE uuid = ?;
`, nowMs, setExpiry, expiresAtMs, uuid)
		if err != nil {
			return fmt.Errorf("ReactivateMember: %w", err)
		}
		return nil
	})
}

func (s *MemberAccessStore) ActivateMember(ctx context.Context, uuid string, now time.Time) error {
	nowMs := now.UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var state string
		var doors int
		err := tx.QueryRowContext(ctx, `
SELECT m.lifecycle_state,
       (SELECT COUNT(*) FROM door_authorizations a
         WHERE a.member_uuid = m.uuid AND a.revoked_at_ms IS NULL
           AND (a.expires_at_ms IS NULL OR a.expires_at_ms > ?))
  FROM member_access m WHERE m.uuid = ?;`, nowMs, uuid).Scan(&state, &doors)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("ActivateMember: %w", err)
		}
		if state != string(store.MemberStatePendingPermission) {
			return store.ErrMemberNotPending
		}
		if doors == 0 {
			return store.ErrMemberNoActiveDoor
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'active', state_changed_at_ms = ?,
       activated_at_ms = COALESCE(activated_at_ms, ?)
 WHERE uuid = ? AND lifecycle_state = 'pending_permission_assignment';
`, nowMs, nowMs, uuid); err != nil {
			return fmt.Errorf("ActivateMember: %w", err)
		}
		return nil
	})
}

func (s *MemberAccessStore) RestoreMember(ctx context.Context, uuid, restoredByUUID string) (store.RestoreResult, error) {
	nowMs := time.Now().UTC().UnixMilli()
	var res store.RestoreResult
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res = store.RestoreResult{}
		var state string
		var archivedMs sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state, archived_at_ms FROM member_access WHERE uuid = ?;`, uuid).
			Scan(&state, &archivedMs)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("RestoreMember: %w", err)
		}
		if state != string(store.MemberStateArchived) {
			return store.ErrMemberNotArchived
		}

		// Only the doors the most recent archiving revoked: an earlier
		// archiving's doors were already given back, or chosen not to be.
		type revoked struct {
			door      string
			expiresMs sql.NullInt64
			retired   bool
		}
		var grants []revoked
		if archivedMs.Valid {
			rows, err := tx.QueryContext(ctx, `
SELECT a.door_id, a.expires_at_ms, d.retired_at_ms IS NOT NULL
  FROM door_authorizations a JOIN doors d ON d.door_id = a.door_id
 WHERE a.member_uuid = ? AND a.revoked_reason = 'member_archived' AND a.revoked_at_ms = ?
 ORDER BY a.door_id;
`, uuid, archivedMs.Int64)
			if err != nil {
				return fmt.Errorf("RestoreMember grants: %w", err)
			}
			for rows.Next() {
				var g revoked
				if err := rows.Scan(&g.door, &g.expiresMs, &g.retired); err != nil {
					_ = rows.Close()
					return fmt.Errorf("RestoreMember grants: %w", err)
				}
				grants = append(grants, g)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("RestoreMember grants: %w", err)
			}
			if err := rows.Close(); err != nil {
				return fmt.Errorf("RestoreMember grants: %w", err)
			}
		}

		for _, g := range grants {
			switch {
			case g.retired:
				res.Skipped = append(res.Skipped, store.SkippedGrant{DoorID: g.door, Why: "door_retired"})
				continue
			case g.expiresMs.Valid && g.expiresMs.Int64 <= nowMs:
				res.Skipped = append(res.Skipped, store.SkippedGrant{DoorID: g.door, Why: "grant_expired"})
				continue
			}
			var held int
			err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM door_authorizations
 WHERE member_uuid = ? AND door_id = ? AND revoked_at_ms IS NULL;`, uuid, g.door).Scan(&held)
			if err != nil {
				return fmt.Errorf("RestoreMember: %w", err)
			}
			if held > 0 {
				res.Skipped = append(res.Skipped, store.SkippedGrant{DoorID: g.door, Why: "already_held"})
				continue
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO door_authorizations(member_uuid, door_id, granted_at_ms, granted_by_uuid, expires_at_ms)
VALUES (?, ?, ?, ?, ?);`, uuid, g.door, nowMs, nullIfEmpty(restoredByUUID), g.expiresMs); err != nil {
				return fmt.Errorf("RestoreMember grant %s: %w", g.door, err)
			}
			res.Restored = append(res.Restored, g.door)
		}

		res.State = store.MemberStateCreated
		if len(res.Restored) > 0 {
			res.State = store.MemberStatePendingPermission
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = ?, inactive_reason = NULL, state_changed_at_ms = ?,
       restored_at_ms = ?, restored_by_uuid = ?
 WHERE uuid = ?;
`, string(res.State), nowMs, nowMs, nullIfEmpty(restoredByUUID), uuid); err != nil {
			return fmt.Errorf("RestoreMember: %w", err)
		}
		return nil
	})
	if err != nil {
		return store.RestoreResult{}, err
	}
	return res, nil
}

func (s *MemberAccessStore) UpdateMemberPolicy(ctx context.Context, uuid string, expiresAt *time.Time, inactivityLimitDays *int) error {
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE member_access SET expires_at_ms = ?, inactivity_limit_days = ? WHERE uuid = ?;`,
			expiresAtMs, inactivityLimitDays, uuid)
		if err != nil {
			return fmt.Errorf("UpdateMemberPolicy: %w", err)
		}
		return requireOneRow(res, "UpdateMemberPolicy")
	})
}

func (s *MemberAccessStore) ArchiveStaleCreated(ctx context.Context, now time.Time, ttlDays int) (int64, error) {
	nowMs := now.UTC().UnixMilli()
	ttlMs := int64(ttlDays) * 86400000
	var count int64
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// A created member holds no active grant, so there is nothing to
		// revoke.
		res, err := tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'archived', state_changed_at_ms = ?,
       archived_at_ms = ?, archived_by_uuid = NULL
 WHERE lifecycle_state = 'created'
   AND state_changed_at_ms + ? < ?;
`, nowMs, nowMs, ttlMs, nowMs)
		if err != nil {
			return fmt.Errorf("ArchiveStaleCreated: %w", err)
		}
		count, _ = res.RowsAffected()
		return nil
	})
	return count, err
}

// ── query helpers ─────────────────────────────────────────────────────────────

const memberAccessSelectSQL = `
SELECT uuid, credential_hash, lifecycle_state, COALESCE(inactive_reason,''),
       state_changed_at_ms, enabled,
       expires_at_ms, inactivity_limit_days, activated_at_ms, last_access_at_ms,
       created_at_ms, COALESCE(created_by_uuid,''),
       COALESCE(promoted_from_uuid,''),
       archived_at_ms, COALESCE(archived_by_uuid,''), COALESCE(label,''),
       restored_at_ms, COALESCE(restored_by_uuid,''),
       COALESCE(sponsored_by_uuid,''), COALESCE(enrolled_at_module_id,'')
FROM member_access`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMemberAccessRow(row rowScanner) (*store.MemberAccessRecord, error) {
	var (
		uuid, state, inactiveReason string
		stateChangedMs              int64
		credHash                    []byte
		enabled                     int
		expiresMs, activatedMs      sql.NullInt64
		lastAccessMs                sql.NullInt64
		inactivityDays              sql.NullInt64
		createdMs                   int64
		createdBy, promotedFrom     string
		archivedMs, restoredMs      sql.NullInt64
		archivedBy, label           string
		restoredBy                  string
		sponsoredBy, enrolledAt     string
	)
	err := row.Scan(
		&uuid, &credHash, &state, &inactiveReason, &stateChangedMs, &enabled,
		&expiresMs, &inactivityDays, &activatedMs, &lastAccessMs,
		&createdMs, &createdBy, &promotedFrom,
		&archivedMs, &archivedBy, &label,
		&restoredMs, &restoredBy,
		&sponsoredBy, &enrolledAt,
	)
	if err != nil {
		return nil, err
	}

	rec := &store.MemberAccessRecord{
		UUID:               uuid,
		CredentialHash:     credHash,
		State:              store.MemberState(state),
		InactiveReason:     store.InactiveReason(inactiveReason),
		StateChangedAt:     time.UnixMilli(stateChangedMs).UTC(),
		Enabled:            enabled == 1,
		CreatedAt:          time.UnixMilli(createdMs).UTC(),
		CreatedByUUID:      createdBy,
		PromotedFromUUID:   promotedFrom,
		Label:              label,
		ArchivedByUUID:     archivedBy,
		RestoredByUUID:     restoredBy,
		SponsoredByUUID:    sponsoredBy,
		EnrolledAtModuleID: enrolledAt,
	}
	if restoredMs.Valid {
		t := time.UnixMilli(restoredMs.Int64).UTC()
		rec.RestoredAt = &t
	}
	if expiresMs.Valid {
		t := time.UnixMilli(expiresMs.Int64).UTC()
		rec.ExpiresAt = &t
	}
	if inactivityDays.Valid {
		v := int(inactivityDays.Int64)
		rec.InactivityLimitDays = &v
	}
	if activatedMs.Valid {
		t := time.UnixMilli(activatedMs.Int64).UTC()
		rec.ActivatedAt = &t
	}
	if lastAccessMs.Valid {
		t := time.UnixMilli(lastAccessMs.Int64).UTC()
		rec.LastAccessAt = &t
	}
	if archivedMs.Valid {
		t := time.UnixMilli(archivedMs.Int64).UTC()
		rec.ArchivedAt = &t
	}
	return rec, nil
}

func scanMemberAccessRows(rows *sql.Rows) ([]store.MemberAccessRecord, error) {
	defer rows.Close()
	var members []store.MemberAccessRecord
	for rows.Next() {
		rec, err := scanMemberAccessRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan member_access: %w", err)
		}
		members = append(members, *rec)
	}
	return members, rows.Err()
}

func requireOneRow(res sql.Result, op string) error {
	n, _ := res.RowsAffected()
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}
