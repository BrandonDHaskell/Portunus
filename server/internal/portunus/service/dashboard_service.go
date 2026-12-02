package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// DashboardService answers the admin dashboard's question, "is anything
// wrong right now?". It only reads.
type DashboardService struct {
	modules    store.ModuleAdminStore
	health     store.HeartbeatHealthReader
	events     store.AccessEventReader
	members    store.MemberAccessStore
	authFails  *DeviceAuthMonitor
	staleAfter time.Duration
	now        func() time.Time
}

// DashboardDeps are the DashboardService's stores. AuthFailures may be nil
// (no HMAC enforcement), in which case no module shows as signature failing.
type DashboardDeps struct {
	Modules      store.ModuleAdminStore
	Health       store.HeartbeatHealthReader
	Events       store.AccessEventReader
	Members      store.MemberAccessStore
	AuthFailures *DeviceAuthMonitor
}

// NewDashboardService returns a DashboardService that shows a module as
// stale once staleAfter has passed since its last contact.
func NewDashboardService(d DashboardDeps, staleAfter time.Duration) (*DashboardService, error) {
	if d.Modules == nil || d.Health == nil || d.Events == nil || d.Members == nil {
		return nil, errors.New("dashboard service: modules, health, events and members stores are required")
	}
	if staleAfter <= 0 {
		return nil, fmt.Errorf("dashboard service: stale threshold must be positive, got %v", staleAfter)
	}
	return &DashboardService{
		modules: d.Modules, health: d.Health, events: d.Events, members: d.Members,
		authFails: d.AuthFailures, staleAfter: staleAfter, now: time.Now,
	}, nil
}

// SetClock replaces the clock used to judge staleness. For tests.
func (s *DashboardService) SetClock(now func() time.Time) { s.now = now }

// StaleAfter is the configured stale threshold.
func (s *DashboardService) StaleAfter() time.Duration { return s.staleAfter }

var moduleStateOrder = []types.ModuleState{
	types.ModuleStateSignatureFailing, types.ModuleStateStale, types.ModuleStateFault,
	types.ModuleStateNeverSeen, types.ModuleStateOK,
}

// ModuleHealth returns every commissioned, non-revoked module, most urgent
// state first, then by module ID.
func (s *DashboardService) ModuleHealth(ctx context.Context) ([]types.ModuleHealth, error) {
	recs, err := s.modules.ListModules(ctx)
	if err != nil {
		return nil, fmt.Errorf("list modules: %w", err)
	}
	latest, err := s.health.LatestHealth(ctx)
	if err != nil {
		return nil, fmt.Errorf("latest module health: %w", err)
	}
	now := s.now()

	var out []types.ModuleHealth
	for _, m := range recs {
		if m.CommissionedAt == nil || m.RevokedAt != nil {
			continue
		}
		row := types.ModuleHealth{
			ModuleID:    m.ModuleID,
			ModuleType:  string(m.ModuleType),
			DisplayName: m.DisplayName,
			DoorID:      m.DoorID,
			Location:    m.Location,
			LastSeenAt:  m.LastSeenAt,
		}
		if h, ok := latest[m.ModuleID]; ok {
			at := h.ReceivedAt
			row.HealthAt = &at
			row.ReaderOK, row.StrikeOK, row.DoorClosed, row.DroppedEvents = h.ReaderOK, h.StrikeOK, h.DoorClosed, h.DroppedEvents
		}
		var failure *DeviceAuthFailure
		if s.authFails != nil {
			if f, ok := s.authFails.ForModule(m.ModuleID); ok {
				failure = &f
			}
		}
		row.State = s.moduleState(row, failure, now)
		if row.State == types.ModuleStateSignatureFailing {
			row.SignatureFailures = failure.Count
		}
		out = append(out, row)
	}
	slices.SortStableFunc(out, func(a, b types.ModuleHealth) int {
		if d := slices.Index(moduleStateOrder, a.State) - slices.Index(moduleStateOrder, b.State); d != 0 {
			return d
		}
		return cmp.Compare(a.ModuleID, b.ModuleID)
	})
	return out, nil
}

// moduleState judges one module. A signature failure counts only when it is
// newer than the module's last verified contact: a request that fails
// verification never updates last-seen, so a later last-seen means the
// module has since been heard from correctly.
func (s *DashboardService) moduleState(m types.ModuleHealth, failure *DeviceAuthFailure, now time.Time) types.ModuleState {
	if failure != nil && (m.LastSeenAt == nil || failure.LastAt.After(*m.LastSeenAt)) {
		return types.ModuleStateSignatureFailing
	}
	if m.LastSeenAt == nil {
		return types.ModuleStateNeverSeen
	}
	if now.Sub(*m.LastSeenAt) > s.staleAfter {
		return types.ModuleStateStale
	}
	if isFalse(m.ReaderOK) || isFalse(m.StrikeOK) {
		return types.ModuleStateFault
	}
	return types.ModuleStateOK
}

func isFalse(b *bool) bool { return b != nil && !*b }

// PendingCount is the number of captured members waiting for approval.
func (s *DashboardService) PendingCount(ctx context.Context) (int, error) {
	recs, err := s.members.ListPendingAuthorizations(ctx)
	if err != nil {
		return 0, fmt.Errorf("list pending: %w", err)
	}
	return len(recs), nil
}

// DenialsWithin counts denied door decisions recorded in the last d.
func (s *DashboardService) DenialsWithin(ctx context.Context, d time.Duration) (int, error) {
	denied := false
	return s.events.CountEvents(ctx, store.AccessEventFilter{Granted: &denied, Since: s.now().Add(-d)})
}

// RecentDenials returns the latest denied door decisions, newest first.
func (s *DashboardService) RecentDenials(ctx context.Context, limit int) ([]types.AccessEvent, error) {
	denied := false
	recs, err := s.events.ListEvents(ctx, store.AccessEventFilter{Granted: &denied, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]types.AccessEvent, 0, len(recs))
	for _, r := range recs {
		out = append(out, types.AccessEvent{
			ID: r.ID, ModuleID: r.ModuleID, DoorID: r.DoorID,
			ReceivedAt: r.ReceivedAt, Granted: r.Granted, Reason: r.Reason,
		})
	}
	return out, nil
}
