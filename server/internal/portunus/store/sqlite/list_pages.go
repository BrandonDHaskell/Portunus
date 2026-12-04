package sqlite

import (
	"context"
	"fmt"
	"strings"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

const defaultListLimit = 50

// conds collects fixed SQL condition text and its bound arguments. Values
// never reach the text: every one is a ? argument.
type conds struct {
	text []string
	args []any
}

func (c *conds) add(text string, args ...any) {
	c.text = append(c.text, text)
	c.args = append(c.args, args...)
}

func (c *conds) where() string {
	if len(c.text) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(c.text, " AND ")
}

// cursor adds the keyset condition for a newest-first list ordered by
// (created_at_ms, idCol).
func (c *conds) cursor(idCol string, cur *store.ListCursor) {
	if cur != nil {
		c.add("(created_at_ms, "+idCol+") < (?, ?)", cur.CreatedAtMS, cur.ID)
	}
}

// likeContains is a LIKE pattern matching s anywhere, with s's own %, _ and
// \ taken literally (the query says ESCAPE '\').
func likeContains(s string) string { return "%" + likeEscape(s) + "%" }

// likePrefix is a LIKE pattern matching values that start with s.
func likePrefix(s string) string { return likeEscape(s) + "%" }

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func listLimit(n int) int {
	if n <= 0 {
		return defaultListLimit
	}
	return n
}

// ListCredentialsPage returns credentials matching f, newest first.
func (s *CredentialStore) ListCredentialsPage(ctx context.Context, f store.CredentialListFilter) ([]store.CredentialRecord, error) {
	var c conds
	if f.Search != "" {
		c.add(`credential_id LIKE ? ESCAPE '\'`, likePrefix(strings.ToLower(f.Search)))
	}
	if f.State != "" {
		c.add("lifecycle_state = ?", string(f.State))
	}
	c.cursor("credential_id", f.Before)
	query := credentialSelectSQL + c.where() + ` ORDER BY created_at_ms DESC, credential_id DESC LIMIT ?` //nolint:gosec // G202: conditions are fixed text; values are bound
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, query, append(c.args, listLimit(f.Limit))...)
	if err != nil {
		return nil, fmt.Errorf("ListCredentialsPage: %w", err)
	}
	return scanCredentialRows(rows)
}

// ListModulesPage returns modules matching f, newest first.
func (s *ModuleAdminStore) ListModulesPage(ctx context.Context, f store.ModuleListFilter) ([]store.ModuleRecord, error) {
	var c conds
	if f.Search != "" {
		p := likeContains(f.Search)
		c.add(`(module_id LIKE ? ESCAPE '\' OR display_name LIKE ? ESCAPE '\' OR location LIKE ? ESCAPE '\')`, p, p, p)
	}
	if f.Type != "" {
		c.add("module_type = ?", string(f.Type))
	}
	const inService = "commissioned_at_ms IS NOT NULL AND revoked_at_ms IS NULL"
	switch f.State {
	case store.ModuleStateDefault:
		c.add("revoked_at_ms IS NULL")
	case store.ModuleStateAll:
	case store.ModuleStateDiscovered:
		c.add("commissioned_at_ms IS NULL AND revoked_at_ms IS NULL")
	case store.ModuleStateCommissioned:
		c.add(inService)
	case store.ModuleStateStale:
		c.add(inService+" AND last_seen_at_ms < ?", f.StaleBefore.UTC().UnixMilli())
	case store.ModuleStateNeverSeen:
		c.add(inService + " AND last_seen_at_ms IS NULL")
	case store.ModuleStateRevoked:
		c.add("revoked_at_ms IS NOT NULL")
	default:
		return nil, fmt.Errorf("ListModulesPage: unknown state %q", f.State)
	}
	c.cursor("module_id", f.Before)
	query := moduleSelectSQL + c.where() + ` ORDER BY created_at_ms DESC, module_id DESC LIMIT ?` //nolint:gosec // G202: conditions are fixed text; values are bound
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, query, append(c.args, listLimit(f.Limit))...)
	if err != nil {
		return nil, fmt.Errorf("ListModulesPage: %w", err)
	}
	defer rows.Close()
	var out []store.ModuleRecord
	for rows.Next() {
		rec, err := scanModule(rows)
		if err != nil {
			return nil, fmt.Errorf("ListModulesPage scan: %w", err)
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// ListDoorsPage returns doors matching f, newest first.
func (s *ModuleAdminStore) ListDoorsPage(ctx context.Context, f store.DoorListFilter) ([]store.DoorRecord, error) {
	var c conds
	if f.Search != "" {
		p := likeContains(f.Search)
		c.add(`(door_id LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\' OR location LIKE ? ESCAPE '\')`, p, p, p)
	}
	switch f.State {
	case store.DoorStateDefault:
		c.add("retired_at_ms IS NULL")
	case store.DoorStateAll:
	case store.DoorStateRetired:
		c.add("retired_at_ms IS NOT NULL")
	default:
		return nil, fmt.Errorf("ListDoorsPage: unknown state %q", f.State)
	}
	c.cursor("door_id", f.Before)
	query := doorSelectSQL + c.where() + ` ORDER BY created_at_ms DESC, door_id DESC LIMIT ?` //nolint:gosec // G202: conditions are fixed text; values are bound
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, query, append(c.args, listLimit(f.Limit))...)
	if err != nil {
		return nil, fmt.Errorf("ListDoorsPage: %w", err)
	}
	defer rows.Close()
	var out []store.DoorRecord
	for rows.Next() {
		rec, err := scanDoor(rows)
		if err != nil {
			return nil, fmt.Errorf("ListDoorsPage scan: %w", err)
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// ListAdminUsersPage returns console accounts matching f, newest first.
func (s *AdminUserStore) ListAdminUsersPage(ctx context.Context, f store.AdminUserListFilter) ([]store.AdminUserRecord, error) {
	var c conds
	if f.Search != "" {
		c.add(`username LIKE ? ESCAPE '\'`, likeContains(f.Search))
	}
	if f.RoleID != "" {
		c.add("role_id = ?", f.RoleID)
	}
	if f.Archived != nil {
		if *f.Archived {
			c.add("archived_at_ms IS NOT NULL")
		} else {
			c.add("archived_at_ms IS NULL")
		}
	}
	c.cursor("uuid", f.Before)
	query := adminUserSelectSQL + c.where() + ` ORDER BY created_at_ms DESC, uuid DESC LIMIT ?` //nolint:gosec // G202: conditions are fixed text; values are bound
	rows, err := dbpkg.Reader(ctx, s.db).QueryContext(ctx, query, append(c.args, listLimit(f.Limit))...)
	if err != nil {
		return nil, fmt.Errorf("ListAdminUsersPage: %w", err)
	}
	defer rows.Close()
	var out []store.AdminUserRecord
	for rows.Next() {
		rec, err := scanAdminUserRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// adminUserSelectSQL selects the columns scanAdminUserRow reads.
const adminUserSelectSQL = `
SELECT uuid, username, password_hash, COALESCE(role_id,''), archived_at_ms, COALESCE(archived_by_uuid,''),
       must_change_pw, expires_at_ms, created_at_ms, updated_at_ms, last_login_at_ms
FROM admin_users`
