package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type CredentialStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewCredentialStore(db *sql.DB, writer *dbpkg.Worker) *CredentialStore {
	return &CredentialStore{db: db, writer: writer}
}

func (s *CredentialStore) CreateCredential(ctx context.Context,
	uuid, createdByUUID string, credentialHash []byte,
	expiresAt *time.Time, inactivityLimitDays *int,
) error {
	if len(credentialHash) != 32 {
		return fmt.Errorf("credential_hash must be 32 bytes, got %d", len(credentialHash))
	}
	now := time.Now().UTC().UnixMilli()
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := credentialFree(ctx, tx, credentialHash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO credentials(
  credential_id, credential_hash,
  expires_at_ms, inactivity_limit_days,
  created_at_ms, created_by_uuid,
  lifecycle_state, state_changed_at_ms)
VALUES (?, ?, ?, ?, ?, ?, 'created', ?);
`, uuid, credentialHash, expiresAtMs, inactivityLimitDays, now, nullIfEmpty(createdByUUID), now); err != nil {
			return fmt.Errorf("CreateCredential: %w", err)
		}
		return nil
	})
}

// credentialFree returns ErrCredentialConflict when the hash already
// belongs to a credential, so a duplicate reads as a domain error rather than a
// UNIQUE constraint failure.
func credentialFree(ctx context.Context, tx *sql.Tx, credentialHash []byte) error {
	var existing string
	err := tx.QueryRowContext(ctx, `SELECT credential_id FROM credentials WHERE credential_hash = ?;`, credentialHash).Scan(&existing)
	switch {
	case err == nil:
		return store.ErrCredentialConflict
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		return fmt.Errorf("credential conflict check: %w", err)
	}
}

func (s *CredentialStore) CreateSponsoredCredential(ctx context.Context, uuid string, credentialHash []byte, sponsorUUID, moduleID string,
	pick *store.DoorPick,
) ([]string, error) {
	if len(credentialHash) != 32 {
		return nil, fmt.Errorf("credential_hash must be 32 bytes, got %d", len(credentialHash))
	}
	now := time.Now().UTC().UnixMilli()
	var doors []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		doors = nil
		if err := credentialFree(ctx, tx, credentialHash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO credentials(
  credential_id, credential_hash, created_at_ms,
  lifecycle_state, state_changed_at_ms, sponsored_by_credential_id, enrolled_at_module_id)
VALUES (?, ?, ?, 'created', ?, ?, ?);
`, uuid, credentialHash, now, now, nullIfEmpty(sponsorUUID), nullIfEmpty(moduleID)); err != nil {
			return fmt.Errorf("CreateSponsoredCredential: %w", err)
		}
		copySQL, args := copySponsorGrantsSQL, []any{uuid, now, sponsorUUID, sponsorUUID, now}
		if pick != nil {
			chosen, err := pickedDoors(ctx, tx, sponsorUUID, now, pick)
			if err != nil {
				return err
			}
			// Never fall back to copying every door: a filter that did not
			// apply is an error.
			const tail = "\nRETURNING door_id;"
			if !strings.HasSuffix(copySponsorGrantsSQL, tail) {
				return errors.New("CreateSponsoredCredential: cannot restrict the copy to the picked doors")
			}
			copySQL = strings.TrimSuffix(copySponsorGrantsSQL, tail) +
				" AND g.door_id IN (" + placeholders(len(chosen)) + ")" + tail
			for _, d := range chosen {
				args = append(args, d)
			}
		}
		rows, err := tx.QueryContext(ctx, copySQL, args...)
		if err != nil {
			return fmt.Errorf("CreateSponsoredCredential copy doors: %w", err)
		}
		for rows.Next() {
			var door string
			if err := rows.Scan(&door); err != nil {
				_ = rows.Close()
				return fmt.Errorf("CreateSponsoredCredential copy doors: %w", err)
			}
			doors = append(doors, door)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("CreateSponsoredCredential copy doors: %w", err)
		}
		if len(doors) > 0 {
			if _, err := promoteCreated(ctx, tx, uuid, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(doors)
	return doors, nil
}

// sponsorDoorsSQL lists the doors copySponsorGrantsSQL would copy, in the
// picker's order. Arguments: sponsor, now.
const sponsorDoorsSQL = `
SELECT d.door_id, d.name
  FROM door_grants g JOIN doors d ON d.door_id = g.door_id
 WHERE g.credential_id = ? AND g.revoked_at_ms IS NULL AND d.retired_at_ms IS NULL
   AND (g.expires_at_ms IS NULL OR g.expires_at_ms > ?)
 ORDER BY d.name, d.door_id;`

func (s *CredentialStore) SponsorDoors(ctx context.Context, sponsorUUID string, now time.Time) ([]store.SponsorDoor, bool, error) {
	return sponsorDoors(ctx, dbpkg.Reader(ctx, s.db), sponsorUUID, now.UTC().UnixMilli())
}

func sponsorDoors(ctx context.Context, q dbpkg.Querier, sponsorUUID string, nowMs int64) ([]store.SponsorDoor, bool, error) {
	rows, err := q.QueryContext(ctx, sponsorDoorsSQL, sponsorUUID, nowMs)
	if err != nil {
		return nil, false, fmt.Errorf("sponsor doors: %w", err)
	}
	defer rows.Close()
	var out []store.SponsorDoor
	truncated := false
	for rows.Next() {
		var d store.SponsorDoor
		if err := rows.Scan(&d.DoorID, &d.Name); err != nil {
			return nil, false, fmt.Errorf("sponsor doors: %w", err)
		}
		if len(out) == store.MaxSponsorDoors {
			truncated = true
			break
		}
		out = append(out, d)
	}
	return out, truncated, rows.Err()
}

// pickedDoors checks a door pick against the sponsor's current list, inside
// the enrollment write, and returns the chosen door IDs.
func pickedDoors(ctx context.Context, tx *sql.Tx, sponsorUUID string, nowMs int64, pick *store.DoorPick) ([]string, error) {
	list, _, err := sponsorDoors(ctx, tx, sponsorUUID, nowMs)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(store.SponsorDoorsDigest(list), pick.Digest) {
		return nil, store.ErrSponsorDoorsChanged
	}
	var chosen []string
	for i, d := range list {
		if pick.Mask&(1<<uint(i)) != 0 {
			chosen = append(chosen, d.DoorID)
		}
	}
	// No row chosen, or a bit past the list (a shift by 32 is 0 in Go).
	if len(chosen) == 0 || pick.Mask>>uint(len(list)) != 0 {
		return nil, store.ErrInvalidDoorPick
	}
	return chosen, nil
}

// copySponsorGrantsSQL copies a sponsor's active, unexpired grants on doors
// in service to a new credential, schedule included, and returns each copied
// door. A copy expires no later than the sponsor's grant or the sponsor's own
// credential, whichever ends first, so a sponsor never hands out access that
// outlives its own (audit Q12). Arguments: new credential, now, sponsor (as
// granter), sponsor (as holder), now.
//
//nolint:gosec // G202: scheduleColumns is fixed text; values are bound
var copySponsorGrantsSQL = `
INSERT INTO door_grants(credential_id, door_id, granted_at_ms, granted_by_credential_id, expires_at_ms, ` + scheduleColumns + `)
SELECT ?, g.door_id, ?, ?,
       CASE WHEN g.expires_at_ms IS NULL THEN c.expires_at_ms
            WHEN c.expires_at_ms IS NULL THEN g.expires_at_ms
            ELSE MIN(g.expires_at_ms, c.expires_at_ms) END,
       ` + scheduleColumnsOf("g") + `
  FROM door_grants g JOIN doors d ON d.door_id = g.door_id
  JOIN credentials c ON c.credential_id = g.credential_id
 WHERE g.credential_id = ? AND g.revoked_at_ms IS NULL AND d.retired_at_ms IS NULL
   AND (g.expires_at_ms IS NULL OR g.expires_at_ms > ?)
RETURNING door_id;`

func (s *CredentialStore) GetCredential(ctx context.Context, uuid string) (*store.CredentialRecord, error) {
	row := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, credentialSelectSQL+` WHERE credential_id = ?;`, uuid)
	rec, err := scanCredentialRow(row)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return rec, err
}

func (s *CredentialStore) GetCredentialByHash(ctx context.Context, credentialHash []byte) (*store.CredentialRecord, error) {
	row := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, credentialSelectSQL+` WHERE credential_hash = ?;`, credentialHash)
	rec, err := scanCredentialRow(row)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	return rec, err
}

