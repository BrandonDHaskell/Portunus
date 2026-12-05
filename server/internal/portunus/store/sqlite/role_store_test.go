package sqlite_test

import (
	"context"
	"errors"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// ── Migration: default roles seeded ──────────────────────────────────────────

func TestMigration_DefaultRolesExist(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	for _, id := range []string{"admin", "operator", "viewer"} {
		var count int
		err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE role_id = ?`, id).Scan(&count)
		if err != nil {
			t.Fatalf("query role %q: %v", id, err)
		}
		if count != 1 {
			t.Errorf("expected role %q to exist after migration, count=%d", id, count)
		}
	}

	for _, id := range []string{"credential", "guest"} {
		var count int
		err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE role_id = ?`, id).Scan(&count)
		if err != nil {
			t.Fatalf("query role %q: %v", id, err)
		}
		if count != 0 {
			t.Errorf("expected role %q to be absent after migration 0024, count=%d", id, count)
		}
	}
}

func TestMigration_SystemRolesFlagged(t *testing.T) {
	conn := openTestDB(t)
	ctx := context.Background()

	systemRoles := []string{"admin", "operator", "viewer"}
	for _, id := range systemRoles {
		var isSystem int
		err := conn.QueryRowContext(ctx, `SELECT is_system FROM roles WHERE role_id = ?`, id).Scan(&isSystem)
		if err != nil {
			t.Fatalf("query is_system for %q: %v", id, err)
		}
		if isSystem != 1 {
			t.Errorf("expected role %q to have is_system=1, got %d", id, isSystem)
		}
	}
}

// ── CreateRole ────────────────────────────────────────────────────────────────

