package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

//go:embed archive_migrations/*.sql
var archiveMigrationsFS embed.FS

// migrationSet is one database kind's embedded migrations: the main
// database, or a yearly log archive file.
type migrationSet struct {
	fs  embed.FS
	dir string
}

var (
	mainMigrations    = migrationSet{migrationsFS, "migrations"}
	archiveMigrations = migrationSet{archiveMigrationsFS, "archive_migrations"}
)

type migration struct {
	version int
	name    string
	sql     string
}

// ErrSchemaUnknown means the database records migrations this binary does
// not have: a newer server migrated it (this one is a downgrade) or it is
// not a Portunus database. Running against a schema the code does not know
// could misread or corrupt data, so callers refuse to start.
var ErrSchemaUnknown = errors.New("database schema has migrations this server does not know")

// ErrMigrationChanged means a migration this database already applied has
// different SQL in this binary: someone edited a migration after it shipped,
// so two databases can claim one version with different schemas (DB-OPS-04).
// A shipped migration is never edited; a change goes in a new one.
var ErrMigrationChanged = errors.New("an applied migration's SQL differs from this server's copy")

// SchemaStatus compares a database's applied migrations with the ones this
// binary embeds.
type SchemaStatus struct {
	// Tracked is false when the database has no schema_migrations table: a
	// new, empty database, or not a Portunus database at all.
	Tracked bool
	Latest  int   // the newest migration this binary embeds
	Pending []int // embedded but not applied: an upgrade needs these
	Unknown []int // applied but not embedded: see ErrSchemaUnknown
}

// Current reports whether the schema is exactly what this binary expects.
func (s SchemaStatus) Current() bool {
	return s.Tracked && len(s.Pending) == 0 && len(s.Unknown) == 0
}

// CheckSchema reads which migrations a database has applied, without
// changing anything.
func CheckSchema(ctx context.Context, db *sql.DB) (SchemaStatus, error) {
	return checkSchema(ctx, db, mainMigrations)
}

// CheckArchiveSchema is CheckSchema for a log archive file.
func CheckArchiveSchema(ctx context.Context, db *sql.DB) (SchemaStatus, error) {
	return checkSchema(ctx, db, archiveMigrations)
}

func checkSchema(ctx context.Context, db *sql.DB, set migrationSet) (SchemaStatus, error) {
	ms, err := set.load()
	if err != nil {
		return SchemaStatus{}, err
	}
	st := SchemaStatus{Latest: ms[len(ms)-1].version}

	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&n); err != nil {
		return SchemaStatus{}, fmt.Errorf("check schema_migrations: %w", err)
	}
	applied := map[int]bool{}
	if n > 0 {
		st.Tracked = true
		rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
		if err != nil {
			return SchemaStatus{}, fmt.Errorf("read schema_migrations: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var v int
			if err := rows.Scan(&v); err != nil {
				return SchemaStatus{}, fmt.Errorf("read schema_migrations: %w", err)
			}
			applied[v] = true
		}
		if err := rows.Err(); err != nil {
			return SchemaStatus{}, fmt.Errorf("read schema_migrations: %w", err)
		}
	}
	embedded := map[int]bool{}
	for _, m := range ms {
		embedded[m.version] = true
		if !applied[m.version] {
			st.Pending = append(st.Pending, m.version)
		}
	}
	for v := range applied {
		if !embedded[v] {
			st.Unknown = append(st.Unknown, v)
		}
	}
	sort.Ints(st.Unknown)
	return st, nil
}

// Migrate brings the schema up to this binary's latest migration, applying
// each pending one in its own transaction. It refuses, changing nothing,
// when the database records migrations this binary does not know.
func Migrate(ctx context.Context, db *sql.DB) error {
	return migrate(ctx, db, nil)
}

// MigrateArchive brings a log archive file to this binary's archive schema,
// with the same refusals as Migrate.
func MigrateArchive(ctx context.Context, db *sql.DB) error {
	return migrateSet(ctx, db, archiveMigrations, nil)
}

func migrate(ctx context.Context, db *sql.DB, logger *log.Logger) error {
	return migrateSet(ctx, db, mainMigrations, logger)
}

