package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// Setting keys and defaults.
const (
	SettingNightlyStartTime = "nightly_start_time"
	DefaultNightlyStartTime = "02:00"
	settingsResourceType    = "setting"
)

// ErrStartTimeFormat refuses a start time that is not HH:MM in 24-hour UTC.
var ErrStartTimeFormat = errors.New("start time must be HH:MM, 24-hour, UTC (for example 02:00)")

// SettingsService reads and changes console settings. Every change is
// audited with its old and new value, in the same write.
type SettingsService struct {
	store store.SettingsStore
	audit store.AuditStore
	// onStartTime is told about a new nightly start time once it is stored,
	// so the runner reschedules without a restart.
	onStartTime func()
}

func NewSettingsService(st store.SettingsStore, audit store.AuditStore) *SettingsService {
	return &SettingsService{store: st, audit: audit}
}

// OnStartTimeChange registers f to run after the nightly start time changes.
func (s *SettingsService) OnStartTimeChange(f func()) { s.onStartTime = f }

// NightlyStartTime returns the nightly jobs' start time, HH:MM UTC.
func (s *SettingsService) NightlyStartTime(ctx context.Context) (string, error) {
	st, err := s.store.GetSetting(ctx, SettingNightlyStartTime)
	if errors.Is(err, store.ErrNotFound) {
		return DefaultNightlyStartTime, nil
	}
	if err != nil {
		return "", err
	}
	if _, _, ok := ParseStartTime(st.Value); !ok {
		// A stored value this build cannot read: run at the default rather
		// than never.
		return DefaultNightlyStartTime, nil
	}
	return st.Value, nil
}

// SetNightlyStartTime changes the start time and reschedules the runner.
func (s *SettingsService) SetNightlyStartTime(ctx context.Context, actorUUID, value string) error {
	h, m, ok := ParseStartTime(value)
	var previous string
	err := audited(ctx, s.audit, func(ctx context.Context) error {
		if !ok {
			return ErrStartTimeFormat
		}
		prev, err := s.store.PutSetting(ctx, SettingNightlyStartTime, fmt.Sprintf("%02d:%02d", h, m), actorUUID)
		if err != nil {
			return err
		}
		previous = DefaultNightlyStartTime
		if prev != nil {
			previous = prev.Value
		}
		return nil
	}, func(err error) []store.AuditEntry {
		d := map[string]any{"key": SettingNightlyStartTime, "value": value}
		result, reason := resultOf(err, auditReason{ErrStartTimeFormat, "invalid_value"})
		if reason != "" {
			d["reason"] = reason
		} else {
			d["value"], d["previous"] = fmt.Sprintf("%02d:%02d", h, m), previous
		}
		return []store.AuditEntry{{
			ActorUUID:    actorUUID,
			Action:       ActionSettingsUpdate,
			ResourceType: settingsResourceType,
			ResourceID:   SettingNightlyStartTime,
			Result:       result,
			Details:      auditDetails(d),
		}}
	})
	if err != nil {
		return err
	}
	if s.onStartTime != nil {
		s.onStartTime()
	}
	return nil
}

// ParseStartTime reads "HH:MM" (00:00 to 23:59).
func ParseStartTime(v string) (hour, minute int, ok bool) {
	if len(v) != 5 || v[2] != ':' {
		return 0, 0, false
	}
	var h, m int
	if _, err := fmt.Sscanf(v, "%2d:%2d", &h, &m); err != nil {
		return 0, 0, false
	}
	for _, c := range v[:2] + v[3:] {
		if c < '0' || c > '9' {
			return 0, 0, false
		}
	}
	if h > 23 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}
