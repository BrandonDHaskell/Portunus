package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

func runArchiveCLI(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = runArchive(context.Background(), args, &o, &e)
	return code, o.String(), e.String()
}

// archivedDB makes a database whose old door events (in June 2025) were
// moved to the 2025 archive file by the nightly job. It returns the database
// path, the archive directory and the events' content hash.
func archivedDB(t *testing.T) (dbPath, archiveDir, hash string) {
	t.Helper()
	ctx := context.Background()
	dbPath = newCLIDB(t)
	archiveDir = t.TempDir()
	conn, err := db.Open(ctx, db.Config{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w := db.NewWorker(conn)
	defer w.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES ('front', 'Front', 0, 0)`)
	exec(`INSERT INTO modules(module_id, door_id, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES ('ac-000000000001', 'front', 1, 1, 0, 0)`)
	base := time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 40; i++ {
		ms := base.AddDate(0, 0, i).UnixMilli() // June 1 to July 10
		exec(`INSERT INTO access_events(module_id, door_id, received_at_ms, credential_hash, decision_granted, decision_reason, decided_at_ms)
			VALUES ('ac-000000000001', 'front', ?, randomblob(32), 1, 'credential_allowed', ?)`, ms, ms)
	}
	src := sqlitestore.NewLogArchiveStore(conn, w)
	rows, err := src.OldestLogRows(ctx, store.LogAccessEvents, time.Now(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	hash, _ = store.HashLogRows(rows)
	a := service.NewLogArchiver(src, func(ctx context.Context, year int) (store.LogArchiveFile, error) {
		return sqlitestore.OpenArchiveFile(ctx, archiveDir, year)
	}, sqlitestore.NewAuditStore(conn, w), service.LogArchiveConfig{AccessLogAfterDays: 90}, log.New(io.Discard, "", 0))
	if err := a.Run(ctx); err != nil {
		t.Fatal(err)
	}
	return dbPath, archiveDir, hash
}

func countRows(t *testing.T, conn *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A restore round trip puts back exactly the chosen days, identical to what
// was archived, leaves the archive's copy, and is audited as a host command.
func TestArchiveCLI_RestoreRoundTrip(t *testing.T) {
	dbPath, dir, hash := archivedDB(t)
	archive := filepath.Join(dir, db.ArchiveFileName(2025))

	code, out, stderr := runArchiveCLI("restore", "--db", dbPath, "--archive", archive, "--from", "2025-06-01", "--to", "2025-06-10", "--table", "access_events")
	if code != exitOK || !strings.Contains(out, "access_events: 10 record(s)") {
		t.Fatalf("partial restore: exit %d, %q %q", code, out, stderr)
	}
	code, out, stderr = runArchiveCLI("restore", "--db", dbPath, "--archive", archive, "--from", "2025-01-01", "--to", "2025-12-31")
	if code != exitOK || !strings.Contains(out, "access_events: 40 record(s)") {
		t.Fatalf("full restore: exit %d, %q %q", code, out, stderr)
	}

	conn, err := db.OpenExisting(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w := db.NewWorker(conn)
	defer w.Close()
	rows, err := sqlitestore.NewLogArchiveStore(conn, w).OldestLogRows(context.Background(), store.LogAccessEvents, time.Now(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.HashLogRows(rows); got != hash || len(rows) != 40 {
		t.Fatalf("restored %d rows, hash match %v; want the 40 archived rows, identical", len(rows), got == hash)
	}
	if n := countRows(t, conn, `SELECT COUNT(*) FROM audit_log WHERE action = 'log.restore' AND actor_type = 'cli' AND result = 'success'`); n != 2 {
		t.Fatalf("%d log.restore entries, want 2", n)
	}
	arch, err := db.OpenExistingArchive(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	defer arch.Close()
	if n := countRows(t, arch, `SELECT COUNT(*) FROM access_events`); n != 40 {
		t.Fatalf("archive holds %d rows after the restore, want all 40", n)
	}
}

// Restore refuses while the server runs, a missing archive, and bad dates,
// and never creates either file.
func TestArchiveCLI_Refusals(t *testing.T) {
	dbPath, dir, _ := archivedDB(t)
	archive := filepath.Join(dir, db.ArchiveFileName(2025))
	release, err := db.Lock(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runArchiveCLI("restore", "--db", dbPath, "--archive", archive, "--from", "2025-06-01", "--to", "2025-06-02"); code != exitError || !strings.Contains(stderr, "stop the server first") {
		t.Errorf("while the server runs: exit %d, %q", code, stderr)
	}
	release()
	missing := filepath.Join(dir, db.ArchiveFileName(1999))
	if code, _, stderr := runArchiveCLI("restore", "--db", dbPath, "--archive", missing, "--from", "1999-01-01", "--to", "1999-01-02"); code != exitError || !strings.Contains(stderr, "does not exist") {
		t.Errorf("missing archive: exit %d, %q", code, stderr)
	}
	if code, _, _ := runArchiveCLI("restore", "--db", dbPath, "--archive", archive, "--from", "2025-06-02", "--to", "2025-06-01"); code != exitUsage {
		t.Errorf("--to before --from: exit %d, want usage", code)
	}
	if code, _, _ := runArchiveCLI("restore", "--db", dbPath, "--archive", archive, "--from", "2025-06-01", "--to", "2025-06-02", "--table", "members"); code != exitUsage {
		t.Errorf("unknown table: exit %d, want usage", code)
	}
}

// Compaction gives back freed space and refuses while the server runs.
func TestAdminCLI_Compact(t *testing.T) {
	dbPath, _, _ := archivedDB(t)
	release, err := db.Lock(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runCLI("compact", "--db", dbPath); code != exitError || !strings.Contains(stderr, "stop the server first") {
		t.Errorf("while the server runs: exit %d, %q", code, stderr)
	}
	release()
	code, out, stderr := runCLI("compact", "--db", dbPath)
	if code != exitOK || !strings.Contains(out, "Compacted") {
		t.Fatalf("compact: exit %d, %q %q", code, out, stderr)
	}
}
