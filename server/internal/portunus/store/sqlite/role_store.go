package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type RoleStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewRoleStore(db *sql.DB, writer *dbpkg.Worker) *RoleStore {
	return &RoleStore{db: db, writer: writer}
}

func (s *RoleStore) CreateRole(ctx context.Context, roleID, name, description string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE role_id = ? OR name = ? COLLATE NOCASE;`, roleID, name).Scan(&n); err != nil {
			return fmt.Errorf("CreateRole check: %w", err)
		}
		if n > 0 {
			return store.ErrRoleExists
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO roles(role_id, name, description, is_system, created_at_ms, updated_at_ms)
VALUES (?, ?, ?, 0, ?, ?);
`, roleID, name, description, now, now)
		if err != nil {
			if isUniqueViolation(err) {
				return store.ErrRoleExists
			}
			return fmt.Errorf("CreateRole: %w", err)
		}
		return nil
	})
}

// roleSelectSQL selects the columns scanRole reads.
const roleSelectSQL = `
SELECT role_id, name, COALESCE(description,''), is_system, created_at_ms,
       archived_at_ms, COALESCE(archived_by_uuid,''), restored_at_ms, COALESCE(restored_by_uuid,'')
FROM roles`

func (s *RoleStore) GetRole(ctx context.Context, roleID string) (*store.RoleRecord, error) {
	rec, err := scanRole(dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, roleSelectSQL+` WHERE role_id = ?;`, roleID))
	if err == sql.ErrNoRows {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("GetRole: %w", err)
	}
	return rec, nil
}

func (s *RoleStore) ListRoles(ctx context.Context) ([]store.RoleRecord, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, roleSelectSQL+` ORDER BY name;`)
	if err != nil {
		return nil, fmt.Errorf("ListRoles: %w", err)
	}
	defer rows.Close()

	var roles []store.RoleRecord
	for rows.Next() {
		rec, err := scanRole(rows)
		if err != nil {
			return nil, fmt.Errorf("ListRoles scan: %w", err)
		}
		roles = append(roles, *rec)
	}
	return roles, rows.Err()
}

// roleState reads a role's system and archived flags inside a write.
func roleState(ctx context.Context, tx *sql.Tx, roleID string) (isSystem, archived bool, err error) {
	var sys int
	var archivedAt sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT is_system, archived_at_ms FROM roles WHERE role_id = ?;`, roleID).Scan(&sys, &archivedAt)
	if err == sql.ErrNoRows {
		return false, false, store.ErrNotFound
	}
	if err != nil {
		return false, false, fmt.Errorf("role state: %w", err)
	}
	return sys == 1, archivedAt.Valid, nil
}

func (s *RoleStore) UpdateRole(ctx context.Context, roleID, name, description string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		isSystem, archived, err := roleState(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if isSystem {
			return store.ErrRoleIsSystem
		}
		if archived {
			return store.ErrRoleArchived
		}
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE name = ? COLLATE NOCASE AND role_id <> ?;`, name, roleID).Scan(&taken); err != nil {
			return fmt.Errorf("UpdateRole name check: %w", err)
		}
		if taken > 0 {
			return store.ErrRoleExists
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE roles SET name = ?, description = ?, updated_at_ms = ?
WHERE role_id = ?;
`, name, description, now, roleID); err != nil {
			if isUniqueViolation(err) {
				return store.ErrRoleExists
			}
			return fmt.Errorf("UpdateRole: %w", err)
		}
		return nil
	})
}

func (s *RoleStore) ArchiveRole(ctx context.Context, roleID, byUUID string) (int, error) {
	now := time.Now().UTC().UnixMilli()
	var holders int
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		isSystem, archived, err := roleState(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if isSystem {
			return store.ErrRoleIsSystem
		}
		if archived {
			return store.ErrRoleArchived
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_users WHERE role_id = ?;`, roleID).Scan(&holders); err != nil {
			return fmt.Errorf("ArchiveRole holders: %w", err)
		}
		if holders > 0 {
			return store.ErrRoleInUse
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE roles SET archived_at_ms = ?, archived_by_uuid = NULLIF(?, ''), updated_at_ms = ?
WHERE role_id = ?;
`, now, byUUID, now, roleID); err != nil {
			return fmt.Errorf("ArchiveRole: %w", err)
		}
		return nil
	})
	return holders, err
}

func (s *RoleStore) RestoreRole(ctx context.Context, roleID, byUUID string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, archived, err := roleState(ctx, tx, roleID)
		if err != nil {
			return err
		}
		if !archived {
			return store.ErrRoleNotArchived
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE roles SET archived_at_ms = NULL, restored_at_ms = ?, restored_by_uuid = NULLIF(?, ''), updated_at_ms = ?
WHERE role_id = ?;
`, now, byUUID, now, roleID); err != nil {
			return fmt.Errorf("RestoreRole: %w", err)
		}
		return nil
	})
}

func (s *RoleStore) SetRolePermissions(ctx context.Context, roleID string, permissions []string) error {
	now := time.Now().UTC().UnixMilli()
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, archived, err := roleState(ctx, tx, roleID); err == nil && archived {
			return store.ErrRoleArchived
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM role_permissions WHERE role_id = ?;`, roleID); err != nil {
			return fmt.Errorf("SetRolePermissions delete: %w", err)
		}
		for _, p := range permissions {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO role_permissions(role_id, permission, granted_at_ms) VALUES (?, ?, ?);
`, roleID, p, now); err != nil {
				return fmt.Errorf("SetRolePermissions insert %q: %w", p, err)
			}
		}
		return nil
	})
}

func (s *RoleStore) GetRolePermissions(ctx context.Context, roleID string) ([]string, error) {
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, `
SELECT permission FROM role_permissions WHERE role_id = ? ORDER BY permission;
`, roleID)
	if err != nil {
		return nil, fmt.Errorf("GetRolePermissions: %w", err)
	}
	defer rows.Close()

	var perms []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("GetRolePermissions scan: %w", err)
		}
		// A retired permission's rows are kept as records but grant nothing.
		if !permissions.Known(p) {
			continue
		}
		perms = append(perms, p)
	}
	return perms, rows.Err()
}

// scanRole reads one row selected by roleSelectSQL.
func scanRole(row interface{ Scan(...any) error }) (*store.RoleRecord, error) {
	var (
		rec                    store.RoleRecord
		isSystem               int
		createdMs              int64
		archivedMs, restoredMs sql.NullInt64
	)
	if err := row.Scan(&rec.RoleID, &rec.Name, &rec.Description, &isSystem, &createdMs,
		&archivedMs, &rec.ArchivedByUUID, &restoredMs, &rec.RestoredByUUID); err != nil {
		return nil, err
	}
	rec.IsSystem = isSystem == 1
	rec.CreatedAt = time.UnixMilli(createdMs).UTC()
	rec.ArchivedAt = msPtr(archivedMs)
	rec.RestoredAt = msPtr(restoredMs)
	return &rec, nil
}

func msPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64).UTC()
	return &t
}

// isUniqueViolation reports whether err is a SQLite UNIQUE constraint failure.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
