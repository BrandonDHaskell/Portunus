package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// Archiving an account ends its sessions and records who and when; restoring
// brings it back. Nothing is deleted (audit Q3, Q4).
func TestAccountArchive_EndsSessionsAndRestores(t *testing.T) {
	ctx := context.Background()
	conn, w := openSvcTestDB(t)
	users := sqlitestore.NewAdminUserStore(conn, w)
	sessions := sqlitestore.NewSessionStore(conn, w)
	svc := service.NewAdminUserService(users, sqlitestore.NewRoleStore(conn, w), sessions, sqlitestore.NewAuditStore(conn, w))
	seedAdminUser(t, users, "uuid-boss", "admin", true)
	seedAdminUser(t, users, "uuid-op", "operator", true)
	if err := sessions.CreateSession(ctx, "sess-op", "uuid-op", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if err := svc.Archive(ctx, "uuid-op", "uuid-boss", allPerms()); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if _, err := sessions.GetSession(ctx, "sess-op"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("session after archive = %v, want it ended", err)
	}
	rec, _ := users.GetAdminUserByUUID(ctx, "uuid-op")
	if !rec.Archived || rec.ArchivedAt == nil || rec.ArchivedByUUID != "uuid-boss" {
		t.Fatalf("archive record = %+v", rec)
	}
	if err := svc.Archive(ctx, "uuid-op", "uuid-boss", allPerms()); !errors.Is(err, service.ErrAdminUserAlreadyArchived) {
		t.Fatalf("second archive = %v", err)
	}

	if err := svc.Restore(ctx, "uuid-op", "uuid-boss", allPerms()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if rec, _ = users.GetAdminUserByUUID(ctx, "uuid-op"); rec.Archived {
		t.Fatalf("restored account still archived: %+v", rec)
	}
}

// The last active admin cannot be archived, and the store checks it inside
// the write (DB-BL-03): an expired admin does not count.
func TestAccountArchive_LastActiveAdminInsideTheWrite(t *testing.T) {
	ctx := context.Background()
	conn, w := openSvcTestDB(t)
	users := sqlitestore.NewAdminUserStore(conn, w)
	seedAdminUser(t, users, "uuid-a", "admin", true)
	seedAdminUser(t, users, "uuid-b", "admin", true)
	past := time.Now().Add(-time.Hour)
	if err := users.SetAdminUserExpiry(ctx, "uuid-a", &past); err != nil {
		t.Fatal(err)
	}
	if err := users.ArchiveAdminUser(ctx, "uuid-b", "", "admin"); !errors.Is(err, store.ErrLastActiveAdmin) {
		t.Fatalf("archive of the only unexpired admin = %v, want ErrLastActiveAdmin", err)
	}
	if err := users.ArchiveAdminUser(ctx, "uuid-a", "", "admin"); err != nil {
		t.Fatalf("archive of an expired admin: %v", err)
	}
}
