package store

import (
	"context"
	"errors"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ErrNotFound is returned by any store method that looks up a single record and finds none.
var ErrNotFound = errors.New("record not found")

// Module and door lifecycle errors. Modules and doors are permanent: a
// commissioned module keeps its door, a revoke or retire cannot be undone,
// and an ID is never reused.
var (
	ErrModuleAlreadyCommissioned = errors.New("module is already commissioned")
	ErrModuleRevoked             = errors.New("module is revoked")
	ErrDoorIDTaken               = errors.New("door ID is already in use")
	ErrDoorRetired               = errors.New("door is retired")
	ErrDoorHasActiveModules      = errors.New("door still has active modules")
)

type HeartbeatRecord struct {
	ReceivedAt time.Time
	Request    types.HeartbeatRequest
}

type HeartbeatStore interface {
	UpsertHeartbeat(ctx context.Context, moduleID string, rec HeartbeatRecord) error
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}