func (s *CredentialStore) ListCredentials(ctx context.Context) ([]store.CredentialRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, credentialSelectSQL+` ORDER BY created_at_ms DESC;`)
	if err != nil {
		return nil, fmt.Errorf("ListCredentials: %w", err)
	}
	return scanCredentialRows(rows)
}

func (s *CredentialStore) ListCreated(ctx context.Context) ([]store.CredentialRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx,
		credentialSelectSQL+` WHERE lifecycle_state = 'created' ORDER BY created_at_ms ASC;`)
	if err != nil {
		return nil, fmt.Errorf("ListCreated: %w", err)
	}
	return scanCredentialRows(rows)
}

func (s *CredentialStore) RecordGrantedAccess(ctx context.Context, uuid string, t time.Time) (bool, error) {
	ms := t.UTC().UnixMilli()
	activated := false
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM credentials WHERE credential_id = ?;`, uuid).Scan(&state)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("RecordGrantedAccess: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET last_access_at_ms = ? WHERE credential_id = ?;`, ms, uuid); err != nil {
			return fmt.Errorf("RecordGrantedAccess: %w", err)
		}
		if state != string(store.CredentialStatePendingPermission) {
			return nil
		}
		// The first successful scan since the credential got its doors makes it
		// active; activated_at_ms keeps the very first one.
		if _, err := tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'active', state_changed_at_ms = ?,
       activated_at_ms = COALESCE(activated_at_ms, ?)
 WHERE credential_id = ? AND lifecycle_state = 'pending_permission_assignment';
