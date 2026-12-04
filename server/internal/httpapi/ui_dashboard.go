package httpapi

import (
	"fmt"
	"net/http"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const (
	dashboardDenialWindow = 24 * time.Hour
	dashboardDenialRows   = 10
)

// UIDashboard is the home page's data. Each tile is shown only when the
// signed-in role holds the permission for its data; the page itself needs
// none, so a narrow role sees fewer tiles instead of a 403.
type UIDashboard struct {
	// AuditFailing is set when access decisions are failing to record. Shown
	// to everyone: a door log that is not recording is everyone's problem.
	AuditFailing *service.AuditHealthSnapshot
	// Unavailable names tiles whose data could not be read.
	Unavailable []string

	ShowModules bool // module.list
	Modules     []types.ModuleHealth
	StaleAfter  time.Duration
	// ModulesNeedingAttention counts modules not in the OK state.
	ModulesNeedingAttention int

	ShowPending  bool // credential.list
	PendingCount int

	ShowDenials   bool // access_log.list
	Denials24h    int
	RecentDenials []types.AccessLogEntry

	ShowUsers bool // admin_user.list
	UserCount int
	ShowRoles bool // role.list
	RoleCount int
}

// handleUIDashboard serves GET /admin/ui/.
func (s *Server) handleUIDashboard(w http.ResponseWriter, r *http.Request) {
	// Redirect sub-paths to the right place (e.g. /admin/ui → /admin/ui/).
	if r.URL.Path != "/admin/ui/" {
		http.Redirect(w, r, "/admin/ui/", http.StatusMovedPermanently)
		return
	}
	sess := sessionFromContext(r.Context())
	if sess == nil {
		http.Redirect(w, r, "/admin/ui/login", http.StatusSeeOther)
		return
	}
	if sess.MustChangePW {
		http.Redirect(w, r, "/admin/ui/change-password", http.StatusSeeOther)
		return
	}

	ctx := r.Context()
	dash := &UIDashboard{}
	unavailable := func(tile string, err error) {
		s.logger.Printf("ui dashboard %s: %v", tile, err)
		dash.Unavailable = append(dash.Unavailable, tile)
	}

	if s.accessService != nil {
		if h := s.accessService.AuditHealth(); h.ConsecutiveFailures > 0 {
			dash.AuditFailing = &h
		}
	}

	if ds := s.dashboardService; ds != nil {
		if sess.HasPermission(permissions.ModuleList) {
			dash.ShowModules, dash.StaleAfter = true, ds.StaleAfter()
			if mods, err := ds.ModuleHealth(ctx); err != nil {
				unavailable("Module health", err)
			} else {
				dash.Modules = mods
				for _, m := range mods {
					if m.State != types.ModuleStateOK {
						dash.ModulesNeedingAttention++
					}
				}
			}
		}
		if sess.HasPermission(permissions.CredentialList) {
			dash.ShowPending = true
			if n, err := ds.PendingCount(ctx); err != nil {
				unavailable("Pending enrollments", err)
			} else {
				dash.PendingCount = n
			}
		}
		if sess.HasPermission(permissions.AccessLogList) {
			dash.ShowDenials = true
			n, err := ds.DenialsWithin(ctx, dashboardDenialWindow)
			if err == nil {
				dash.Denials24h = n
				if s.accessLogService != nil {
					denied := false
					var page types.AccessLogPage
					page, err = s.accessLogService.List(ctx, types.AccessLogQuery{Granted: &denied, Limit: dashboardDenialRows})
					dash.RecentDenials = page.Entries
				}
			}
			if err != nil {
				unavailable("Recent denials", err)
			}
		}
	}

	if s.adminUserService != nil && sess.HasPermission(permissions.AdminUserList) {
		dash.ShowUsers = true
		if users, err := s.adminUserService.ListUsers(ctx); err != nil {
			unavailable("Admin users", err)
		} else {
			dash.UserCount = len(users)
		}
	}
	if s.roleService != nil && sess.HasPermission(permissions.RoleList) {
		dash.ShowRoles = true
		if roles, err := s.roleService.AssignableRoles(ctx); err != nil {
			unavailable("Roles", err)
		} else {
			dash.RoleCount = len(roles)
		}
	}

	d := newUIPageData(r, "dashboard")
	d.Dashboard = dash
	render.render(w, "dashboard", d)
}

var moduleStateLabels = map[types.ModuleState]string{
	types.ModuleStateSignatureFailing: "Signature failing",
	types.ModuleStateStale:            "Stale",
	types.ModuleStateFault:            "Fault",
	types.ModuleStateNeverSeen:        "Never seen",
	types.ModuleStateOK:               "OK",
}

var moduleStateBadges = map[types.ModuleState]string{
	types.ModuleStateSignatureFailing: "badge-red",
	types.ModuleStateStale:            "badge-yellow",
	types.ModuleStateFault:            "badge-red",
	types.ModuleStateNeverSeen:        "badge-gray",
	types.ModuleStateOK:               "badge-green",
}

func moduleStateLabel(st types.ModuleState) string {
	if l, ok := moduleStateLabels[st]; ok {
		return l
	}
	return string(st)
}

func moduleStateBadge(st types.ModuleState) string {
	if b, ok := moduleStateBadges[st]; ok {
		return b
	}
	return "badge-gray"
}

// staleAfterText renders the stale threshold for the page: "2 min", "90 s".
func staleAfterText(d time.Duration) string {
	if d%time.Minute == 0 {
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return fmt.Sprintf("%d s", int(d/time.Second))
}
