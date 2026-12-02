package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const (
	defaultAccessLogLimit = 50
	maxAccessLogLimit     = 200
)

// AccessLogService reads recorded door decisions for the access log, the
// recent-activity panels and the dashboard. It only reads; who may read is
// the caller's check (access_log.list).
type AccessLogService struct {
	events  store.AccessEventReader
	doors   store.ModuleAdminStore
	members store.MemberLabelReader
}

// NewAccessLogService returns an AccessLogService; every store is required.
func NewAccessLogService(events store.AccessEventReader, doors store.ModuleAdminStore, members store.MemberLabelReader) (*AccessLogService, error) {
	if events == nil || doors == nil || members == nil {
		return nil, errors.New("access log service: events, doors and members stores are required")
	}
	return &AccessLogService{events: events, doors: doors, members: members}, nil
}

// List returns one page of entries matching q, newest first.
func (s *AccessLogService) List(ctx context.Context, q types.AccessLogQuery) (types.AccessLogPage, error) {
	limit := q.Limit
	switch {
	case limit <= 0:
		limit = defaultAccessLogLimit
	case limit > maxAccessLogLimit:
		limit = maxAccessLogLimit
	}
	// One row past the page says whether an older page exists, without a COUNT.
	recs, err := s.events.ListEvents(ctx, store.AccessEventFilter{
		Granted: q.Granted, Since: q.Since, Until: q.Until,
		DoorID: q.DoorID, ModuleID: q.ModuleID, MemberUUID: q.MemberUUID, Reason: q.Reason,
		Before: q.Before, Limit: limit + 1,
	})
	if err != nil {
		return types.AccessLogPage{}, fmt.Errorf("list access events: %w", err)
	}
	var page types.AccessLogPage
	if len(recs) > limit {
		recs = recs[:limit]
		page.NextBefore = recs[limit-1].ID
	}
	if len(recs) == 0 {
		return page, nil
	}

	doorNames, err := s.doorNames(ctx)
	if err != nil {
		return types.AccessLogPage{}, err
	}
	var uuids []string
	seen := map[string]bool{}
	for _, r := range recs {
		if r.MemberUUID != "" && !seen[r.MemberUUID] {
			seen[r.MemberUUID] = true
			uuids = append(uuids, r.MemberUUID)
		}
	}
	labels, err := s.members.MemberLabels(ctx, uuids)
	if err != nil {
		return types.AccessLogPage{}, fmt.Errorf("member labels: %w", err)
	}

	page.Entries = make([]types.AccessLogEntry, 0, len(recs))
	for _, r := range recs {
		page.Entries = append(page.Entries, types.AccessLogEntry{
			ID: r.ID, ReceivedAt: r.ReceivedAt,
			DoorID: r.DoorID, DoorName: doorNames[r.DoorID],
			ModuleID:   r.ModuleID,
			MemberUUID: r.MemberUUID, MemberLabel: labels[r.MemberUUID],
			Granted: r.Granted, Reason: r.Reason,
		})
	}
	return page, nil
}

func (s *AccessLogService) doorNames(ctx context.Context) (map[string]string, error) {
	doors, err := s.doors.ListDoors(ctx)
	if err != nil {
		return nil, fmt.Errorf("list doors: %w", err)
	}
	out := make(map[string]string, len(doors))
	for _, d := range doors {
		out[d.DoorID] = d.Name
	}
	return out, nil
}