`, ms, ms, uuid); err != nil {
			return fmt.Errorf("RecordGrantedAccess activate: %w", err)
		}
		activated = true
		return nil
	})
	return activated && err == nil, err
}

func (s *CredentialStore) ArchiveCredential(ctx context.Context, uuid, archivedByUUID string) ([]string, error) {
	now := time.Now().UTC().UnixMilli()
	var revoked []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		revoked = nil
		var state string
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM credentials WHERE credential_id = ?;`, uuid).Scan(&state)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("ArchiveCredential: %w", err)
		}
		if state == string(store.CredentialStateArchived) {
			return store.ErrCredentialAlreadyArchived
		}
		res, err := tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'archived', inactive_reason = NULL, state_changed_at_ms = ?,
       archived_at_ms = ?, archived_by_uuid = ?
 WHERE credential_id = ? AND lifecycle_state <> 'archived';
`, now, now, nullIfEmpty(archivedByUUID), uuid)
		if err != nil {
			return fmt.Errorf("ArchiveCredential: %w", err)
		}
		if err := requireOneRow(res, "ArchiveCredential"); err != nil {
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

// revokeArchivedGrants revokes a credential's active grants because it was
// archived, recording that reason so a restore can give exactly these doors
// back. It returns their door IDs, sorted.
func revokeArchivedGrants(ctx context.Context, tx *sql.Tx, uuid, actorUUID string, nowMs int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
UPDATE door_grants
   SET revoked_at_ms = ?, revoked_by_uuid = ?, revoked_reason = 'credential_archived'
 WHERE credential_id = ? AND revoked_at_ms IS NULL
RETURNING door_id;
`, nowMs, nullIfEmpty(actorUUID), uuid)
	if err != nil {
		return nil, fmt.Errorf("revoke archived credential's grants: %w", err)
	}
	defer rows.Close()
	var doors []string
	for rows.Next() {
		var door string
		if err := rows.Scan(&door); err != nil {
			return nil, fmt.Errorf("revoke archived credential's grants: %w", err)
		}
		doors = append(doors, door)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("revoke archived credential's grants: %w", err)
	}
	slices.Sort(doors)
	return doors, nil
}

