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

type AdminUserStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewAdminUserStore(db *sql.DB, writer *dbpkg.Worker) *AdminUserStore {
	return &AdminUserStore{db: db, writer: writer}
}

func (s *AdminUserStore) CreateAdminUser(ctx context.Context, uuid, username, passwordHash, roleID string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO admin_users(uuid, username, password_hash, role_id, must_change_pw, created_at_ms, updated_at_ms)
VALUES (?, ?, ?, ?, 1, ?, ?);
`, uuid, username, passwordHash, roleID, now, now)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE constraint failed") {
				return store.ErrUsernameAlreadyExists
			}
			return fmt.Errorf("CreateAdminUser: %w", err)
		}
		return nil
	})
}

func (s *AdminUserStore) GetAdminUserByUsername(ctx context.Context, username string) (*store.AdminUserRecord, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT uuid, username, password_hash, COALESCE(role_id,''), archived_at_ms, COALESCE(archived_by_uuid,''),
       must_change_pw, expires_at_ms, created_at_ms, updated_at_ms, last_login_at_ms
FROM admin_users WHERE username = ?;
`, username)
	return scanAdminUser(row)
}

func (s *AdminUserStore) GetAdminUserByUUID(ctx context.Context, uuid string) (*store.AdminUserRecord, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT uuid, username, password_hash, COALESCE(role_id,''), archived_at_ms, COALESCE(archived_by_uuid,''),
       must_change_pw, expires_at_ms, created_at_ms, updated_at_ms, last_login_at_ms
FROM admin_users WHERE uuid = ?;
`, uuid)
	return scanAdminUser(row)
}

func (s *AdminUserStore) ListAdminUsers(ctx context.Context) ([]store.AdminUserRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT uuid, username, password_hash, COALESCE(role_id,''), archived_at_ms, COALESCE(archived_by_uuid,''),
       must_change_pw, expires_at_ms, created_at_ms, updated_at_ms, last_login_at_ms
FROM admin_users ORDER BY username;
`)
	if err != nil {
		return nil, fmt.Errorf("ListAdminUsers: %w", err)
	}
	defer rows.Close()

	var users []store.AdminUserRecord
	for rows.Next() {
		rec, err := scanAdminUserRow(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *rec)
	}
	return users, rows.Err()
}

func (s *AdminUserStore) SetMustChangePW(ctx context.Context, uuid string, mustChange bool) error {
	flag := 0
	if mustChange {
		flag = 1
	}
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE admin_users SET must_change_pw = ?, updated_at_ms = ? WHERE uuid = ?;`,
			flag, now, uuid)
		if err != nil {
			return fmt.Errorf("SetMustChangePW: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (s *AdminUserStore) UpdatePasswordHash(ctx context.Context, uuid, passwordHash string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE admin_users SET password_hash = ?, must_change_pw = 0, updated_at_ms = ? WHERE uuid = ?;`,
			passwordHash, now, uuid)
		if err != nil {
			return fmt.Errorf("UpdatePasswordHash: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (s *AdminUserStore) ResetPassword(ctx context.Context, uuid, passwordHash string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE admin_users SET password_hash = ?, must_change_pw = 1, updated_at_ms = ? WHERE uuid = ?;`,
			passwordHash, now, uuid)
		if err != nil {
			return fmt.Errorf("ResetPassword: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (s *AdminUserStore) UpdateLastLogin(ctx context.Context, uuid string, t time.Time) error {
	ms := t.UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE admin_users SET last_login_at_ms = ? WHERE uuid = ?;`, ms, uuid)
		if err != nil {
			return fmt.Errorf("UpdateLastLogin: %w", err)
		}
		return nil
	})
}

func (s *AdminUserStore) ArchiveAdminUser(ctx context.Context, uuid, archivedByUUID, protectRole string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var roleID string
		var archivedMs sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(role_id,''), archived_at_ms FROM admin_users WHERE uuid = ?;`, uuid).
			Scan(&roleID, &archivedMs)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("ArchiveAdminUser: %w", err)
		}
		if archivedMs.Valid {
			return store.ErrAdminUserAlreadyArchived
		}
		// The last-admin rule is checked inside this write, so two archives
		// at once cannot both pass it (DB-BL-03).
		if protectRole != "" && roleID == protectRole {
			var others int
			if err := tx.QueryRowContext(ctx, `
SELECT COUNT(*) FROM admin_users
 WHERE uuid <> ? AND role_id = ? AND archived_at_ms IS NULL
   AND (expires_at_ms IS NULL OR expires_at_ms > ?);`, uuid, protectRole, now).Scan(&others); err != nil {
				return fmt.Errorf("ArchiveAdminUser count: %w", err)
			}
			if others == 0 {
				return store.ErrLastActiveAdmin
			}
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE admin_users SET archived_at_ms = ?, archived_by_uuid = ?, updated_at_ms = ?
 WHERE uuid = ? AND archived_at_ms IS NULL;`, now, nullIfEmpty(archivedByUUID), now, uuid); err != nil {
			return fmt.Errorf("ArchiveAdminUser: %w", err)
		}
		return nil
	})
}

func (s *AdminUserStore) RestoreAdminUser(ctx context.Context, uuid, restoredByUUID string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var archivedMs sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT archived_at_ms FROM admin_users WHERE uuid = ?;`, uuid).Scan(&archivedMs)
		if err == sql.ErrNoRows {
			return store.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("RestoreAdminUser: %w", err)
		}
		if !archivedMs.Valid {
			return store.ErrAdminUserNotArchived
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE admin_users
   SET archived_at_ms = NULL, archived_by_uuid = NULL,
       restored_at_ms = ?, restored_by_uuid = ?, updated_at_ms = ?
 WHERE uuid = ?;`, now, nullIfEmpty(restoredByUUID), now, uuid); err != nil {
			return fmt.Errorf("RestoreAdminUser: %w", err)
		}
		return nil
	})
}

func (s *AdminUserStore) SetAdminUserRole(ctx context.Context, uuid, roleID string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE admin_users SET role_id = ?, updated_at_ms = ? WHERE uuid = ?;`,
			roleID, now, uuid)
		if err != nil {
			return fmt.Errorf("SetAdminUserRole: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

func (s *AdminUserStore) AnyAdminExists(ctx context.Context) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_users LIMIT 1;`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("AnyAdminExists: %w", err)
	}
	return n > 0, nil
}

func (s *AdminUserStore) CountEnabledAdminsWithRole(ctx context.Context, roleID string) (int, error) {
	nowMs := time.Now().UTC().UnixMilli()
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM admin_users
WHERE archived_at_ms IS NULL AND role_id = ?
  AND (expires_at_ms IS NULL OR expires_at_ms > ?);`,
		roleID, nowMs).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("CountEnabledAdminsWithRole: %w", err)
	}
	return n, nil
}

