//go:build unix

package db

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrLocked means another process holds the database's lock: the server is
// running, or a host command is.
var ErrLocked = errors.New("the database is in use by a running server or another host command")

// LockPath is the lock file for the database at dbPath.
func LockPath(dbPath string) string { return dbPath + ".lock" }

// Lock takes an exclusive lock on the database's lock file, without waiting.
// The server holds it for as long as it runs; host commands that write
// (archive restore, admin reset-password, admin compact) take it too, so the
// two never run at once (log archive plan S16). SQLite alone cannot tell
// reliably whether another process has the file open. release drops it.
func Lock(dbPath string) (release func(), err error) {
	f, err := os.OpenFile(LockPath(dbPath), os.O_CREATE|os.O_RDWR, 0o640) //nolint:gosec // G302/G304: beside the database, like it
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("lock %s: %w", LockPath(dbPath), err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