// The sweep and the scan-time check (InactivateIfLapsed) share these
// statements, so they agree on when a credential lapses. Each is guarded by
// the state, so whichever runs first moves the credential and the other
// changes nothing. Parameters: the time, then the time again.
const (
	inactivateByHardDeadlineSQL = `
UPDATE credentials
   SET lifecycle_state = 'inactive', inactive_reason = 'hard_expiry', state_changed_at_ms = ?
 WHERE lifecycle_state IN ('active', 'pending_permission_assignment')
   AND expires_at_ms IS NOT NULL
   AND expires_at_ms <= ?`

	// The clock runs from the later of the last scan and entering the
	// current state, so a credential that just got doors, or was just
	// reactivated, gets the whole window.
	inactivateByInactivitySQL = `
UPDATE credentials
   SET lifecycle_state = 'inactive', inactive_reason = 'inactivity', state_changed_at_ms = ?
 WHERE lifecycle_state IN ('active', 'pending_permission_assignment')
   AND inactivity_limit_days IS NOT NULL
   AND MAX(COALESCE(last_access_at_ms, 0), state_changed_at_ms)
       + (inactivity_limit_days * 86400000) <= ?`
)

func (s *CredentialStore) InactivateByHardDeadline(ctx context.Context, cutoff time.Time) ([]string, error) {
	ms := cutoff.UTC().UnixMilli()
	return s.expire(ctx, "InactivateByHardDeadline", inactivateByHardDeadlineSQL+"\nRETURNING credential_id;", ms, ms)
}

func (s *CredentialStore) InactivateByInactivity(ctx context.Context, now time.Time) ([]string, error) {
	ms := now.UTC().UnixMilli()
	return s.expire(ctx, "InactivateByInactivity", inactivateByInactivitySQL+"\nRETURNING credential_id;", ms, ms)
}