func (s *AdminUserStore) SetAdminUserExpiry(ctx context.Context, uuid string, expiresAt *time.Time) error {
	now := time.Now().UTC().UnixMilli()
	var expiresMs interface{}
	if expiresAt != nil {
		expiresMs = expiresAt.UTC().UnixMilli()
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE admin_users SET expires_at_ms = ?, updated_at_ms = ? WHERE uuid = ?;`,
			expiresMs, now, uuid)
		if err != nil {
			return fmt.Errorf("SetAdminUserExpiry: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return store.ErrNotFound
		}
		return nil
	})
}

// scanAdminUser scans a single *sql.Row.
func scanAdminUser(row *sql.Row) (*store.AdminUserRecord, error) {
	var (
		uuid, username, hash, roleID string
		archivedMs                   sql.NullInt64
		archivedBy                   string
		mustChange                   int
		expiresMs                    sql.NullInt64
		createdMs, updatedMs         int64
		lastLoginMs                  sql.NullInt64
	)
	err := row.Scan(&uuid, &username, &hash, &roleID, &archivedMs, &archivedBy, &mustChange,
		&expiresMs, &createdMs, &updatedMs, &lastLoginMs)
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scanAdminUser: %w", err)
	}
	return buildAdminUserRecord(uuid, username, hash, roleID, archivedMs, archivedBy, mustChange,
		expiresMs, createdMs, updatedMs, lastLoginMs), nil
}

// scanAdminUserRow scans a row from *sql.Rows.
func scanAdminUserRow(rows *sql.Rows) (*store.AdminUserRecord, error) {
	var (
		uuid, username, hash, roleID string
		archivedMs                   sql.NullInt64
		archivedBy                   string
		mustChange                   int
		expiresMs                    sql.NullInt64
		createdMs, updatedMs         int64
		lastLoginMs                  sql.NullInt64
	)
	if err := rows.Scan(&uuid, &username, &hash, &roleID, &archivedMs, &archivedBy, &mustChange,
		&expiresMs, &createdMs, &updatedMs, &lastLoginMs); err != nil {
		return nil, fmt.Errorf("scanAdminUserRow: %w", err)
	}
	return buildAdminUserRecord(uuid, username, hash, roleID, archivedMs, archivedBy, mustChange,
		expiresMs, createdMs, updatedMs, lastLoginMs), nil
}

func buildAdminUserRecord(
	uuid, username, hash, roleID string,
	archivedMs sql.NullInt64, archivedBy string,
	mustChange int,
	expiresMs sql.NullInt64,
	createdMs, updatedMs int64,
	lastLoginMs sql.NullInt64,
) *store.AdminUserRecord {
	rec := &store.AdminUserRecord{
		UUID:           uuid,
		Username:       username,
		PasswordHash:   hash,
		RoleID:         roleID,
		Archived:       archivedMs.Valid,
		ArchivedByUUID: archivedBy,
		MustChangePW:   mustChange == 1,
		CreatedAt:      time.UnixMilli(createdMs).UTC(),
		UpdatedAt:      time.UnixMilli(updatedMs).UTC(),
	}
	if expiresMs.Valid {
		t := time.UnixMilli(expiresMs.Int64).UTC()
		rec.ExpiresAt = &t
	}
	if archivedMs.Valid {
		t := time.UnixMilli(archivedMs.Int64).UTC()
		rec.ArchivedAt = &t
	}
	if lastLoginMs.Valid {
		t := time.UnixMilli(lastLoginMs.Int64).UTC()
		rec.LastLoginAt = &t
	}
	return rec
}