func TestRoleStore_CreateRole_InsertsRow(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	ctx := context.Background()

	if err := rs.CreateRole(ctx, "custom", "Custom Role", "A test role"); err != nil {
		t.Fatalf("CreateRole: %v", err)
	}

	var count int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE role_id = 'custom'`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Errorf("expected 1 row, got %d", count)
	}
}

func TestRoleStore_CreateRole_SetsIsSystemFalse(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	ctx := context.Background()

	_ = rs.CreateRole(ctx, "custom2", "Another Role", "")

	var isSystem int
	if err := conn.QueryRowContext(ctx, `SELECT is_system FROM roles WHERE role_id = 'custom2'`).Scan(&isSystem); err != nil {
		t.Fatalf("read is_system: %v", err)
	}
	if isSystem != 0 {
		t.Errorf("expected is_system=0 for user-created role, got %d", isSystem)
	}
}

// ── GetRole ───────────────────────────────────────────────────────────────────

func TestRoleStore_GetRole_NotFound(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)

	_, err := rs.GetRole(context.Background(), "nonexistent")
	if err != store.ErrNotFound {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

func TestRoleStore_GetRole_SystemRole(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)

	rec, err := rs.GetRole(context.Background(), "admin")
	if err != nil {
		t.Fatalf("GetRole(admin): %v", err)
	}
	if !rec.IsSystem {
		t.Error("expected admin role to be marked is_system")
	}
}

// ── ListRoles ─────────────────────────────────────────────────────────────────

func TestRoleStore_ListRoles_IncludesSeeded(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)

	roles, err := rs.ListRoles(context.Background())
	if err != nil {
		t.Fatalf("ListRoles: %v", err)
	}
	if len(roles) < 3 {
		t.Errorf("expected at least 3 roles (admin/operator/viewer), got %d", len(roles))
	}
}

// ── ArchiveRole / RestoreRole ─────────────────────────────────────────────────

func TestRoleStore_ArchiveRestore(t *testing.T) {
	conn := openTestDB(t)
	rs := sqlitestore.NewRoleStore(conn, newTestWriter(t, conn))
	ctx := context.Background()

	if _, err := rs.ArchiveRole(ctx, "admin", "u1"); !errors.Is(err, store.ErrRoleIsSystem) {
		t.Errorf("archive system role: %v", err)
	}
	if _, err := rs.ArchiveRole(ctx, "ghost", "u1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("archive missing role: %v", err)
	}
	if err := rs.RestoreRole(ctx, "ghost", "u1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("restore missing role: %v", err)
	}

	_ = rs.CreateRole(ctx, "temp_role", "Temp", "")
	_ = rs.SetRolePermissions(ctx, "temp_role", []string{"credential.list"})
	if err := rs.RestoreRole(ctx, "temp_role", "u1"); !errors.Is(err, store.ErrRoleNotArchived) {
		t.Errorf("restore an active role: %v", err)
	}
	if _, err := rs.ArchiveRole(ctx, "temp_role", "u1"); err != nil {
		t.Fatalf("ArchiveRole: %v", err)
	}
	rec, err := rs.GetRole(ctx, "temp_role")
	if err != nil {
		t.Fatalf("archived role is gone: %v", err)
	}
	if !rec.Archived() || rec.ArchivedByUUID != "u1" || rec.RestoredAt != nil {
		t.Errorf("after archive: %+v", rec)
	}
	if perms, _ := rs.GetRolePermissions(ctx, "temp_role"); len(perms) != 1 {
		t.Errorf("archiving lost the permissions: %v", perms)
	}

	// Archived: read-only, and its name stays reserved.
	if _, err := rs.ArchiveRole(ctx, "temp_role", "u1"); !errors.Is(err, store.ErrRoleArchived) {
		t.Errorf("archive twice: %v", err)
	}
	if err := rs.UpdateRole(ctx, "temp_role", "Temp 2", ""); !errors.Is(err, store.ErrRoleArchived) {
		t.Errorf("update archived: %v", err)
	}
	if err := rs.SetRolePermissions(ctx, "temp_role", nil); !errors.Is(err, store.ErrRoleArchived) {
		t.Errorf("set permissions on archived: %v", err)
	}
	if err := rs.CreateRole(ctx, "other", "Temp", ""); !errors.Is(err, store.ErrRoleExists) {
		t.Errorf("reuse an archived role's name: %v", err)
	}

	if err := rs.RestoreRole(ctx, "temp_role", "u2"); err != nil {
		t.Fatalf("RestoreRole: %v", err)
	}
	rec, _ = rs.GetRole(ctx, "temp_role")
	if rec.Archived() || rec.RestoredAt == nil || rec.RestoredByUUID != "u2" || rec.ArchivedByUUID != "u1" || rec.ArchivedAt != nil {
		t.Errorf("after restore: %+v", rec)
	}
	if err := rs.UpdateRole(ctx, "temp_role", "Temp 2", ""); err != nil {
		t.Errorf("update after restore: %v", err)
	}
}

func TestRoleStore_ArchiveRole_InUse(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	us := sqlitestore.NewAdminUserStore(conn, w)
	ctx := context.Background()

	_ = rs.CreateRole(ctx, "crew", "Crew", "")
	for _, u := range []string{"a", "b"} {
		if err := us.CreateAdminUser(ctx, "uuid-"+u, u, "x", "crew"); err != nil {
			t.Fatal(err)
		}
	}
	n, err := rs.ArchiveRole(ctx, "crew", "u1")
	if !errors.Is(err, store.ErrRoleInUse) || n != 2 {
		t.Errorf("ArchiveRole = %d, %v; want 2 holders, ErrRoleInUse", n, err)
	}
	if rec, _ := rs.GetRole(ctx, "crew"); rec.Archived() {
		t.Error("a held role was archived")
	}
}

func TestRoleStore_CreateUpdate_Duplicates(t *testing.T) {
	conn := openTestDB(t)
	rs := sqlitestore.NewRoleStore(conn, newTestWriter(t, conn))
	ctx := context.Background()

	_ = rs.CreateRole(ctx, "crew", "Crew", "")
	_ = rs.CreateRole(ctx, "staff", "Staff", "")
	for _, tt := range []struct{ id, name string }{{"crew", "Other"}, {"other", "Crew"}, {"other", "CREW"}} {
		if err := rs.CreateRole(ctx, tt.id, tt.name, ""); !errors.Is(err, store.ErrRoleExists) {
			t.Errorf("CreateRole(%s, %s): %v", tt.id, tt.name, err)
		}
	}
	if err := rs.UpdateRole(ctx, "staff", "Crew", ""); !errors.Is(err, store.ErrRoleExists) {
		t.Errorf("rename onto a taken name: %v", err)
	}
	if err := rs.UpdateRole(ctx, "staff", "Staff", "same name, new description"); err != nil {
		t.Errorf("keeping its own name: %v", err)
	}
}

// The database itself refuses to delete a role, to archive a held or system
// role, and to give an account an archived role, whatever the caller.
func TestRoleTriggers(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	us := sqlitestore.NewAdminUserStore(conn, w)
	ctx := context.Background()

	_ = rs.CreateRole(ctx, "old", "Old", "")
	_ = rs.CreateRole(ctx, "held", "Held", "")
	if err := us.CreateAdminUser(ctx, "uuid-h", "holder", "x", "held"); err != nil {
		t.Fatal(err)
	}
	if _, err := rs.ArchiveRole(ctx, "old", "u1"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, sql string }{
		{"delete a role", `DELETE FROM roles WHERE role_id = 'old'`},
		{"archive a held role", `UPDATE roles SET archived_at_ms = 1 WHERE role_id = 'held'`},
		{"archive a system role", `UPDATE roles SET archived_at_ms = 1 WHERE role_id = 'viewer'`},
		{"create an account with an archived role", `INSERT INTO admin_users(uuid, username, password_hash, role_id, created_at_ms, updated_at_ms) VALUES ('uuid-n','new','x','old',0,0)`},
		{"move an account to an archived role", `UPDATE admin_users SET role_id = 'old' WHERE uuid = 'uuid-h'`},
	} {
		if _, err := conn.ExecContext(ctx, tt.sql); err == nil {
			t.Errorf("%s: allowed", tt.name)
		}
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE role_id IN ('old','held') AND (role_id = 'old') = (archived_at_ms IS NOT NULL)`).Scan(&n); err != nil || n != 2 {
		t.Errorf("roles changed by refused statements: %d, %v", n, err)
	}
}