func (s *CredentialStore) InactivateIfLapsed(ctx context.Context, uuid string, now time.Time) (store.InactiveReason, error) {
	ms := now.UTC().UnixMilli()
	reason := store.InactiveReasonNone
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		reason = store.InactiveReasonNone
		// Hard expiry first, as in the sweep: it is the reason an account
		// must act on.
		for _, step := range []struct {
			query  string
			reason store.InactiveReason
		}{
			{inactivateByHardDeadlineSQL, store.InactiveReasonHardExpiry},
			{inactivateByInactivitySQL, store.InactiveReasonInactivity},
		} {
			res, err := tx.ExecContext(ctx, step.query+"\n   AND credential_id = ?;", ms, ms, uuid)
			if err != nil {
				return fmt.Errorf("InactivateIfLapsed: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return fmt.Errorf("InactivateIfLapsed: %w", err)
			}
			if n > 0 {
				reason = step.reason
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return store.InactiveReasonNone, err
	}
	return reason, nil
}

func (s *CredentialStore) RepairArchiveMismatches(ctx context.Context, now time.Time) ([]store.ArchiveMismatch, error) {
	nowMs := now.UTC().UnixMilli()
	var found []store.ArchiveMismatch
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		found = nil
		// The previous state is read first: RETURNING sees the new row.
		rows, err := tx.QueryContext(ctx, `
SELECT credential_id, lifecycle_state FROM credentials
 WHERE lifecycle_state <> 'archived'
   AND archived_at_ms IS NOT NULL
   AND (restored_at_ms IS NULL OR restored_at_ms < archived_at_ms);`)
		if err != nil {
			return fmt.Errorf("RepairArchiveMismatches: %w", err)
		}
		for rows.Next() {
			var m store.ArchiveMismatch
			var state string
			if err := rows.Scan(&m.CredentialID, &state); err != nil {
				_ = rows.Close()
				return fmt.Errorf("RepairArchiveMismatches: %w", err)
			}
			m.WasState = store.CredentialState(state)
			found = append(found, m)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("RepairArchiveMismatches: %w", err)
		}
		for _, m := range found {
			if _, err := tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'archived', inactive_reason = NULL, state_changed_at_ms = ?
 WHERE credential_id = ? AND lifecycle_state <> 'archived';`, nowMs, m.CredentialID); err != nil {
				return fmt.Errorf("RepairArchiveMismatches: %w", err)
			}
		}

		grants, err := tx.QueryContext(ctx, `
UPDATE door_grants
   SET revoked_at_ms = COALESCE((SELECT archived_at_ms FROM credentials c WHERE c.credential_id = door_grants.credential_id), ?),
       revoked_by_uuid = NULL,
       revoked_reason = 'credential_archived'
 WHERE revoked_at_ms IS NULL
   AND credential_id IN (SELECT credential_id FROM credentials WHERE lifecycle_state = 'archived')
RETURNING credential_id, door_id;`, nowMs)
		if err != nil {
			return fmt.Errorf("RepairArchiveMismatches grants: %w", err)
		}
		defer grants.Close()
		for grants.Next() {
			var m store.ArchiveMismatch
			if err := grants.Scan(&m.CredentialID, &m.DoorID); err != nil {
				return fmt.Errorf("RepairArchiveMismatches grants: %w", err)
			}
			found = append(found, m)
		}
		return grants.Err()
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

func (s *CredentialStore) ArchiveInactive(ctx context.Context, now time.Time, afterDays int) ([]string, error) {
	nowMs := now.UTC().UnixMilli()
	var archived []string
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		archived = nil
		rows, err := tx.QueryContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'archived', inactive_reason = NULL, state_changed_at_ms = ?,
       archived_at_ms = ?, archived_by_uuid = NULL
 WHERE lifecycle_state = 'inactive'
   AND state_changed_at_ms + ? <= ?
RETURNING credential_id;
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

// expire runs one expiry UPDATE ... RETURNING uuid and returns the credentials
// it expired, sorted, so each can be audited.
func (s *CredentialStore) expire(ctx context.Context, op, query string, args ...any) ([]string, error) {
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

func (s *CredentialStore) ReactivateCredential(ctx context.Context, uuid string, expiresAt *time.Time, setExpiry bool) error {
	nowMs := time.Now().UTC().UnixMilli()
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state FROM credentials WHERE credential_id = ?;`, uuid).Scan(&state)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("ReactivateCredential: %w", err)
		}
		if state != string(store.CredentialStateInactive) {
			return store.ErrCredentialNotInactive
		}
		_, err = tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'pending_permission_assignment', inactive_reason = NULL,
       state_changed_at_ms = ?,
       expires_at_ms = CASE WHEN ? THEN ? ELSE expires_at_ms END
 WHERE credential_id = ?;
`, nowMs, setExpiry, expiresAtMs, uuid)
		if err != nil {
			return fmt.Errorf("ReactivateCredential: %w", err)
		}
		return nil
	})
}

func (s *CredentialStore) ActivateCredential(ctx context.Context, uuid string, now time.Time) error {
	nowMs := now.UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var state string
		var doors int
		err := tx.QueryRowContext(ctx, `
SELECT m.lifecycle_state,
       (SELECT COUNT(*) FROM door_grants a
         WHERE a.credential_id = m.credential_id AND a.revoked_at_ms IS NULL
           AND (a.expires_at_ms IS NULL OR a.expires_at_ms > ?))
  FROM credentials m WHERE m.credential_id = ?;`, nowMs, uuid).Scan(&state, &doors)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("ActivateCredential: %w", err)
		}
		if state != string(store.CredentialStatePendingPermission) {
			return store.ErrCredentialNotPending
		}
		if doors == 0 {
			return store.ErrCredentialNoActiveDoor
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'active', state_changed_at_ms = ?,
       activated_at_ms = COALESCE(activated_at_ms, ?)
 WHERE credential_id = ? AND lifecycle_state = 'pending_permission_assignment';
`, nowMs, nowMs, uuid); err != nil {
			return fmt.Errorf("ActivateCredential: %w", err)
		}
		return nil
	})
}

