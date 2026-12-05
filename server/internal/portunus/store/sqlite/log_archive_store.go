package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// LogArchiveStore is the main database's side of the nightly archive job.
type LogArchiveStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewLogArchiveStore(db *sql.DB, writer *dbpkg.Worker) *LogArchiveStore {
	return &LogArchiveStore{db: db, writer: writer}
}

func (s *LogArchiveStore) OldestLogRows(ctx context.Context, t store.LogTable, before time.Time, limit int) ([]store.LogRow, error) {
	if err := knownLog(t); err != nil {
		return nil, err
	}
	cols := store.LogColumns(t)
	//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s < ? ORDER BY %s, %s LIMIT ?;`,
		strings.Join(cols, ", "), t, store.LogTimeColumn(t), store.LogTimeColumn(t), cols[0])
	return queryLogRows(ctx, dbpkg.Reader(ctx, s.db), t, q, before.UTC().UnixMilli(), limit)
}

func (s *LogArchiveStore) RemoveLogRows(ctx context.Context, t store.LogTable, rows []store.LogRow) error {
	if err := knownLog(t); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	want, err := store.HashLogRows(rows)
	if err != nil {
		return err
	}
	keys := make([]any, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	return s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		got, err := logRowsByKey(ctx, tx, t, keys)
		if err != nil {
			return err
		}
		h, err := store.HashLogRows(got)
		if err != nil {
			return err
		}
		if len(got) != len(rows) || h != want {
			return store.ErrLogRowsChanged
		}
		//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
		q := fmt.Sprintf(`DELETE FROM %s WHERE %s IN (%s);`, t, store.LogColumns(t)[0], placeholders(len(keys)))
		res, err := tx.ExecContext(ctx, q, keys...)
		if err != nil {
			return fmt.Errorf("remove archived %s rows: %w", t, err)
		}
		if n, _ := res.RowsAffected(); n != int64(len(keys)) {
			return store.ErrLogRowsChanged
		}
		return nil
	})
}

func (s *LogArchiveStore) CountLogRowsBefore(ctx context.Context, t store.LogTable, before time.Time) (int64, error) {
	if err := knownLog(t); err != nil {
		return 0, err
	}
	var n int64
	//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
	q := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s < ?;`, t, store.LogTimeColumn(t))
	if err := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx, q, before.UTC().UnixMilli()).Scan(&n); err != nil {
		return 0, fmt.Errorf("count %s before: %w", t, err)
	}
	return n, nil
}

func (s *LogArchiveStore) RestoreLogRows(ctx context.Context, t store.LogTable, rows []store.LogRow) ([]store.LogRow, error) {
	if err := knownLog(t); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	cols := store.LogColumns(t)
	//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
	q := fmt.Sprintf(`INSERT OR IGNORE INTO %s (%s) VALUES (%s);`, t, strings.Join(cols, ", "), placeholders(len(cols)))
	keys := make([]any, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	var out []store.LogRow
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.ExecContext(ctx, q, r.Values...); err != nil {
				return fmt.Errorf("restore %s row: %w", t, err)
			}
		}
		var err error
		out, err = logRowsByKey(ctx, tx, t, keys)
		return err
	})
	return out, err
}

// ArchiveFile is one year's archive file, open for one run.
type ArchiveFile struct{ conn *sql.DB }

// OpenArchiveFile opens (creating and migrating) the year's file in dir.
func OpenArchiveFile(ctx context.Context, dir string, year int) (store.LogArchiveFile, error) {
	conn, err := dbpkg.OpenArchive(ctx, dir, year)
	if err != nil {
		return nil, err
	}
	return &ArchiveFile{conn: conn}, nil
}

func (f *ArchiveFile) AddLogRows(ctx context.Context, t store.LogTable, rows []store.LogRow, runID string) error {
	if err := knownLog(t); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	cols := append(append([]string{}, store.LogColumns(t)...), "archived_at_ms", "archive_run")
	//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
	q := fmt.Sprintf(`INSERT OR IGNORE INTO %s (%s) VALUES (%s);`, t, strings.Join(cols, ", "), placeholders(len(cols)))
	tx, err := f.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, q)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	now := time.Now().UTC().UnixMilli()
	for _, r := range rows {
		args := append(append([]any{}, r.Values...), now, runID)
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return fmt.Errorf("archive %s row: %w", t, err)
		}
	}
	_ = stmt.Close()
	return tx.Commit()
}

func (f *ArchiveFile) LogRows(ctx context.Context, t store.LogTable, keys []any) ([]store.LogRow, error) {
	return logRowsByKey(ctx, f.conn, t, keys)
}

func (f *ArchiveFile) LogRowsBetween(ctx context.Context, t store.LogTable, from, to time.Time, after store.LogPage, limit int) ([]store.LogRow, error) {
	if err := knownLog(t); err != nil {
		return nil, err
	}
	cols := store.LogColumns(t)
	tc, key := store.LogTimeColumn(t), cols[0]
	args := []any{from.UTC().UnixMilli(), to.UTC().UnixMilli()}
	where := fmt.Sprintf("%s >= ? AND %s < ?", tc, tc)
	if after.Key != nil {
		where += fmt.Sprintf(" AND (%s > ? OR (%s = ? AND %s > ?))", tc, tc, key)
		ms := after.At.UTC().UnixMilli()
		args = append(args, ms, ms, after.Key)
	}
	//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY %s, %s LIMIT ?;`, strings.Join(cols, ", "), t, where, tc, key)
	return queryLogRows(ctx, f.conn, t, q, append(args, limit)...)
}

