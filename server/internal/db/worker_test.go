package db_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

func memDB(t *testing.T) *sql.DB {
	t.Helper()
	safe := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	conn, err := sql.Open("sqlite", fmt.Sprintf("file:db_%s?mode=memory&cache=shared&_pragma=foreign_keys(1)", safe))
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.Exec(`CREATE TABLE counter (n INTEGER NOT NULL); INSERT INTO counter VALUES (0);`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func readCounter(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(`SELECT n FROM counter`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Concurrent read-modify-write transactions must not lose updates or fail
// with "database is locked": the worker runs them one at a time.
func TestWorker_SerializesConcurrentWrites(t *testing.T) {
	conn := memDB(t)
	w := db.NewWorker(conn)
	defer w.Close()

	const n = 100
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
				var v int
				if err := tx.QueryRowContext(ctx, `SELECT n FROM counter`).Scan(&v); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, `UPDATE counter SET n = ?`, v+1)
				return err
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
	}
	if got := readCounter(t, conn); got != n {
		t.Fatalf("counter = %d, want %d (lost updates)", got, n)
	}
}

func TestWorker_ErrorRollsBack(t *testing.T) {
	conn := memDB(t)
	w := db.NewWorker(conn)
	defer w.Close()

	boom := errors.New("boom")
	err := w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE counter SET n = 99`); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Do = %v, want the callback error", err)
	}
	if got := readCounter(t, conn); got != 0 {
		t.Fatalf("counter = %d after a failed transaction, want 0 (not rolled back)", got)
	}
}

func TestWorker_CancelledContext(t *testing.T) {
	conn := memDB(t)
	w := db.NewWorker(conn)
	defer w.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ran := false
	err := w.Do(ctx, func(context.Context, *sql.Tx) error { ran = true; return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Do = %v, want context.Canceled", err)
	}
	_ = ran // the job may or may not run; the caller must not wait for it
}

// A write arriving after shutdown must fail cleanly, not crash the server.
func TestWorker_DoAfterClose(t *testing.T) {
	conn := memDB(t)
	w := db.NewWorker(conn)
	w.Close()

	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("Do after Close panicked: %v", r)
			}
		}()
		err = w.Do(context.Background(), func(context.Context, *sql.Tx) error { return nil })
	}()
	if !errors.Is(err, db.ErrWorkerClosed) {
		t.Fatalf("Do after Close = %v, want ErrWorkerClosed", err)
	}
	w.Close() // a second Close must not panic either
}

// Jobs already queued when Close is called still run.
func TestWorker_CloseDrainsQueuedJobs(t *testing.T) {
	conn := memDB(t)
	w := db.NewWorker(conn)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE counter SET n = n + 1`)
				return err
			})
		}()
	}
	wg.Wait()
	w.Close()
	if got := readCounter(t, conn); got != 20 {
		t.Fatalf("counter = %d, want 20", got)
	}
}

// A Do made with the ctx an outer Do gave its fn runs inside that same
// transaction instead of queueing behind it (which would deadlock the one
// worker). A nested failure undoes only its own writes, and the whole
// transaction still commits or rolls back as one.
func TestWorker_NestedDoJoinsTheTransaction(t *testing.T) {
	conn := memDB(t)
	w := db.NewWorker(conn)
	defer w.Close()
	add := func(n int) db.TxFn {
		return func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE counter SET n = n + ?`, n)
			return err
		}
	}
	errNested := errors.New("nested refused")

	err := w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := w.Do(ctx, add(1)); err != nil {
			return err
		}
		failed := w.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if err := add(100)(ctx, tx); err != nil {
				return err
			}
			return errNested
		})
		if !errors.Is(failed, errNested) {
			t.Errorf("nested failure = %v, want errNested", failed)
		}
		// Reads through Reader see this transaction's own writes.
		var v int
		if err := db.Reader(ctx, conn).QueryRowContext(ctx, `SELECT n FROM counter`).Scan(&v); err != nil {
			return err
		}
		if v != 1 {
			t.Errorf("read inside the transaction = %d, want 1", v)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := readCounter(t, conn); got != 1 {
		t.Fatalf("counter = %d, want 1 (nested failure undone, the rest kept)", got)
	}

	errOuter := errors.New("outer refused")
	err = w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		if err := w.Do(ctx, add(5)); err != nil {
			return err
		}
		return errOuter
	})
	if !errors.Is(err, errOuter) || readCounter(t, conn) != 1 {
		t.Fatalf("outer failure: err %v, counter %d; want errOuter and 1", err, readCounter(t, conn))
	}
}

// A write refused because another process holds the database's write lock is
// tried again, so a short lock (the host reset tool, a backup) does not fail
// a console change.
func TestWorker_RetriesWhileBusy(t *testing.T) {
	path := t.TempDir() + "/busy.db"
	open := func() *sql.DB {
		c, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		c.SetMaxOpenConns(1)
		t.Cleanup(func() { c.Close() })
		return c
	}
	conn, other := open(), open()
	if _, err := conn.Exec(`CREATE TABLE counter (n INTEGER NOT NULL); INSERT INTO counter VALUES (0);`); err != nil {
		t.Fatal(err)
	}
	holder, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(`UPDATE counter SET n = 10`); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = holder.Commit()
	}()

	w := db.NewWorker(conn)
	defer w.Close()
	err = w.Do(context.Background(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE counter SET n = n + 1`)
		return err
	})
	if err != nil {
		t.Fatalf("Do while another connection held the lock: %v", err)
	}
	if got := readCounter(t, conn); got != 11 {
		t.Fatalf("counter = %d, want 11", got)
	}
}