func migrateSet(ctx context.Context, db *sql.DB, set migrationSet, logger *log.Logger) error {
	st, err := checkSchema(ctx, db, set)
	if err != nil {
		return err
	}
	if len(st.Unknown) > 0 {
		return fmt.Errorf("%w: database has migration(s) %v, this server knows up to %04d; run a server at least as new as the one that migrated it",
			ErrSchemaUnknown, st.Unknown, st.Latest)
	}

	// Ensure migration tracking exists (outside versioned migrations so it's always available).
	if _, err := db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at_ms INTEGER NOT NULL
);`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	ms, err := set.load()
	if err != nil {
		return err
	}
	if err := verifyChecksums(ctx, db, ms); err != nil {
		return err
	}
	pending := map[int]bool{}
	for _, v := range st.Pending {
		pending[v] = true
	}
	for _, m := range ms {
		if !pending[m.version] {
			continue
		}
		if logger != nil {
			logger.Printf("db: applying migration %s", m.name)
		}

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}

		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}

		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations(version, applied_at_ms, sha256) VALUES(?, ?, ?);",
			m.version, time.Now().UTC().UnixMilli(), m.checksum(),
		); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %s: %w", m.name, err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", m.name, err)
		}
	}
	return nil
}

func (m migration) checksum() string {
	sum := sha256.Sum256([]byte(m.sql))
	return hex.EncodeToString(sum[:])
}

// verifyChecksums refuses a database whose applied migrations were recorded
// with SQL other than this binary's. Versions applied before checksums were
// kept get this binary's checksum recorded the first time: the best
// available record of what they ran.
func verifyChecksums(ctx context.Context, db *sql.DB, ms []migration) error {
	var has int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info('schema_migrations') WHERE name = 'sha256'`).Scan(&has); err != nil {
		return fmt.Errorf("check schema_migrations: %w", err)
	}
	if has == 0 {
		if _, err := db.ExecContext(ctx, `ALTER TABLE schema_migrations ADD COLUMN sha256 TEXT`); err != nil {
			return fmt.Errorf("add schema_migrations.sha256: %w", err)
		}
	}
	byVersion := map[int]migration{}
	for _, m := range ms {
		byVersion[m.version] = m
	}
	rows, err := db.QueryContext(ctx, `SELECT version, COALESCE(sha256, '') FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("read schema_migrations: %w", err)
	}
	type row struct {
		version int
		sum     string
	}
	var applied []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.version, &r.sum); err != nil {
			rows.Close()
			return fmt.Errorf("read schema_migrations: %w", err)
		}
		applied = append(applied, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read schema_migrations: %w", err)
	}
	var changed []string
	for _, r := range applied {
		m, ok := byVersion[r.version]
		if !ok {
			continue // unknown versions were refused already
		}
		switch r.sum {
		case "":
			if _, err := db.ExecContext(ctx, `UPDATE schema_migrations SET sha256 = ? WHERE version = ?`, m.checksum(), r.version); err != nil {
				return fmt.Errorf("record checksum of %s: %w", m.name, err)
			}
		case m.checksum():
		default:
			changed = append(changed, m.name)
		}
	}
	if len(changed) > 0 {
		return fmt.Errorf("%w: %s; restore the shipped file and put the change in a new migration",
			ErrMigrationChanged, strings.Join(changed, ", "))
	}
	return nil
}

// embeddedMigrations returns this binary's main migrations in version order.
func embeddedMigrations() ([]migration, error) { return mainMigrations.load() }

// load returns the set's migrations in version order.
func (set migrationSet) load() ([]migration, error) {
	entries, err := set.fs.ReadDir(set.dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir: %w", err)
	}
	var ms []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		v, err := parseVersion(e.Name()) // e.g. 0001_init.sql -> 1
		if err != nil {
			return nil, err
		}
		b, err := set.fs.ReadFile(set.dir + "/" + e.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", e.Name(), err)
		}
		ms = append(ms, migration{version: v, name: e.Name(), sql: string(b)})
	}
	if len(ms) == 0 {
		return nil, errors.New("no embedded migrations")
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	return ms, nil
}

func parseVersion(filename string) (int, error) {
	parts := strings.SplitN(filename, "_", 2)
	if len(parts) < 1 {
		return 0, fmt.Errorf("bad migration filename: %s", filename)
	}
	s := strings.TrimLeft(parts[0], "0")
	if s == "" {
		s = "0"
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("bad migration version %s: %w", filename, err)
	}
	return v, nil
}
