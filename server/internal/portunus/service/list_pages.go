package service

import (
	"context"
	"fmt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const maxListLimit = 200

// pageLimit clamps a requested page size to 1..200, 50 by default.
func pageLimit(n int) int {
	switch {
	case n <= 0:
		return 50
	case n > maxListLimit:
		return maxListLimit
	}
	return n
}

// trimPage cuts rows, fetched with limit+1, to one page and returns the
// cursor for the next page, or nil when this is the last one.
func trimPage[T any](rows []T, limit int, cursorOf func(T) store.ListCursor) ([]T, *store.ListCursor) {
	if len(rows) <= limit {
		return rows, nil
	}
	rows = rows[:limit]
	c := cursorOf(rows[limit-1])
	return rows, &c
}

// ListCredentialsPage returns one page of credentials matching f, newest first, and
// the cursor for the next page (nil on the last).
func (s *CredentialService) ListCredentialsPage(ctx context.Context, f store.CredentialListFilter) ([]store.CredentialRecord, *store.ListCursor, error) {
	limit := pageLimit(f.Limit)
	f.Limit = limit + 1
	recs, err := s.credentialStore.ListCredentialsPage(ctx, f)
	if err != nil {
		return nil, nil, fmt.Errorf("list credentials: %w", err)
	}
	page, next := trimPage(recs, limit, func(r store.CredentialRecord) store.ListCursor {
		return store.ListCursor{CreatedAtMS: r.CreatedAt.UnixMilli(), ID: r.CredentialID}
	})
	return page, next, nil
}

// ListModulesPage returns one page of modules matching f, newest first.
func (s *AdminService) ListModulesPage(ctx context.Context, f store.ModuleListFilter) ([]types.ModuleInfo, *store.ListCursor, error) {
	limit := pageLimit(f.Limit)
	f.Limit = limit + 1
	recs, err := s.moduleStore.ListModulesPage(ctx, f)
	if err != nil {
		return nil, nil, fmt.Errorf("list modules: %w", err)
	}
	page, next := trimPage(recs, limit, func(r store.ModuleRecord) store.ListCursor {
		return store.ListCursor{CreatedAtMS: r.CreatedAt.UnixMilli(), ID: r.ModuleID}
	})
	infos := make([]types.ModuleInfo, len(page))
	for i := range page {
		infos[i] = *moduleRecordToInfo(&page[i])
	}
	return infos, next, nil
}

// ListDoorsPage returns one page of doors matching f, newest first.
func (s *AdminService) ListDoorsPage(ctx context.Context, f store.DoorListFilter) ([]types.DoorInfo, *store.ListCursor, error) {
	limit := pageLimit(f.Limit)
	f.Limit = limit + 1
	recs, err := s.moduleStore.ListDoorsPage(ctx, f)
	if err != nil {
		return nil, nil, fmt.Errorf("list doors: %w", err)
	}
	page, next := trimPage(recs, limit, func(r store.DoorRecord) store.ListCursor {
		return store.ListCursor{CreatedAtMS: r.CreatedAt.UnixMilli(), ID: r.DoorID}
	})
	infos := make([]types.DoorInfo, len(page))
	for i := range page {
		infos[i] = doorRecordToInfo(&page[i])
	}
	return infos, next, nil
}

// ListUsersPage returns one page of console accounts matching f, newest
// first.
func (s *AdminUserService) ListUsersPage(ctx context.Context, f store.AdminUserListFilter) ([]AdminUserInfo, *store.ListCursor, error) {
	limit := pageLimit(f.Limit)
	f.Limit = limit + 1
	recs, err := s.users.ListAdminUsersPage(ctx, f)
	if err != nil {
		return nil, nil, fmt.Errorf("list users: %w", err)
	}
	page, next := trimPage(recs, limit, func(r store.AdminUserRecord) store.ListCursor {
		return store.ListCursor{CreatedAtMS: r.CreatedAt.UnixMilli(), ID: r.UUID}
	})
	infos := make([]AdminUserInfo, len(page))
	for i := range page {
		infos[i] = adminUserRecordToInfo(&page[i])
	}
	return infos, next, nil
}
