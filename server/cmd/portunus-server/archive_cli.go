package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

const archiveUsage = `usage: portunus-server archive restore --db PATH --archive FILE --from DATE --to DATE [--table NAME]

Copies log records from a yearly archive file back into the main database,
under their original keys, and verifies them. Run it on the server host as
the portunus user, with the server stopped. Neither file is created or
migrated, and the archive keeps its copy.

  --db PATH       the main database (PORTUNUS_DB_PATH)
  --archive FILE  a yearly archive file, e.g. archive/portunus-archive-2025.db
  --from DATE     first day to restore, YYYY-MM-DD (UTC)
  --to DATE       last day to restore, YYYY-MM-DD (UTC), inclusive
  --table NAME    access_events, audit_log, or all (default all)

A restored record still older than its archive threshold is moved back to
the archive by the next nightly run: raise or turn off the threshold first
if it must stay. The restore is audited as a host command.
`

// runArchive runs `portunus-server archive ...` and returns the exit code.
func runArchive(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "restore" {
		_, _ = fmt.Fprint(stderr, archiveUsage)
		return exitUsage
	}
	fs := flag.NewFlagSet("archive restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprint(stderr, archiveUsage) }
	dbPath := fs.String("db", "", "")
	archive := fs.String("archive", "", "")
	fromS := fs.String("from", "", "")
	toS := fs.String("to", "", "")
	table := fs.String("table", "all", "")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	usage := func(msg string) int {
		_, _ = fmt.Fprintln(stderr, "archive restore: "+msg)
		_, _ = fmt.Fprint(stderr, archiveUsage)
		return exitUsage
	}
	if *dbPath == "" || *archive == "" || *fromS == "" || *toS == "" || fs.NArg() > 0 {
		return usage("--db, --archive, --from and --to are required")
	}
	from, err1 := time.Parse(time.DateOnly, *fromS)
	to, err2 := time.Parse(time.DateOnly, *toS)
	if err1 != nil || err2 != nil || to.Before(from) {
		return usage("--from and --to are dates (YYYY-MM-DD), --to not before --from")
	}
	tables := map[string][]store.LogTable{
		"all": store.LogTables, "access_events": {store.LogAccessEvents}, "audit_log": {store.LogAudit},
	}[*table]
	if tables == nil {
		return usage("--table is access_events, audit_log or all")
	}

	req := service.LogRestore{Tables: tables, From: from, To: to.AddDate(0, 0, 1), ArchiveName: filepath.Base(*archive)}
	counts, err := restoreFromHost(ctx, *dbPath, *archive, req)
	for _, t := range tables {
		_, _ = fmt.Fprintf(stdout, "%s: %d record(s) restored and verified\n", t, counts[t])
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "archive restore: %v\n", err)
		return exitError
	}
	_, _ = fmt.Fprintln(stdout, "Restored records still past their archive threshold move back at the next nightly run.")
	return exitOK
}

func restoreFromHost(ctx context.Context, dbPath, archivePath string, req service.LogRestore) (map[store.LogTable]int64, error) {
	release, err := lockForHostCommand(dbPath)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := sqlitestore.OpenExistingArchiveFile(ctx, archivePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	conn, err := db.OpenExisting(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	writer := db.NewWorker(conn)
	defer writer.Close()
	return service.RestoreLogs(ctx, sqlitestore.NewLogArchiveStore(conn, writer), file,
		sqlitestore.NewAuditStore(conn, writer), hostActor(), req)
}