func (s *CredentialStore) RestoreCredential(ctx context.Context, uuid, restoredByUUID string) (store.RestoreResult, error) {
	nowMs := time.Now().UTC().UnixMilli()
	var res store.RestoreResult
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res = store.RestoreResult{}
		var state string
		var archivedMs sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT lifecycle_state, archived_at_ms FROM credentials WHERE credential_id = ?;`, uuid).
			Scan(&state, &archivedMs)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("RestoreCredential: %w", err)
		}
		if state != string(store.CredentialStateArchived) {
			return store.ErrCredentialNotArchived
		}

		// Only the doors the most recent archiving revoked: an earlier
		// archiving's doors were already given back, or chosen not to be.
		type revoked struct {
			grantID   int64
			door      string
			expiresMs sql.NullInt64
			retired   bool
		}
		var grants []revoked
		if archivedMs.Valid {
			rows, err := tx.QueryContext(ctx, `
SELECT a.grant_id, a.door_id, a.expires_at_ms, d.retired_at_ms IS NOT NULL
  FROM door_grants a JOIN doors d ON d.door_id = a.door_id
 WHERE a.credential_id = ? AND a.revoked_reason = 'credential_archived' AND a.revoked_at_ms = ?
 ORDER BY a.door_id;
`, uuid, archivedMs.Int64)
			if err != nil {
				return fmt.Errorf("RestoreCredential grants: %w", err)
			}
			for rows.Next() {
				var g revoked
				if err := rows.Scan(&g.grantID, &g.door, &g.expiresMs, &g.retired); err != nil {
					_ = rows.Close()
					return fmt.Errorf("RestoreCredential grants: %w", err)
				}
				grants = append(grants, g)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("RestoreCredential grants: %w", err)
			}
			if err := rows.Close(); err != nil {
				return fmt.Errorf("RestoreCredential grants: %w", err)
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
SELECT COUNT(*) FROM door_grants
 WHERE credential_id = ? AND door_id = ? AND revoked_at_ms IS NULL;`, uuid, g.door).Scan(&held)
			if err != nil {
				return fmt.Errorf("RestoreCredential: %w", err)
			}
			if held > 0 {
				res.Skipped = append(res.Skipped, store.SkippedGrant{DoorID: g.door, Why: "already_held"})
				continue
			}
			// The restored grant keeps the schedule archiving revoked with it:
			// restoring never widens access.
			if _, err := tx.ExecContext(ctx, `
INSERT INTO door_grants(credential_id, door_id, granted_at_ms, granted_by_uuid, expires_at_ms, `+scheduleColumns+`)
SELECT ?, ?, ?, ?, ?, `+scheduleColumns+` FROM door_grants WHERE grant_id = ?;`, //nolint:gosec // G202: scheduleColumns is fixed text
				uuid, g.door, nowMs, nullIfEmpty(restoredByUUID), g.expiresMs, g.grantID); err != nil {
				return fmt.Errorf("RestoreCredential grant %s: %w", g.door, err)
			}
			res.Restored = append(res.Restored, g.door)
		}

		res.State = store.CredentialStateCreated
		if len(res.Restored) > 0 {
			res.State = store.CredentialStatePendingPermission
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = ?, inactive_reason = NULL, state_changed_at_ms = ?,
       restored_at_ms = ?, restored_by_uuid = ?
 WHERE credential_id = ?;
`, string(res.State), nowMs, nowMs, nullIfEmpty(restoredByUUID), uuid); err != nil {
			return fmt.Errorf("RestoreCredential: %w", err)
		}
		return nil
	})
	if err != nil {
		return store.RestoreResult{}, err
	}
	return res, nil
}

func (s *CredentialStore) UpdateCredentialPolicy(ctx context.Context, uuid string, expiresAt *time.Time, inactivityLimitDays *int) error {
	var expiresAtMs *int64
	if expiresAt != nil {
		ms := expiresAt.UTC().UnixMilli()
		expiresAtMs = &ms
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE credentials SET expires_at_ms = ?, inactivity_limit_days = ? WHERE credential_id = ?;`,
			expiresAtMs, inactivityLimitDays, uuid)
		if err != nil {
			return fmt.Errorf("UpdateCredentialPolicy: %w", err)
		}
		return requireOneRow(res, "UpdateCredentialPolicy")
	})
}

