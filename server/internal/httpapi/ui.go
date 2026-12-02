package httpapi

import (
	"embed"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

//go:embed templates static
var uiFS embed.FS

// PermGroup is used to render the permission checkbox grid grouped by category.
type PermGroup struct {
	Label string
	Perms []string
}

// UIPageData is the common data struct passed to every UI template.
type UIPageData struct {
	Session    *service.AdminSession
	ActivePage string
	Flash      string
	FlashType  string // "success", "error", "warn"

	// Page-specific fields — only the relevant ones are set per page.
	Dashboard *UIDashboard
	Users     []service.AdminUserInfo
	Roles     []service.RoleInfo
	User      *service.AdminUserInfo
	Role      *service.RoleInfo
	// RoleArchivedBy and RoleRestoredBy name the accounts behind the role's
	// latest archive and restore (the UUID when the account is unknown).
	RoleArchivedBy, RoleRestoredBy string
	PermGroups                     []PermGroup
	Form                           map[string]string
	// TempPassword is a just-reset temporary password, shown once.
	TempPassword string
	MustChange   bool

	// Member management pages.
	Members []types.MemberInfo
	// MemberLabels maps member UUID to label, for tables that list members
	// by UUID (a door's grants). Members without a label are absent.
	MemberLabels   map[string]string
	Member         *types.MemberInfo
	Authorizations []types.DoorAuthorizationInfo
	// ActiveGrantDoors are the doors a member holds an active grant on:
	// what archiving them would revoke.
	ActiveGrantDoors []string
	// RetireBlockers are a door's active modules, which must be revoked (or
	// replaced elsewhere) before the door can be retired; ActiveGrants is how
	// many grants retiring would revoke.
	RetireBlockers []types.ModuleInfo
	ActiveGrants   int

	// Activity is a detail page's recent door decisions; nil when the
	// session may not read the access log.
	Activity *UIActivity
	// AccessLog is the access log page.
	AccessLog *UIAccessLog
	// History is a detail page's audit entries; nil when the session may
	// not read the audit log.
	History *UIHistory
	// AuditLog is the audit log page.
	AuditLog *UIAuditLog

	// Module and door management pages.
	Modules []types.ModuleInfo
	Module  *types.ModuleInfo
	// DeviceAuthFailure is set when the module's requests have been failing
	// HMAC verification (its NVS secret likely differs from the server's).
	DeviceAuthFailure *service.DeviceAuthFailure
	Doors             []types.DoorInfo
	Door              *types.DoorInfo
	// PendingBadge is the pending-enrollment count shown on the Members nav
	// link; 0 hides it (or the session may not list members).
	PendingBadge int
	// List is a filtered, paged list page's state.
	List *UIList
}

// HasPerm returns true if the given permission is in Role.Permissions.
// Used from role_edit template: {{if $.HasPerm "module.list"}}.
func (d *UIPageData) HasPerm(p string) bool {
	if d.Role == nil {
		return false
	}
	for _, rp := range d.Role.Permissions {
		if rp == p {
			return true
		}
	}
	return false
}

// templateFuncs adds helpers available in all templates.
var templateFuncs = template.FuncMap{
	"derefInt": func(p *int) int {
		if p == nil {
			return 0
		}
		return *p
	},
	// relTime renders a time as "3 min ago" with the full UTC timestamp in
	// the title: {{relTime .LastSeen}}.
	"relTime": relTimeHTML,
	// reasonText turns an access decision reason code into a sentence:
	// {{reasonText .Reason}}.
	"reasonText": reasonText,
	// flag reads an optional health flag: "yes", "no", or "" when the
	// module did not report it. {{if .ReaderOK}} would be true for a
	// non-nil pointer to false.
	"flag": func(b *bool) string {
		switch {
		case b == nil:
			return ""
		case *b:
			return "yes"
		}
		return "no"
	},
	"moduleStateLabel": moduleStateLabel,
	"moduleStateBadge": moduleStateBadge,
	"staleAfterText":   staleAfterText,
	// accessLogTable wraps entries for the shared "accessLogTable" partial
	// with every column shown.
	"accessLogTable": func(e []types.AccessLogEntry) UIAccessLogTable { return UIAccessLogTable{Entries: e} },
	"dateValue":      dateValue,
}

// uiRenderer renders a named page template against the base layout.
type uiRenderer struct{}

func (uiRenderer) render(w http.ResponseWriter, page string, data *UIPageData) {
	t, err := template.New("base").
		Funcs(templateFuncs).
		ParseFS(uiFS, "templates/base.html", "templates/partials/*.html", "templates/"+page+".html")
	if err != nil {
		http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "base", data); err != nil {
		// Headers already sent — log only.
		return
	}
}

// newUIPageData builds a UIPageData pre-filled with session and optional flash.
func newUIPageData(r *http.Request, activePage string) *UIPageData {
	d := &UIPageData{
		Session:      sessionFromContext(r.Context()),
		ActivePage:   activePage,
		Form:         map[string]string{},
		PendingBadge: pendingBadgeFrom(r.Context()),
	}
	// Read flash from query params (?flash=msg&ft=success).
	if f := r.URL.Query().Get("flash"); f != "" {
		d.Flash = f
		d.FlashType = r.URL.Query().Get("ft")
		if d.FlashType == "" {
			d.FlashType = "success"
		}
	}
	return d
}

// permGroups builds the grouped permission list from the constants package.
func permGroups() []PermGroup {
	groups := []struct {
		label    string
		prefixes []string
	}{
		{"Module Management", []string{"module."}},
		{"Door Management", []string{"door."}},
		{"Admin User Management", []string{"admin_user."}},
		{"Role Management", []string{"role."}},
		{"Member Management", []string{"member."}},
		{"Door Access", []string{"door_auth."}},
		{"Logs", []string{"audit_log.", "access_log."}},
	}

	all := permissions.All()
	var result []PermGroup
	claimed := make(map[string]bool, len(all))

	for _, g := range groups {
		var perms []string
		for _, p := range all {
			for _, prefix := range g.prefixes {
				if strings.HasPrefix(p, prefix) {
					perms = append(perms, p)
					claimed[p] = true
					break
				}
			}
		}
		if len(perms) > 0 {
			result = append(result, PermGroup{Label: g.label, Perms: perms})
		}
	}

	// Catch anything that doesn't match a prefix.
	var other []string
	for _, p := range all {
		if !claimed[p] {
			other = append(other, p)
		}
	}
	if len(other) > 0 {
		result = append(result, PermGroup{Label: "Other", Perms: other})
	}
	return result
}

// uiContentSecurityPolicy lets admin UI pages load scripts, styles and
// images only from this server, run no inline script or style, send forms
// and requests only here, and never be framed. A script injected into a page
// through some future escaping bug cannot run, and the console cannot be
// embedded in another site to trick a click (clickjacking).
const uiContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// uiSecurityHeaders adds the admin UI's Content-Security-Policy to every
// response under /admin/ui, including redirects and error pages. Device and
// REST routes are not pages and are left alone.
func uiSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/admin/ui" || strings.HasPrefix(r.URL.Path, "/admin/ui/") {
			w.Header().Set("Content-Security-Policy", uiContentSecurityPolicy)
		}
		next.ServeHTTP(w, r)
	})
}

