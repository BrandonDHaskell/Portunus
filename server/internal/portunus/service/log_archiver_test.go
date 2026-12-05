package service_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

type archiveFixture struct {
	conn  *sql.DB
	src   *sqlitestore.LogArchiveStore
	audit *sqlitestore.AuditStore
	dir   string
	now   time.Time
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	mustExecSvc(t, conn, `INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES ('front', 'Front', 0, 0)`)
	mustExecSvc(t, conn, `INSERT INTO modules(module_id, door_id, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES ('ac-000000000001', 'front', 1, 1, 0, 0)`)
	return &archiveFixture{conn: conn, src: sqlitestore.NewLogArchiveStore(conn, w), audit: sqlitestore.NewAuditStore(conn, w),
		dir: t.TempDir(), now: time.Date(2026, 6, 1, 2, 0, 0, 0, time.UTC)}
}

func mustExecSvc(t *testing.T, conn *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// addEvents inserts n door events at the given time, one millisecond apart.
func (f *archiveFixture) addEvents(t *testing.T, n int, at time.Time) {
	t.Helper()
	for i := 0; i < n; i++ {
		ms := at.UnixMilli() + int64(i)
		mustExecSvc(t, f.conn, `INSERT INTO access_events(module_id, door_id, received_at_ms, door_closed, credential_hash,
			decision_granted, decision_reason, decided_at_ms) VALUES ('ac-000000000001', 'front', ?, 1, randomblob(32), 1, 'credential_allowed', ?)`, ms, ms)
	}
}

func (f *archiveFixture) archiver(open func(ctx context.Context, year int) (store.LogArchiveFile, error)) *service.LogArchiver {
	if open == nil {
		open = func(ctx context.Context, year int) (store.LogArchiveFile, error) {
			return sqlitestore.OpenArchiveFile(ctx, f.dir, year)
		}
	}
	a := service.NewLogArchiver(f.src, open, f.audit, service.LogArchiveConfig{AccessLogAfterDays: 90, AuditLogAfterDays: 90},
		log.New(io.Discard, "", 0))
	service.SetLogArchiverClock(a, func() time.Time { return f.now }, 0)
	return a
}

func (f *archiveFixture) count(t *testing.T, conn *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *archiveFixture) archiveConn(t *testing.T, year int) *sql.DB {
	t.Helper()
	conn, err := db.OpenArchive(context.Background(), f.dir, year)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func (f *archiveFixture) lastArchiveEntry(t *testing.T) store.AuditEntry {
	t.Helper()
	es, err := f.audit.ListAuditEntries(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.Action == service.ActionLogArchive {
			return e
		}
	}
	t.Fatal("no log.archive entry")
	return store.AuditEntry{}
}

// Every row past the threshold moves exactly once, in batches, and nothing
// newer moves; a second run has nothing to do.
func TestLogArchiver_MovesEachRowOnce(t *testing.T) {
	f := newArchiveFixture(t)
	f.addEvents(t, 1203, f.now.AddDate(0, 0, -200))
	f.addEvents(t, 5, f.now.AddDate(0, 0, -10))
	a := f.archiver(nil)
	if err := a.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, f.conn, "access_events"); n != 5 {
		t.Fatalf("%d events left in the main database, want 5", n)
	}
	if n := f.count(t, f.archiveConn(t, 2025), "access_events"); n != 1203 {
		t.Fatalf("%d events in the 2025 archive, want 1203", n)
	}
	e := f.lastArchiveEntry(t)
	if e.Result != "success" || e.ActorType != store.ActorTypeSystem {
		t.Fatalf("entry = %+v", e)
	}
	if err := a.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, f.archiveConn(t, 2025), "access_events"); n != 1203 {
		t.Fatalf("second run changed the archive: %d rows", n)
	}
}

// failingRemove is the main database with a crash after the copy: the
// first removal fails.
type failingRemove struct {
	store.LogArchiveSource
	fail bool
}

func (s *failingRemove) RemoveLogRows(ctx context.Context, t store.LogTable, rows []store.LogRow) error {
	if s.fail {
		s.fail = false
		return errors.New("crash between copy and remove")
	}
	return s.LogArchiveSource.RemoveLogRows(ctx, t, rows)
}

// A crash between copying and removing leaves the rows in both files; the
// next run finishes the move with no loss and no duplicate.
func TestLogArchiver_CrashBetweenCopyAndRemove(t *testing.T) {
	f := newArchiveFixture(t)
	f.addEvents(t, 30, f.now.AddDate(0, 0, -200))
	src := &failingRemove{LogArchiveSource: f.src, fail: true}
	open := func(ctx context.Context, year int) (store.LogArchiveFile, error) {
		return sqlitestore.OpenArchiveFile(ctx, f.dir, year)
	}
	a := service.NewLogArchiver(src, open, f.audit, service.LogArchiveConfig{AccessLogAfterDays: 90}, log.New(io.Discard, "", 0))
	service.SetLogArchiverClock(a, func() time.Time { return f.now }, 0)
	if err := a.Run(context.Background()); err == nil {
		t.Fatal("run with a failed removal reported success")
	}
	if f.count(t, f.conn, "access_events") != 30 || f.count(t, f.archiveConn(t, 2025), "access_events") != 30 {
		t.Fatal("after the crash the rows should be in both files")
	}
	if e := f.lastArchiveEntry(t); e.Result != "failure" {
		t.Fatalf("failed run entry = %+v", e)
	}
	if err := a.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.count(t, f.conn, "access_events") != 0 || f.count(t, f.archiveConn(t, 2025), "access_events") != 30 {
		t.Fatal("the next run did not finish the move exactly once")
	}
}

