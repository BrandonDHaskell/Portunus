package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
)

// Member state changes that ride along with a door grant or revoke. Each runs
// inside the caller's db.Worker transaction, so the grant and the state change
// commit together or not at all.

// promoteCreated moves a created member to pending_permission_assignment, as
// its first door grant does. It reports whether the member moved.
func promoteCreated(ctx context.Context, tx *sql.Tx, memberUUID string, nowMs int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'pending_permission_assignment', state_changed_at_ms = ?
 WHERE uuid = ? AND lifecycle_state = 'created';
`, nowMs, memberUUID)
	if err != nil {
		return false, fmt.Errorf("promote created member: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// demoteWithoutDoors moves each listed member that is
// pending_permission_assignment and holds no active grant back to created,
// as revoking its last door does. It returns the members it moved, sorted.
func demoteWithoutDoors(ctx context.Context, tx *sql.Tx, memberUUIDs []string, nowMs int64) ([]string, error) {
	if len(memberUUIDs) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(memberUUIDs)
	if err != nil {
		return nil, fmt.Errorf("demote members: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
UPDATE member_access
   SET lifecycle_state = 'created', state_changed_at_ms = ?
 WHERE lifecycle_state = 'pending_permission_assignment'
   AND uuid IN (SELECT value FROM json_each(?))
   AND NOT EXISTS (
     SELECT 1 FROM door_authorizations a
      WHERE a.member_uuid = member_access.uuid
        AND a.revoked_at_ms IS NULL
        AND (a.expires_at_ms IS NULL OR a.expires_at_ms > ?))
RETURNING uuid;
`, nowMs, string(list), nowMs)
	if err != nil {
		return nil, fmt.Errorf("demote members: %w", err)
	}
	defer rows.Close()
	var demoted []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("demote members: %w", err)
		}
		demoted = append(demoted, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("demote members: %w", err)
	}
	slices.Sort(demoted)
	return demoted, nil
}