func (s *CredentialStore) ArchiveStaleCreated(ctx context.Context, now time.Time, ttlDays int) (int64, error) {
	nowMs := now.UTC().UnixMilli()
	ttlMs := int64(ttlDays) * 86400000
	var count int64
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// A created credential holds no active grant, so there is nothing to
		// revoke.
		res, err := tx.ExecContext(ctx, `
UPDATE credentials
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

//nolint:gosec // G101: SQL text, not a secret
const credentialSelectSQL = `
SELECT credential_id, credential_hash, lifecycle_state, COALESCE(inactive_reason,''),
       state_changed_at_ms,
       expires_at_ms, inactivity_limit_days, activated_at_ms, last_access_at_ms,
       created_at_ms, COALESCE(created_by_uuid,''),
       archived_at_ms, COALESCE(archived_by_uuid,''),
       restored_at_ms, COALESCE(restored_by_uuid,''),
       COALESCE(sponsored_by_credential_id,''), COALESCE(enrolled_at_module_id,'')
FROM credentials`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCredentialRow(row rowScanner) (*store.CredentialRecord, error) {
	var (
		uuid, state, inactiveReason string
		stateChangedMs              int64
		credHash                    []byte
		expiresMs, activatedMs      sql.NullInt64
		lastAccessMs                sql.NullInt64
		inactivityDays              sql.NullInt64
		createdMs                   int64
		createdBy                   string
		archivedMs, restoredMs      sql.NullInt64
		archivedBy                  string
		restoredBy                  string
		sponsoredBy, enrolledAt     string
	)
	err := row.Scan(
		&uuid, &credHash, &state, &inactiveReason, &stateChangedMs,
		&expiresMs, &inactivityDays, &activatedMs, &lastAccessMs,
		&createdMs, &createdBy,
		&archivedMs, &archivedBy,
		&restoredMs, &restoredBy,
		&sponsoredBy, &enrolledAt,
	)
	if err != nil {
		return nil, err
	}

	rec := &store.CredentialRecord{
		CredentialID:            uuid,
		CredentialHash:          credHash,
		State:                   store.CredentialState(state),
		InactiveReason:          store.InactiveReason(inactiveReason),
		StateChangedAt:          time.UnixMilli(stateChangedMs).UTC(),
		CreatedAt:               time.UnixMilli(createdMs).UTC(),
		CreatedByUUID:           createdBy,
		ArchivedByUUID:          archivedBy,
		RestoredByUUID:          restoredBy,
		SponsoredByCredentialID: sponsoredBy,
		EnrolledAtModuleID:      enrolledAt,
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

func scanCredentialRows(rows *sql.Rows) ([]store.CredentialRecord, error) {
	defer rows.Close()
	var credentials []store.CredentialRecord
	for rows.Next() {
		rec, err := scanCredentialRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan credentials: %w", err)
		}
		credentials = append(credentials, *rec)
	}
	return credentials, rows.Err()
}

func requireOneRow(res sql.Result, op string) error {
	n, _ := res.RowsAffected()
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}