// staticHandler serves embedded static files under /admin/ui/static/.
func staticHandler() http.Handler {
	sub, _ := fs.Sub(uiFS, "static")
	return http.FileServer(http.FS(sub))
}

// requireUISession is the UI-layer session guard: redirects to login instead of
// returning JSON 401.
func requireUISession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sessionFromContext(r.Context()) == nil {
			http.Redirect(w, r, "/admin/ui/login", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// requireUIPermission guards a UI route with a session + permission check.
// If must_change_pw is set the user is redirected to the change-password page
// instead of their requested destination.
func requireUIPermission(perm string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFromContext(r.Context())
		if sess == nil {
			http.Redirect(w, r, "/admin/ui/login", http.StatusSeeOther)
			return
		}
		if sess.MustChangePW {
			http.Redirect(w, r, "/admin/ui/change-password", http.StatusSeeOther)
			return
		}
		if !sess.HasPermission(perm) {
			http.Redirect(w, r, "/admin/ui/?flash=Insufficient+permissions&ft=error", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// requireUIEitherPermission guards a UI route requiring at least one of perm1
// or perm2. The service layer performs the actual scope check.
func requireUIEitherPermission(perm1, perm2 string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFromContext(r.Context())
		if sess == nil {
			http.Redirect(w, r, "/admin/ui/login", http.StatusSeeOther)
			return
		}
		if sess.MustChangePW {
			http.Redirect(w, r, "/admin/ui/change-password", http.StatusSeeOther)
			return
		}
		if !sess.HasPermission(perm1) && !sess.HasPermission(perm2) {
			http.Redirect(w, r, "/admin/ui/?flash=Insufficient+permissions&ft=error", http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

// requireUIAllPermissions is requireAllPermissions for UI routes.
func requireUIAllPermissions(perms []string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFromContext(r.Context())
		if sess == nil {
			http.Redirect(w, r, "/admin/ui/login", http.StatusSeeOther)
			return
		}
		if sess.MustChangePW {
			http.Redirect(w, r, "/admin/ui/change-password", http.StatusSeeOther)
			return
		}
		for _, p := range perms {
			if !sess.HasPermission(p) {
				http.Redirect(w, r, "/admin/ui/?flash=Insufficient+permissions&ft=error", http.StatusSeeOther)
				return
			}
		}
		next(w, r)
	}
}

// flashRedirect redirects with a flash message and type as query params.
func flashRedirect(w http.ResponseWriter, r *http.Request, dest, msg, flashType string) {
	u := dest + "?flash=" + url.QueryEscape(msg) + "&ft=" + url.QueryEscape(flashType)
	http.Redirect(w, r, u, http.StatusSeeOther)
}
