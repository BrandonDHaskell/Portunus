package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const maxSearchLen = 100

// UIList is the shared state of a filtered, paged list page.
type UIList struct {
	Filter    url.Values // the submitted filters, echoed into the form
	OlderURL  string     // the next (older) page; "" on the last
	NewestURL string     // back to the first page; "" on the first
	Error     string     // a malformed filter; the list is empty
	// Stale marks modules in service that have not been heard from within
	// the dashboard's stale threshold.
	Stale map[string]bool
}

// listParams reads the paging and search parameters every list shares:
// before (a (created_at_ms, id) cursor), limit and q. A malformed one is a
// *listQueryError.
func listParams(q url.Values) (cur *store.ListCursor, limit int, search string, err error) {
	lq, err := parseListQuery(q)
	if err != nil {
		return nil, 0, "", err
	}
	if lq.Before != nil {
		if lq.Before.Tie == "" {
			return nil, 0, "", badParam("before: invalid page cursor")
		}
		cur = &store.ListCursor{CreatedAtMS: lq.Before.Key, ID: lq.Before.Tie}
	}
	search = strings.TrimSpace(q.Get("q"))
	if len(search) > maxSearchLen {
		return nil, 0, "", badParam("q: at most %d characters", maxSearchLen)
	}
	return cur, lq.Limit, search, nil
}

// oneOf reads parameter name, which must be "" or one of allowed.
func oneOf(q url.Values, name string, allowed ...string) (string, error) {
	v := q.Get(name)
	if v == "" || slices.Contains(allowed, v) {
		return v, nil
	}
	return "", badParam("%s: must be one of %s", name, strings.Join(allowed, ", "))
}

// pageLinks fills in Older and Newest from the current request.
func (l *UIList) pageLinks(r *http.Request, next *store.ListCursor) {
	if next != nil {
		l.OlderURL = nextPageURL(r.URL, &pageCursor{Key: next.CreatedAtMS, Tie: next.ID})
	}
	if r.URL.Query().Has("before") {
		first := r.URL.Query()
		first.Del("before")
		l.NewestURL = r.URL.Path + "?" + first.Encode()
	}
}

// listError renders a list page with no rows and the filter error, as 400.
func listError(w http.ResponseWriter, page string, d *UIPageData, err error) {
	d.List.Error = err.Error()
	w.WriteHeader(http.StatusBadRequest)
	render.render(w, page, d)
}

// handleUIMembersList serves GET /admin/ui/members.
func (s *Server) handleUIMembersList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "members")
	q := r.URL.Query()
	d.List = &UIList{Filter: q}
	cur, limit, search, err := listParams(q)
	var status, prov string
	if err == nil {
		status, err = oneOf(q, "status", "active", "suspended", "expired", "archived")
	}
	if err == nil {
		prov, err = oneOf(q, "provisioning", "pending_authorization", "active", "incomplete")
	}
	if err != nil {
		listError(w, "members_list", d, err)
		return
	}
	recs, next, err := s.memberAccessService.ListMembersPage(r.Context(), store.MemberListFilter{
		Search: search, Status: store.MemberStatus(status), Provisioning: store.ProvisioningStatus(prov),
		Before: cur, Limit: limit,
	})
	if err != nil {
		s.logger.Printf("ui list members: %v", err)
		d.Flash, d.FlashType = "Failed to load members.", "error"
	} else {
		d.Members = memberRecsToInfos(recs)
		d.List.pageLinks(r, next)
	}
	render.render(w, "members_list", d)
}

