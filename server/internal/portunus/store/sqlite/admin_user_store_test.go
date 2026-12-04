package sqlite_test

import (
	"context"
	"testing"
	"time"

	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// CountLastingAdmins counts the other accounts holding the role that are
// not archived and have no expiry: an expiry, even a future one, means the
// account will lapse.
func TestAdminUserStore_CountLastingAdmins(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	us := sqlitestore.NewAdminUserStore(conn, w)
	ctx := context.Background()

	if n, err := us.CountLastingAdmins(ctx, "admin", ""); err != nil || n != 0 {
		t.Fatalf("empty: n = %d, err %v; want 0", n, err)
	}
	for _, u := range []struct{ uuid, role string }{
		{"lasting", "admin"}, {"archived", "admin"}, {"dated", "admin"}, {"other", "operator"}, {"self", "admin"},
	} {
		if err := us.CreateAdminUser(ctx, u.uuid, u.uuid, "hash", u.role); err != nil {
			t.Fatalf("CreateAdminUser %s: %v", u.uuid, err)
		}
	}
	if err := us.ArchiveAdminUser(ctx, "archived", "", ""); err != nil {
		t.Fatalf("ArchiveAdminUser: %v", err)
	}
	future := time.Now().Add(365 * 24 * time.Hour)
	if err := us.SetAdminUserExpiry(ctx, "dated", &future); err != nil {
		t.Fatalf("SetAdminUserExpiry: %v", err)
	}

	if n, err := us.CountLastingAdmins(ctx, "admin", "self"); err != nil || n != 1 {
		t.Errorf("admin excluding self: n = %d, err %v; want 1 (only lasting)", n, err)
	}
	if n, err := us.CountLastingAdmins(ctx, "admin", "lasting"); err != nil || n != 1 {
		t.Errorf("admin excluding lasting: n = %d, err %v; want 1 (only self)", n, err)
	}
	if n, err := us.CountLastingAdmins(ctx, "operator", ""); err != nil || n != 1 {
		t.Errorf("operator: n = %d, err %v; want 1", n, err)
	}
}

// A NULL role_id must read back as "no role", never as the superuser role.
// Coalescing it to 'admin' would grant full permissions to an unassigned row.
func TestAdminUserStore_NullRole_IsNotAdmin(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	us := sqlitestore.NewAdminUserStore(conn, w)
	ctx := context.Background()

	if err := us.CreateAdminUser(ctx, "u-null", "norole", "hash", "admin"); err != nil {
		t.Fatalf("CreateAdminUser: %v", err)
	}
	if _, err := conn.Exec(`UPDATE admin_users SET role_id = NULL WHERE uuid = 'u-null'`); err != nil {
		t.Fatalf("null role: %v", err)
	}

	rec, err := us.GetAdminUserByUUID(ctx, "u-null")
	if err != nil {
		t.Fatalf("GetAdminUserByUUID: %v", err)
	}
	if rec.RoleID != "" {
		t.Errorf("RoleID = %q for NULL role_id, want empty", rec.RoleID)
	}
	n, err := us.CountLastingAdmins(ctx, "admin", "")
	if err != nil {
		t.Fatalf("CountLastingAdmins: %v", err)
	}
	if n != 0 {
		t.Errorf("NULL-role row counted as admin: got %d, want 0", n)
	}
}
