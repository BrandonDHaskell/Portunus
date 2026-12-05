package db_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/db"
)

// Only one holder at a time; released, the lock can be taken again.
func TestLock_Exclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "portunus.db")
	release, err := db.Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Lock(path); !errors.Is(err, db.ErrLocked) {
		t.Fatalf("second Lock = %v, want ErrLocked", err)
	}
	release()
	again, err := db.Lock(path)
	if err != nil {
		t.Fatalf("Lock after release: %v", err)
	}
	again()
}
