package db

import (
	"context"
	"database/sql"
	"embed"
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
	ms, err := embeddedMigrations()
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

func migrate(ctx context.Context, db *sql.DB, logger *log.Logger) error {
	st, err := CheckSchema(ctx, db)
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

	ms, err := embeddedMigrations()
	if err != nil {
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
			"INSERT INTO schema_migrations(version, applied_at_ms) VALUES(?, ?);",
			m.version, time.Now().UTC().UnixMilli(),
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

// embeddedMigrations returns this binary's migrations in version order.
func embeddedMigrations() ([]migration, error) {
	entries, err := migrationsFS.ReadDir("migrations")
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
		b, err := migrationsFS.ReadFile("migrations/" + e.Name())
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
