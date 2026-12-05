package sqlite_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

func columns(t *testing.T, conn *sql.DB, table string) []string {
	t.Helper()
	rows, err := conn.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// The columns the archive job copies are exactly the main table's, and the
// archive file's apart from its own two: a column added to a log without
// the archive learning of it would be lost when its rows move.
func TestLogColumnsMatchBothSchemas(t *testing.T) {
	main := openTestDB(t)
	arch, err := db.OpenArchive(context.Background(), t.TempDir(), 2026)
	if err != nil {
		t.Fatal(err)
	}
	defer arch.Close()
	for _, lt := range store.LogTables {
		want := store.LogColumns(lt)
		got := columns(t, main, string(lt))
		slices.Sort(got)
		w := slices.Clone(want)
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s main columns %v, archive job copies %v", lt, got, want)
		}
		got = columns(t, arch, string(lt))
		if !slices.Equal(got, append(slices.Clone(want), "archived_at_ms", "archive_run")) {
			t.Errorf("%s archive columns %v, want %v + archived_at_ms, archive_run", lt, got, want)
		}
	}
}
