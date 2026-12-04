package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ErrWorkerClosed is returned by Do once Close has been called.
var ErrWorkerClosed = errors.New("db worker is closed")

type TxFn func(ctx context.Context, tx *sql.Tx) error

type job struct {
	ctx context.Context
	fn  TxFn
	ch  chan error
}

// Worker serializes all writes through one goroutine so SQLite never sees two
// concurrent writers ("database is locked").
type Worker struct {
	db        *sql.DB
	jobs      chan job
	quit      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func NewWorker(db *sql.DB) *Worker {
	w := &Worker{
		db:   db,
		jobs: make(chan job, 256),
		quit: make(chan struct{}),
		done: make(chan struct{}),
	}
	go w.loop()
	return w
}

// Close stops accepting writes, runs the jobs already queued, and waits for
// the worker to exit. It is safe to call more than once. The jobs channel is
// never closed, so a Do racing Close gets ErrWorkerClosed instead of a panic.
func (w *Worker) Close() {
	w.closeOnce.Do(func() { close(w.quit) })
	<-w.done
}

// Do runs fn in a write transaction on the worker goroutine and commits it
// when fn returns nil.
//
// Called with a ctx that fn itself received, Do runs inside that same
// transaction under a savepoint instead of queueing (which would deadlock the
// single worker). That is how a service makes a change and its audit entry
// one atomic write: the outer fn calls ordinary store methods, and their
// writes join the outer transaction. An error from the nested fn rolls back
// only its own savepoint; the outer fn decides whether to fail the whole
// transaction.
func (w *Worker) Do(ctx context.Context, fn TxFn) error {
	if tx := txFrom(ctx); tx != nil {
		return nested(ctx, tx, fn)
	}
	select {
	case <-w.quit:
		return ErrWorkerClosed
	default:
	}

	ch := make(chan error, 1)
	j := job{ctx: ctx, fn: fn, ch: ch}

	// Enqueue — bail out if the caller's context expires while the buffer is
	// full, or if the worker shuts down.
	select {
	case w.jobs <- j:
	case <-ctx.Done():
		return ctx.Err()
	case <-w.quit:
		return ErrWorkerClosed
	}

	// Wait for the result — bail out if the caller's context expires while the
	// job is queued or executing. The worker still completes the transaction;
	// the result lands in the buffered ch and is discarded.
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-w.done:
		// The worker exited. The job either ran before it did (result is
		// waiting) or was enqueued too late and never will.
		select {
		case err := <-ch:
			return err
		default:
			return ErrWorkerClosed
		}
	}
}

func (w *Worker) loop() {
	defer close(w.done)
	for {
		select {
		case j := <-w.jobs:
			w.run(j)
		case <-w.quit:
			// Drain what was queued before Close, then exit.
			for {
				select {
				case j := <-w.jobs:
					w.run(j)
				default:
					return
				}
			}
		}
	}
}

// busyRetries is how many more times run tries a transaction that SQLite
// refused as busy or locked (another process, such as the host reset tool,
// holding the write lock past busy_timeout) before failing it.
const busyRetries = 3

// busyBackoff is the pause before the first retry; it doubles each time.
var busyBackoff = 50 * time.Millisecond

func (w *Worker) run(j job) {
	var err error
	backoff := busyBackoff
	for attempt := 0; ; attempt++ {
		err = w.attempt(j)
		if err == nil || attempt == busyRetries || !isBusy(err) || j.ctx.Err() != nil {
			break
		}
		time.Sleep(backoff)
		backoff *= 2
	}
	j.ch <- err
}

// attempt runs one try of j's transaction. fn may run more than once, so it
// must not keep effects outside the transaction from an attempt that failed.
func (w *Worker) attempt(j job) error {
	tx, err := w.db.BeginTx(j.ctx, nil)
	if err != nil {
		return err
	}
	if err := j.fn(withTx(j.ctx, tx), tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// isBusy reports whether err is SQLite refusing the write for a lock held
// elsewhere, which a later try can succeed past.
func isBusy(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff {
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
		return true
	}
	return false
}

type txKey struct{}

func withTx(ctx context.Context, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, txKey{}, tx)
}

func txFrom(ctx context.Context) *sql.Tx {
	tx, _ := ctx.Value(txKey{}).(*sql.Tx)
	return tx
}

var savepointSeq atomic.Uint64

func nested(ctx context.Context, tx *sql.Tx, fn TxFn) error {
	name := fmt.Sprintf("sp%d", savepointSeq.Add(1))
	if _, err := tx.ExecContext(ctx, "SAVEPOINT "+name); err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		_, rbErr := tx.ExecContext(ctx, "ROLLBACK TO "+name)
		if rbErr == nil {
			_, rbErr = tx.ExecContext(ctx, "RELEASE "+name)
		}
		return errors.Join(err, rbErr)
	}
	_, err := tx.ExecContext(ctx, "RELEASE "+name)
	return err
}

// Querier is what a store reads through: the pool, or the write transaction
// the call is running inside.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Reader returns the transaction ctx runs inside, or pool when there is none.
// Store reads go through it so a read inside a write transaction sees that
// transaction's own changes and does not wait on the pool's only connection,
// which the transaction holds.
func Reader(ctx context.Context, pool *sql.DB) Querier {
	if tx := txFrom(ctx); tx != nil {
		return tx
	}
	return pool
}
