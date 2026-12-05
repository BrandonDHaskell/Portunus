package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
)

type Config struct {
	Path string // e.g. "./data/portunus.db"; ":memory:" for an ephemeral DB
	// Logger, when set, reports each migration applied at open.
	Logger *log.Logger
}

func Open(ctx context.Context, cfg Config) (*sql.DB, error) {
	if cfg.Path == "" {
		cfg.Path = "./data/portunus.db"
	}

	// Ensure DB parent directory exists with restrictive permissions so the
	// credential store, session tokens, and bcrypt hashes are not world-readable
	// (F-8).  0o700: only the service user can enter or list the directory.
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}

	// modernc.org/sqlite DSN with per-connection PRAGMAs.
	// These are good defaults for a single-process server:
	// - foreign_keys ON
	// - WAL for better concurrency
	// - synchronous FULL: a power cut must not roll back the last access
	//   events and audit entries, the records an incident needs; write
	//   volume is low, so the extra fsync costs little (DB-OPS-03)
	// - secure_delete: deleted session rows and pruned heartbeats are
	//   overwritten, not left in free pages (DB-SEC-03)
	// - busy_timeout to reduce SQLITE_BUSY under load
	dsn := fmt.Sprintf(
		"file:%s?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=secure_delete(1)&_pragma=busy_timeout(5000)",
		cfg.Path,
	)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sql.Open: %w", err)
	}

	// Strong safety for SQLite in servers: single connection.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	// Validate connection early.
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}

	// Apply pending migrations; refuse a schema this binary does not know.
	if err := migrate(ctx, db, cfg.Logger); err != nil {
		_ = db.Close()
		return nil, err
	}

	// Tighten file permissions after open so the DB file and its WAL/SHM
	// companions are readable only by the service user (F-8).
	// Best-effort: WAL and SHM may not exist yet for a fresh DB.
	chmodIfExists(cfg.Path, 0o600)
	chmodIfExists(cfg.Path+"-wal", 0o600)
	chmodIfExists(cfg.Path+"-shm", 0o600)

	return db, nil
}

func chmodIfExists(path string, mode os.FileMode) {
	_ = os.Chmod(path, mode)
}

// ErrSchemaNotCurrent means OpenExisting found a schema that is not exactly
// this binary's: pending migrations, unknown ones, or no Portunus schema.
var ErrSchemaNotCurrent = errors.New("database schema is not current for this binary")

// OpenExisting opens an existing Portunus database for an offline tool. It
// never creates or migrates anything: the path must be an existing regular
// file, SQLite opens it read-write without create, and the schema must be
// exactly this binary's latest. A recovery tool that silently created an
// empty database, or migrated production as a side effect, would hide the
// real problem.
func OpenExisting(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("a database path is required")
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("database %s does not exist (it is never created here): %w", path, os.ErrNotExist)
	}
	if err != nil {
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("database %s is not a regular file", path)
	}
	dsn := fmt.Sprintf(
		"file:%s?mode=rw&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=secure_delete(1)&_pragma=busy_timeout(5000)",
		path,
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sql.Open: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("db ping: %w", err)
	}
	st, err := CheckSchema(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	switch {
	case !st.Tracked:
		err = fmt.Errorf("%w: %s has no schema_migrations table; it is not a Portunus database", ErrSchemaNotCurrent, path)
	case len(st.Unknown) > 0:
		err = fmt.Errorf("%w: it has migration(s) %v that this binary does not know (latest %04d); use the binary the server runs", ErrSchemaNotCurrent, st.Unknown, st.Latest)
	case len(st.Pending) > 0:
		err = fmt.Errorf("%w: migration(s) %v are pending; start the server once to apply them, then retry", ErrSchemaNotCurrent, st.Pending)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// ArchiveFileName is the yearly log archive file for year.
func ArchiveFileName(year int) string { return fmt.Sprintf("portunus-archive-%04d.db", year) }

// OpenArchive opens the year's log archive file in dir for the nightly job,
// creating it (mode 0640) and migrating it to this binary's archive schema.
// A file with migrations this binary does not know, or an edited one, is
// refused, so the job stops and the rows stay in the main database.
func OpenArchive(ctx context.Context, dir string, year int) (*sql.DB, error) {
	path := filepath.Join(dir, ArchiveFileName(year))
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640) //nolint:gosec // G302: 0640 like the database itself, so the portunus group can back it up
		if err != nil {
			return nil, fmt.Errorf("create archive %s: %w", path, err)
		}
		_ = f.Close()
	}
	dsn := fmt.Sprintf(
		"file:%s?mode=rw&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)",
		path,
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open archive %s: %w", path, err)
	}
	conn.SetMaxOpenConns(1)
	if err := MigrateArchive(ctx, conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("archive %s: %w", path, err)
	}
	return conn, nil
}

// OpenExistingArchive opens a log archive file for a host command. It is
// never created or migrated: it must exist with exactly this binary's
// archive schema.
func OpenExistingArchive(ctx context.Context, path string) (*sql.DB, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("archive %s does not exist", path)
	}
	if err != nil {
		return nil, fmt.Errorf("archive %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("archive %s is not a regular file", path)
	}
	conn, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=rw&_pragma=busy_timeout(5000)", path))
	if err != nil {
		return nil, fmt.Errorf("open archive %s: %w", path, err)
	}
	conn.SetMaxOpenConns(1)
	st, err := CheckArchiveSchema(ctx, conn)
	if err == nil && !st.Current() {
		err = fmt.Errorf("%w: archive %s is not at this binary's archive schema (pending %v, unknown %v)",
			ErrSchemaNotCurrent, path, st.Pending, st.Unknown)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