// handleUIModulesList serves GET /admin/ui/modules.
func (s *Server) handleUIModulesList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "modules")
	q := r.URL.Query()
	// The old "Show revoked" link was ?all=1.
	if q.Get("all") == "1" && q.Get("state") == "" {
		q.Set("state", store.ModuleStateAll)
	}
	d.List = &UIList{Filter: q, Stale: map[string]bool{}}
	cur, limit, search, err := listParams(q)
	var state, typ string
	if err == nil {
		state, err = oneOf(q, "state", store.ModuleStateAll, store.ModuleStateDiscovered, store.ModuleStateCommissioned,
			store.ModuleStateStale, store.ModuleStateNeverSeen, store.ModuleStateRevoked)
	}
	if err == nil {
		typ, err = oneOf(q, "type", string(store.ModuleTypeACU), string(store.ModuleTypePEU))
	}
	if err != nil {
		listError(w, "modules_list", d, err)
		return
	}
	staleBefore := time.Now().UTC().Add(-s.staleAfter())
	mods, next, err := s.adminService.ListModulesPage(r.Context(), store.ModuleListFilter{
		Search: search, Type: store.ModuleType(typ), State: state, StaleBefore: staleBefore,
		Before: cur, Limit: limit,
	})
	if err != nil {
		s.logger.Printf("ui list modules: %v", err)
		d.Flash, d.FlashType = "Failed to load modules.", "error"
	} else {
		d.Modules = mods
		for _, m := range mods {
			if m.Status == types.ModuleStatusActive && m.LastSeenTime != nil && m.LastSeenTime.Before(staleBefore) {
				d.List.Stale[m.ModuleID] = true
			}
		}
		d.List.pageLinks(r, next)
	}
	render.render(w, "modules_list", d)
}

// staleAfter is the dashboard's stale threshold, or its default without a
// dashboard service.
func (s *Server) staleAfter() time.Duration {
	if s.dashboardService != nil {
		return s.dashboardService.StaleAfter()
	}
	return 120 * time.Second
}

// handleUIDoorsList serves GET /admin/ui/doors.
func (s *Server) handleUIDoorsList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "doors")
	q := r.URL.Query()
	// The old "Show retired" link was ?all=1.
	if q.Get("all") == "1" && q.Get("state") == "" {
		q.Set("state", store.DoorStateAll)
	}
	d.List = &UIList{Filter: q}
	cur, limit, search, err := listParams(q)
	var state string
	if err == nil {
		state, err = oneOf(q, "state", store.DoorStateAll, store.DoorStateRetired)
	}
	if err != nil {
		listError(w, "doors_list", d, err)
		return
	}
	doors, next, err := s.adminService.ListDoorsPage(r.Context(), store.DoorListFilter{
		Search: search, State: state, Before: cur, Limit: limit,
	})
	if err != nil {
		s.logger.Printf("ui list doors: %v", err)
		d.Flash, d.FlashType = "Failed to load doors.", "error"
	} else {
		d.Doors = doors
		d.List.pageLinks(r, next)
	}
	render.render(w, "doors_list", d)
}

// handleUIUsersList serves GET /admin/ui/users.
func (s *Server) handleUIUsersList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "users")
	q := r.URL.Query()
	d.List = &UIList{Filter: q}
	cur, limit, search, err := listParams(q)
	var enabled string
	if err == nil {
		enabled, err = oneOf(q, "enabled", "yes", "no")
	}
	role := q.Get("role")
	if err == nil && len(role) > maxFilterValueLen {
		err = badParam("role: too long")
	}
	if s.roleService != nil {
		if roles, rerr := s.roleService.ListRoles(r.Context()); rerr == nil {
			d.Roles = roles
		}
	}
	if err != nil {
		listError(w, "users_list", d, err)
		return
	}
	f := store.AdminUserListFilter{Search: search, RoleID: role, Before: cur, Limit: limit}
	if enabled != "" {
		e := enabled == "yes"
		f.Enabled = &e
	}
	users, next, err := s.adminUserService.ListUsersPage(r.Context(), f)
	if err != nil {
		s.logger.Printf("ui list users: %v", err)
		d.Flash, d.FlashType = "Failed to load users.", "error"
	} else {
		d.Users = users
		d.List.pageLinks(r, next)
	}
	render.render(w, "users_list", d)
}

type pendingBadgeKey struct{}

func pendingBadgeFrom(ctx context.Context) int {
	n, _ := ctx.Value(pendingBadgeKey{}).(int)
	return n
}

// uiNavBadges counts pending enrollments for the Members nav link on admin
// UI page views by sessions that may list members. It runs inside the
// session middleware, so the session is known; a failed count only hides
// the badge.
func (s *Server) uiNavBadges(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/admin/ui/") &&
			!strings.HasPrefix(r.URL.Path, "/admin/ui/static/") && s.dashboardService != nil {
			if sess := sessionFromContext(r.Context()); sess != nil && !sess.MustChangePW && sess.HasPermission(permissions.MemberList) {
				if n, err := s.dashboardService.PendingCount(r.Context()); err == nil && n > 0 {
					r = r.WithContext(context.WithValue(r.Context(), pendingBadgeKey{}, n))
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}
