package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	dbpkg "github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

type SettingsStore struct {
	db     *sql.DB
	writer *dbpkg.Worker
}

func NewSettingsStore(db *sql.DB, writer *dbpkg.Worker) *SettingsStore {
	return &SettingsStore{db: db, writer: writer}
}

func (s *SettingsStore) GetSetting(ctx context.Context, key string) (*store.Setting, error) {
	var (
		st    store.Setting
		ms    int64
		byUID sql.NullString
	)
	err := dbpkg.Reader(ctx, s.db).QueryRowContext(ctx,
		`SELECT key, value, updated_at_ms, updated_by_uuid FROM settings WHERE key = ?;`, key).
		Scan(&st.Key, &st.Value, &ms, &byUID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("GetSetting: %w", err)
	}
	st.UpdatedAt = time.UnixMilli(ms).UTC()
	st.UpdatedByUUID = byUID.String
	return &st, nil
}

func (s *SettingsStore) PutSetting(ctx context.Context, key, value, updatedByUUID string) (*store.Setting, error) {
	var prev *store.Setting
	err := s.writer.Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		p, err := s.GetSetting(ctx, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			prev = nil
		case err != nil:
			return err
		default:
			prev = p
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO settings(key, value, updated_at_ms, updated_by_uuid) VALUES (?, ?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at_ms = excluded.updated_at_ms,
  updated_by_uuid = excluded.updated_by_uuid;`,
			key, value, time.Now().UTC().UnixMilli(), nullIfEmpty(updatedByUUID))
		if err != nil {
			return fmt.Errorf("PutSetting: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return prev, nil
}