// ── SetRolePermissions / GetRolePermissions ───────────────────────────────────

func TestRoleStore_Permissions_RoundTrip(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	ctx := context.Background()

	perms := []string{"door.list", "credential.view"}
	if err := rs.SetRolePermissions(ctx, "admin", perms); err != nil {
		t.Fatalf("SetRolePermissions: %v", err)
	}

	got, err := rs.GetRolePermissions(ctx, "admin")
	if err != nil {
		t.Fatalf("GetRolePermissions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 permissions, got %d: %v", len(got), got)
	}
	// Results are sorted lexicographically.
	if got[0] != "credential.view" || got[1] != "door.list" {
		t.Errorf("unexpected permissions: %v", got)
	}
}

func TestRoleStore_Permissions_ReplaceIsFull(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	ctx := context.Background()

	_ = rs.SetRolePermissions(ctx, "operator", []string{"door.unlock_remote", "credential.view"})
	_ = rs.SetRolePermissions(ctx, "operator", []string{"credential.view"})

	got, _ := rs.GetRolePermissions(ctx, "operator")
	if len(got) != 1 || got[0] != "credential.view" {
		t.Errorf("expected only credential.view after replace, got %v", got)
	}
}

func TestRoleStore_Permissions_ClearAll(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	rs := sqlitestore.NewRoleStore(conn, w)
	ctx := context.Background()

	_ = rs.SetRolePermissions(ctx, "viewer", []string{"audit.view"})
	_ = rs.SetRolePermissions(ctx, "viewer", nil)

	got, _ := rs.GetRolePermissions(ctx, "viewer")
	if len(got) != 0 {
		t.Errorf("expected empty permission list, got %v", got)
	}
}

// Migration 0037 renames role.delete to role.archive in place: every role
// that held it holds role.archive, and no permission row is lost.
func TestMigration_RoleDeleteBecomesArchive(t *testing.T) {
	conn := openTestDB(t)
	var archive, del int
	if err := conn.QueryRow(`SELECT
		(SELECT COUNT(*) FROM role_permissions WHERE role_id = 'admin' AND permission = 'role.archive'),
		(SELECT COUNT(*) FROM role_permissions WHERE permission = 'role.delete')`).Scan(&archive, &del); err != nil {
		t.Fatal(err)
	}
	if archive != 1 || del != 0 {
		t.Errorf("admin role.archive rows = %d, role.delete rows = %d; want 1 and 0", archive, del)
	}
}

// A retired permission stays in role_permissions as a record (nothing is
// deleted) but is never returned, so it grants nothing.
func TestRoleStore_RetiredPermissionGrantsNothing(t *testing.T) {
	conn := openTestDB(t)
	rs := sqlitestore.NewRoleStore(conn, newTestWriter(t, conn))
	ctx := context.Background()
	// A row written before migration 0007 refused undefined permissions.
	if _, err := conn.Exec(`DROP TRIGGER trg_role_permissions_known`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO role_permissions(role_id, permission, granted_at_ms) VALUES ('viewer', 'credential.disable', 0)`); err != nil {
		t.Fatal(err)
	}
	got, err := rs.GetRolePermissions(ctx, "viewer")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if p == "credential.disable" {
			t.Fatalf("retired permission returned: %v", got)
		}
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM role_permissions WHERE permission = 'credential.disable'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("retired permission rows = %d, %v; want them kept", n, err)
	}
}
