package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const activityPanelRows = 20

// maxFilterValueLen bounds the door, module and member filters; real values
// are far shorter (module IDs are 15 characters, member UUIDs 36).
const maxFilterValueLen = 100

// UIAccessLogTable feeds the shared "accessLogTable" partial. The Hide*
// fields drop the column a page is already about.
type UIAccessLogTable struct {
	Entries                          []types.AccessLogEntry
	HideDoor, HideModule, HideMember bool
}

// UIActivity is a detail page's "Recent activity" panel.
type UIActivity struct {
	Table       UIAccessLogTable
	LogURL      string // the full access log, filtered to this page's subject
	Unavailable bool
}

// UIAccessLog is the access log page.
type UIAccessLog struct {
	Table UIAccessLogTable
	// Filter echoes the submitted filters back into the form.
	Filter      url.Values
	MemberLabel string // label of the filtered member, if any
	Doors       []types.DoorInfo
	Modules     []types.ModuleInfo
	Reasons     []UIReasonOption
	OlderURL    string // next (older) page; "" on the last page
	NewestURL   string // back to the first page; "" on the first page
	Error       string // a malformed filter
}

// UIReasonOption is one choice in the reason filter.
type UIReasonOption struct{ Code, Text string }

// parseAccessLogQuery reads the access log's filters from a URL query. The
// UI page and GET /admin/v1/access-events take the same parameters: door,
// module, member, reason, result (granted or denied), since, until, before,
// limit. A malformed value is a *listQueryError.
func parseAccessLogQuery(q url.Values) (types.AccessLogQuery, error) {
	lq, err := parseListQuery(q, "granted", "denied")
	if err != nil {
		return types.AccessLogQuery{}, err
	}
	out := types.AccessLogQuery{Since: lq.Since, Until: lq.Until, Limit: lq.Limit}
	if lq.Before != nil {
		// Access events page on their id alone; a tiebreak means a cursor
		// from another list.
		if lq.Before.Tie != "" {
			return types.AccessLogQuery{}, badParam("before: invalid page cursor")
		}
		out.Before = lq.Before.Key
	}
	switch lq.Result {
	case "granted":
		g := true
		out.Granted = &g
	case "denied":
		g := false
		out.Granted = &g
	}
	for _, f := range []struct {
		name string
		dst  *string
	}{{"door", &out.DoorID}, {"module", &out.ModuleID}, {"member", &out.MemberUUID}} {
		v := q.Get(f.name)
		if len(v) > maxFilterValueLen {
			return types.AccessLogQuery{}, badParam("%s: too long", f.name)
		}
		*f.dst = v
	}
	if r := q.Get("reason"); r != "" {
		if !slices.Contains(service.DecisionReasons(), r) {
			return types.AccessLogQuery{}, badParam("reason: not a decision reason")
		}
		out.Reason = r
	}
	return out, nil
}

// handleUIAccessLog serves GET /admin/ui/access-events.
func (s *Server) handleUIAccessLog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := newUIPageData(r, "access-log")
	view := &UIAccessLog{Filter: r.URL.Query()}
	d.AccessLog = view

	for _, code := range service.DecisionReasons() {
		view.Reasons = append(view.Reasons, UIReasonOption{Code: code, Text: reasonText(code)})
	}
	if s.adminService != nil {
		if doors, err := s.adminService.ListDoors(ctx); err == nil {
			view.Doors = doors
		} else {
			s.logger.Printf("ui access log: list doors: %v", err)
		}
		if mods, err := s.adminService.ListModules(ctx); err == nil {
			view.Modules = mods
		} else {
			s.logger.Printf("ui access log: list modules: %v", err)
		}
	}

	q, err := parseAccessLogQuery(r.URL.Query())
	if err != nil {
		var lqe *listQueryError
		if !errors.As(err, &lqe) {
			s.logger.Printf("ui access log: %v", err)
		}
		view.Error = err.Error()
		w.WriteHeader(http.StatusBadRequest)
		render.render(w, "access_log", d)
		return
	}
	if q.MemberUUID != "" && s.memberAccessService != nil {
		if rec, err := s.memberAccessService.GetMember(ctx, q.MemberUUID); err == nil {
			view.MemberLabel = rec.Label
		}
	}

	page, err := s.accessLogService.List(ctx, q)
	if err != nil {
		s.logger.Printf("ui access log: %v", err)
		http.Error(w, "failed to load the access log", http.StatusInternalServerError)
		return
	}
	view.Table = UIAccessLogTable{Entries: page.Entries}
	if page.NextBefore != 0 {
		view.OlderURL = nextPageURL(r.URL, &pageCursor{Key: page.NextBefore})
	}
	if q.Before != 0 {
		first := r.URL.Query()
		first.Del("before")
		view.NewestURL = r.URL.Path + "?" + first.Encode()
	}
	render.render(w, "access_log", d)
}

// accessEventsResponse is the JSON body of GET /admin/v1/access-events.
type accessEventsResponse struct {
	OK     bool                   `json:"ok"`
	Events []types.AccessLogEntry `json:"events"`
	// NextBefore is the before= value for the next (older) page; omitted on
	// the last page.
	NextBefore string `json:"next_before,omitempty"`
}

// handleAdminListAccessEvents serves GET /admin/v1/access-events.
func (s *Server) handleAdminListAccessEvents(w http.ResponseWriter, r *http.Request) {
	q, err := parseAccessLogQuery(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_query", err.Error())
		return
	}
	page, err := s.accessLogService.List(r.Context(), q)
	if err != nil {
		s.logger.Printf("admin list access events: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list access events")
		return
	}
	resp := accessEventsResponse{OK: true, Events: page.Entries}
	if resp.Events == nil {
		resp.Events = []types.AccessLogEntry{}
	}
	if page.NextBefore != 0 {
		resp.NextBefore = strconv.FormatInt(page.NextBefore, 10)
	}
	writeJSON(w, http.StatusOK, resp)
}

// recentActivity builds a detail page's activity panel, or returns nil when
// the session may not read the access log. filter names the page's subject
// as an access log query parameter (door, module or member).
func (s *Server) recentActivity(ctx context.Context, r *http.Request, filter, value string) *UIActivity {
	sess := sessionFromContext(ctx)
	if s.accessLogService == nil || sess == nil || !sess.HasPermission(permissions.AccessLogList) {
		return nil
	}
	q := types.AccessLogQuery{Limit: activityPanelRows}
	a := &UIActivity{LogURL: "/admin/ui/access-events?" + url.Values{filter: {value}}.Encode()}
	switch filter {
	case "door":
		q.DoorID, a.Table.HideDoor = value, true
	case "module":
		q.ModuleID, a.Table.HideModule = value, true
	case "member":
		q.MemberUUID, a.Table.HideMember = value, true
	}
	page, err := s.accessLogService.List(ctx, q)
	if err != nil {
		s.logger.Printf("ui recent activity %s=%s (%s): %v", filter, value, r.URL.Path, err)
		a.Unavailable = true
		return a
	}
	a.Table.Entries = page.Entries
	return a
}

// uiAccessLogRoutes registers the access log page.
func (s *Server) uiAccessLogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/ui/access-events",
		requireUIPermission(permissions.AccessLogList, s.handleUIAccessLog))
}

// dateValue renders a time filter back into a date input; "" when unset.
func dateValue(v string) string {
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t.Format("2006-01-02")
	}
	return ""
}
