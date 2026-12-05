package store

import (
	"context"
	"time"
)

// Setting is one console-editable setting.
type Setting struct {
	Key           string
	Value         string
	UpdatedAt     time.Time
	UpdatedByUUID string
}

// SettingsStore reads and writes the settings table. Settings are changed,
// never deleted.
type SettingsStore interface {
	// GetSetting returns ErrNotFound for a setting never changed: it has its
	// default.
	GetSetting(ctx context.Context, key string) (*Setting, error)
	// PutSetting stores value and returns the setting as it was before, nil
	// if it was never set.
	PutSetting(ctx context.Context, key, value, updatedByUUID string) (*Setting, error)
}