// tamperedFile is an archive file whose read-back differs from what was
// written.
type tamperedFile struct{ store.LogArchiveFile }

func (f tamperedFile) LogRows(ctx context.Context, t store.LogTable, keys []any) ([]store.LogRow, error) {
	rows, err := f.LogArchiveFile.LogRows(ctx, t, keys)
	if len(rows) > 0 {
		rows[0].Values[8] = "tampered"
	}
	return rows, err
}

// A copy that does not verify removes nothing.
func TestLogArchiver_VerifyMismatchRemovesNothing(t *testing.T) {
	f := newArchiveFixture(t)
	f.addEvents(t, 10, f.now.AddDate(0, 0, -200))
	a := f.archiver(func(ctx context.Context, year int) (store.LogArchiveFile, error) {
		file, err := sqlitestore.OpenArchiveFile(ctx, f.dir, year)
		return tamperedFile{file}, err
	})
	if err := a.Run(context.Background()); err == nil {
		t.Fatal("a mismatch reported success")
	}
	if n := f.count(t, f.conn, "access_events"); n != 10 {
		t.Fatalf("%d rows left after a mismatch, want all 10", n)
	}
}

// A batch spanning New Year goes to both years' files, by each row's time.
func TestLogArchiver_NewYearSplit(t *testing.T) {
	f := newArchiveFixture(t)
	f.addEvents(t, 3, time.Date(2025, 12, 31, 23, 59, 59, 998_000_000, time.UTC))
	if err := f.archiver(nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a, b := f.count(t, f.archiveConn(t, 2025), "access_events"), f.count(t, f.archiveConn(t, 2026), "access_events"); a != 2 || b != 1 {
		t.Fatalf("2025 has %d, 2026 has %d; want 2 and 1", a, b)
	}
}

// An archive file whose schema this server does not know stops the run and
// leaves the rows in the main database.
func TestLogArchiver_UnknownArchiveSchema(t *testing.T) {
	f := newArchiveFixture(t)
	f.addEvents(t, 5, f.now.AddDate(0, 0, -200))
	conn := f.archiveConn(t, 2025)
	mustExecSvc(t, conn, `INSERT INTO schema_migrations(version, applied_at_ms) VALUES (99, 0)`)
	conn.Close()
	if err := f.archiver(nil).Run(context.Background()); !errors.Is(err, db.ErrSchemaUnknown) {
		t.Fatalf("Run = %v, want ErrSchemaUnknown", err)
	}
	if n := f.count(t, f.conn, "access_events"); n != 5 {
		t.Fatalf("%d rows left, want 5", n)
	}
}

// limitCtx reaches its deadline when expire is called, so a test can put
// the run's time limit exactly between two batches.
type limitCtx struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newLimitCtx() *limitCtx {
	return &limitCtx{Context: context.Background(), done: make(chan struct{})}
}
func (c *limitCtx) Done() <-chan struct{} { return c.done }
func (c *limitCtx) expire()               { c.once.Do(func() { close(c.done) }) }
func (c *limitCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// expireAfterRemove reaches the time limit right after the first batch is
// removed.
type expireAfterRemove struct {
	store.LogArchiveSource
	ctx *limitCtx
}

func (s expireAfterRemove) RemoveLogRows(ctx context.Context, t store.LogTable, rows []store.LogRow) error {
	err := s.LogArchiveSource.RemoveLogRows(ctx, t, rows)
	s.ctx.expire()
	return err
}

// A run cut off at its time limit stops between batches, keeps what it
// moved, and records itself as incomplete.
func TestLogArchiver_TimeLimit(t *testing.T) {
	f := newArchiveFixture(t)
	f.addEvents(t, 1500, f.now.AddDate(0, 0, -200))
	ctx := newLimitCtx()
	open := func(ctx context.Context, year int) (store.LogArchiveFile, error) {
		return sqlitestore.OpenArchiveFile(ctx, f.dir, year)
	}
	a := service.NewLogArchiver(expireAfterRemove{f.src, ctx}, open, f.audit, service.LogArchiveConfig{AccessLogAfterDays: 90}, log.New(io.Discard, "", 0))
	service.SetLogArchiverClock(a, func() time.Time { return f.now }, 0)
	if err := a.Run(ctx); err != nil {
		t.Fatalf("Run at its time limit = %v, want nil (reported as incomplete)", err)
	}
	if left := f.count(t, f.conn, "access_events"); left != 1000 {
		t.Fatalf("%d rows left: want the first batch of 500 moved and the rest waiting", left)
	}
	if e := f.lastArchiveEntry(t); e.Result != "success" || !strings.Contains(e.Details, `"incomplete":true`) {
		t.Fatalf("entry = %+v", e)
	}
}

// Audit entries, keyed by text ids, archive the same way.
func TestLogArchiver_AuditLog(t *testing.T) {
	f := newArchiveFixture(t)
	for i := 0; i < 7; i++ {
		mustExecSvc(t, f.conn, `INSERT INTO audit_log(id, occurred_at_ms, actor_type, action, details, result) VALUES (?, ?, 'system', 'x', '{}', 'success')`,
			fmt.Sprintf("old-%d", i), f.now.AddDate(0, 0, -100).UnixMilli()+int64(i))
	}
	if err := f.archiver(nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE id LIKE 'old-%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d old audit entries left, err %v", left, err)
	}
	if n := f.count(t, f.archiveConn(t, 2026), "audit_log"); n != 7 {
		t.Fatalf("%d audit entries archived, want 7", n)
	}
}
