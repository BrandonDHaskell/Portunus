package db_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

func TestCheckSchema_States(t *testing.T) {
	ctx := context.Background()
	conn := emptyMemDB(t)

	st, err := db.CheckSchema(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	if st.Tracked || st.Current() || len(st.Pending) != st.Latest {
		t.Fatalf("empty database: %+v, want untracked with every migration pending", st)
	}

	// Behind: everything applied except the latest (an upgrade's state).
	if _, err := conn.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ms INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO schema_migrations VALUES (?, 0)`, st.Latest); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`DELETE FROM schema_migrations WHERE version = ?`, st.Latest); err != nil {
		t.Fatal(err)
	}
	if st, _ = db.CheckSchema(ctx, conn); !st.Tracked || !slices.Equal(st.Pending, []int{st.Latest}) || len(st.Unknown) != 0 {
		t.Fatalf("one behind: %+v", st)
	}
	if err := db.Migrate(ctx, conn); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if st, _ = db.CheckSchema(ctx, conn); !st.Current() {
		t.Fatalf("after upgrade: %+v, want current", st)
	}

	// Ahead: a newer server migrated this database. Refuse, change nothing.
	if _, err := conn.Exec(`INSERT INTO schema_migrations VALUES (9999, 0)`); err != nil {
		t.Fatal(err)
	}
	if st, _ = db.CheckSchema(ctx, conn); st.Current() || !slices.Equal(st.Unknown, []int{9999}) {
		t.Fatalf("ahead: %+v", st)
	}
	var before int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&before)
	if err := db.Migrate(ctx, conn); !errors.Is(err, db.ErrSchemaUnknown) || !strings.Contains(err.Error(), "9999") {
		t.Fatalf("Migrate on a newer schema: %v, want ErrSchemaUnknown naming 9999", err)
	}
	var after int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&after)
	if after != before {
		t.Errorf("a refused Migrate changed schema_migrations: %d -> %d rows", before, after)
	}
}

// The server refuses to start on a database a newer server migrated, and
// logs each migration it applies on an upgrade.
func TestOpen_SchemaChecks(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "portunus.db")
	var logs bytes.Buffer
	conn, err := db.Open(ctx, db.Config{Path: path, Logger: log.New(&logs, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "db: applying migration 0001_") {
		t.Errorf("migrations not logged: %q", logs.String())
	}
	if _, err := conn.Exec(`INSERT INTO schema_migrations VALUES (9999, 0)`); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	if c, err := db.Open(ctx, db.Config{Path: path}); !errors.Is(err, db.ErrSchemaUnknown) {
		if c != nil {
			c.Close()
		}
		t.Fatalf("Open on a newer schema: %v, want ErrSchemaUnknown", err)
	}
}

func TestOpenExisting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	missing := filepath.Join(dir, "data", "portunus.db")
	if _, err := db.OpenExisting(ctx, missing); err == nil {
		t.Fatal("opened a database that does not exist")
	}
	if _, err := os.Stat(filepath.Dir(missing)); !errors.Is(err, os.ErrNotExist) {
		t.Error("OpenExisting created the database's directory")
	}
	if _, err := db.OpenExisting(ctx, dir); err == nil {
		t.Error("opened a directory")
	}
	if _, err := db.OpenExisting(ctx, ""); err == nil {
		t.Error("opened an empty path")
	}

	// An SQLite file that is not a Portunus database.
	foreign := filepath.Join(dir, "other.db")
	if err := os.WriteFile(foreign, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OpenExisting(ctx, foreign); !errors.Is(err, db.ErrSchemaNotCurrent) {
		t.Errorf("foreign database: %v, want ErrSchemaNotCurrent", err)
	}

	good := filepath.Join(dir, "portunus.db")
	conn, err := db.Open(ctx, db.Config{Path: good})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := db.CheckSchema(ctx, conn)
	conn.Close()
	c, err := db.OpenExisting(ctx, good)
	if err != nil {
		t.Fatalf("current database: %v", err)
	}
	c.Close()

	// Behind: the tool refuses instead of migrating.
	conn, _ = db.Open(ctx, db.Config{Path: good})
	if _, err := conn.Exec(`DELETE FROM schema_migrations WHERE version = ?`, st.Latest); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, err := db.OpenExisting(ctx, good); !errors.Is(err, db.ErrSchemaNotCurrent) || !strings.Contains(err.Error(), "start the server") {
		t.Errorf("pending migration: %v", err)
	}
}