func (f *ArchiveFile) Close() error { return f.conn.Close() }

// OpenExistingArchiveFile opens an archive file for a host command: it must
// exist and have exactly this binary's archive schema. It is never created
// or migrated (log archive plan S12).
func OpenExistingArchiveFile(ctx context.Context, path string) (store.LogArchiveFile, error) {
	conn, err := dbpkg.OpenExistingArchive(ctx, path)
	if err != nil {
		return nil, err
	}
	return &ArchiveFile{conn: conn}, nil
}

// logRowsByKey reads the rows with keys, in the order of keys.
func logRowsByKey(ctx context.Context, q dbpkg.Querier, t store.LogTable, keys []any) ([]store.LogRow, error) {
	if err := knownLog(t); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, nil
	}
	cols := store.LogColumns(t)
	//nolint:gosec // G201 -- table and column names come from store.LogTables and store.LogColumns, checked by knownLog; values are bound.
	query := fmt.Sprintf(`SELECT %s FROM %s WHERE %s IN (%s);`, strings.Join(cols, ", "), t, cols[0], placeholders(len(keys)))
	rows, err := queryLogRows(ctx, q, t, query, keys...)
	if err != nil {
		return nil, err
	}
	byKey := make(map[any]store.LogRow, len(rows))
	for _, r := range rows {
		byKey[r.Key] = r
	}
	out := make([]store.LogRow, 0, len(keys))
	for _, k := range keys {
		if r, ok := byKey[k]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func queryLogRows(ctx context.Context, q dbpkg.Querier, t store.LogTable, query string, args ...any) ([]store.LogRow, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s rows: %w", t, err)
	}
	defer rows.Close()
	cols := store.LogColumns(t)
	timeIdx := 0
	for i, c := range cols {
		if c == store.LogTimeColumn(t) {
			timeIdx = i
		}
	}
	var out []store.LogRow
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("read %s row: %w", t, err)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = append([]byte{}, b...) // the driver may reuse its buffer
			}
		}
		ms, _ := vals[timeIdx].(int64)
		out = append(out, store.LogRow{Key: vals[0], At: time.UnixMilli(ms).UTC(), Values: vals})
	}
	return out, rows.Err()
}

// knownLog refuses any table but the archived logs: their names, and their
// columns, are the only identifiers formatted into this file's SQL.
func knownLog(t store.LogTable) error {
	if !slices.Contains(store.LogTables, t) {
		return fmt.Errorf("not an archived log: %q", t)
	}
	return nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}
