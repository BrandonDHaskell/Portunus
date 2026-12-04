package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
)

// Credential state changes that ride along with a door grant or revoke. Each runs
// inside the caller's db.Worker transaction, so the grant and the state change
// commit together or not at all.

// promoteCreated moves a created credential to pending_permission_assignment, as
// its first door grant does. It reports whether the credential moved.
func promoteCreated(ctx context.Context, tx *sql.Tx, credentialID string, nowMs int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'pending_permission_assignment', state_changed_at_ms = ?
 WHERE credential_id = ? AND lifecycle_state = 'created';
`, nowMs, credentialID)
	if err != nil {
		return false, fmt.Errorf("promote created credential: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// demoteWithoutDoors moves each listed credential that is
// pending_permission_assignment and holds no active grant back to created,
// as revoking its last door does. It returns the credentials it moved, sorted.
func demoteWithoutDoors(ctx context.Context, tx *sql.Tx, credentialUUIDs []string, nowMs int64) ([]string, error) {
	if len(credentialUUIDs) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(credentialUUIDs)
	if err != nil {
		return nil, fmt.Errorf("demote credentials: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
UPDATE credentials
   SET lifecycle_state = 'created', state_changed_at_ms = ?
 WHERE lifecycle_state = 'pending_permission_assignment'
   AND credential_id IN (SELECT value FROM json_each(?))
   AND NOT EXISTS (
     SELECT 1 FROM door_grants a
      WHERE a.credential_id = credentials.credential_id
        AND a.revoked_at_ms IS NULL
        AND (a.expires_at_ms IS NULL OR a.expires_at_ms > ?))
RETURNING credential_id;
`, nowMs, string(list), nowMs)
	if err != nil {
		return nil, fmt.Errorf("demote credentials: %w", err)
	}
	defer rows.Close()
	var demoted []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("demote credentials: %w", err)
		}
		demoted = append(demoted, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("demote credentials: %w", err)
	}
	slices.Sort(demoted)
	return demoted, nil
}
