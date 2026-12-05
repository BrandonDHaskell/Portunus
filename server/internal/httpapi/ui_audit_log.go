package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

const historyPanelRows = 20

// auditActionTexts describes each audit action for a reader.
// TestAuditActionTexts fails when an action in service.AuditActions has no
// entry, so a new action cannot reach the viewer as a bare code.
var auditActionTexts = map[string]string{
	service.ActionCredentialCreate:            "Created credential",
	service.ActionCredentialPolicyUpdate:      "Changed access policy",
	service.ActionCredentialDisable:           "Disabled credential",
	service.ActionCredentialEnable:            "Enabled credential",
	service.ActionCredentialArchive:           "Archived credential",
	service.ActionCredentialCapture:           "Card captured at a PEU",
	service.ActionCredentialExpire:            "Credential became inactive automatically",
	service.ActionCredentialState:             "Credential state changed",
	service.ActionCredentialReactivate:        "Reactivated credential",
	service.ActionCredentialActivate:          "Activated credential",
	service.ActionCredentialRestore:           "Restored credential",
	service.ActionCredentialSponsorEnroll:     "Enrolled at a PEU by a sponsor",
	service.ActionCredentialSponsorReactivate: "Reactivated at a PEU by a sponsor",
	service.ActionArchiveStalePending:         "Credentials that never got a door archived automatically",
	service.ActionModuleCommission:            "Commissioned module",
	service.ActionModuleUpdateDetails:         "Changed module name or location",
	service.ActionModuleRevoke:                "Revoked module",
	service.ActionModuleReplace:               "Replaced module hardware",
	service.ActionDoorRegister:                "Registered door",
	service.ActionDoorRetire:                  "Retired door",
	service.ActionDoorGrantGranted:            "Granted door access",
	service.ActionDoorGrantRevoked:            "Revoked door access",
	service.ActionDoorGrantScheduleSet:        "Changed door access schedule",
	service.ActionRoleCreate:                  "Created role",
	service.ActionRoleUpdate:                  "Renamed role or changed its description",
	service.ActionRoleDelete:                  "Deleted role",
	service.ActionRoleArchive:                 "Archived role",
	service.ActionRoleRestore:                 "Restored role",
	service.ActionRolePermissionsSet:          "Changed role permissions",
	service.ActionAdminUserCreated:            "Created console account",
	service.ActionAdminUserRoleAssigned:       "Changed console account role",
	service.ActionAdminUserEnabled:            "Enabled console account",
	service.ActionAdminUserArchived:           "Archived console account",
	service.ActionAdminUserRestored:           "Restored console account",
	service.ActionAdminUserDisabled:           "Disabled console account",
	service.ActionAdminUserExpirySet:          "Changed console account expiry",
	service.ActionAdminUserPasswordChange:     "Changed password",
	service.ActionAdminUserPasswordReset:      "Reset password",
	service.ActionAdminUserLogout:             "Signed out",
	service.ActionAdminUserLogin:              "Signed in",
	service.ActionAdminUserLoginFailed:        "Sign-in refused",
	service.ActionRequestForbidden:            "Refused: permission not held",
	service.ActionSystemStart:                 "Server started",
	service.ActionSettingsUpdate:              "Changed a setting",
	service.ActionLogArchive:                  "Moved old log records to the archive",
	service.ActionLogRestore:                  "Restored log records from the archive",
}

func auditActionText(action string) string {
	if t, ok := auditActionTexts[action]; ok {
		return t
	}
	return action
}

// auditResourceTypes are the resource types the log can be filtered by, with
// how a reader would name them.
var auditResourceTypes = []UIOption{
	{"credential", "Credential"}, {"door", "Door"}, {"door_grant", "Door access grant"},
	{"module", "Module"}, {"admin_user", "Console account"}, {"role", "Role"},
	{"route", "Console route (refused requests)"},
}

// UIOption is one choice in a filter select.
type UIOption struct{ Value, Text string }

// UIAuditDetail is one field of an entry's details, laid out to read.
type UIAuditDetail struct {
	Key          string
	Value        string
	Old          string // set, with Changed, when the entry recorded a previous value
	Changed      bool
	CredentialID string // the value is a credential UUID worth linking
}

// UIAuditRow is one entry as the viewer shows it.
type UIAuditRow struct {
	types.AuditLogEntry
	ActionText   string
	ActorText    string
	ActorURL     string
	ResourceText string
	ResourceURL  string
	Fields       []UIAuditDetail
	PlainDetails string // details that are not a JSON object, shown as is
}

// UIAuditTable feeds the shared "auditTable" partial.
type UIAuditTable struct {
	Rows         []UIAuditRow
	HideResource bool
}

// UIHistory is a detail page's "History" panel.
type UIHistory struct {
	Table       UIAuditTable
	LogURL      string
	Unavailable bool
}

// UIAuditLog is the audit log page.
type UIAuditLog struct {
	Table         UIAuditTable
	Filter        url.Values
	Actors        []UIOption
	Actions       []UIOption
	ResourceTypes []UIOption
	SubjectText   string // set when the page shows one subject's History
	OlderURL      string
	NewestURL     string
	Error         string
}

//nolint:gosec // G101: console paths, not a secret
var resourcePaths = map[string]string{
	"credential": "/admin/ui/credentials/",
	"door":       "/admin/ui/doors/", "door_grant": "/admin/ui/doors/",
	"module": "/admin/ui/modules/", "admin_user": "/admin/ui/users/", "role": "/admin/ui/roles/",
}

func auditRows(entries []types.AuditLogEntry) []UIAuditRow {
	rows := make([]UIAuditRow, 0, len(entries))
	for _, e := range entries {
		r := UIAuditRow{AuditLogEntry: e, ActionText: auditActionText(e.Action)}
		switch {
		case e.ActorType == "system":
			r.ActorText = "System"
		case e.ActorType == "cli":
			r.ActorText = "Host command"
		case e.ActorUsername != "":
			r.ActorText, r.ActorURL = e.ActorUsername, "/admin/ui/users/"+url.PathEscape(e.ActorUUID)
		case e.ActorUUID != "":
			r.ActorText = e.ActorUUID
		default:
			r.ActorText = e.ActorType
		}
		if e.ResourceID != "" {
			r.ResourceText = e.ResourceID
			if e.ResourceName != "" {
				r.ResourceText = e.ResourceName
			}
			if p, ok := resourcePaths[e.ResourceType]; ok {
				r.ResourceURL = p + url.PathEscape(e.ResourceID)
			}
		}
		r.Fields, r.PlainDetails = auditDetailFields(e)
		rows = append(rows, r)
	}
	return rows
}

// auditDetailFields lays an entry's details out as fields. A key recorded
// with a previous_ twin is shown as one change, old → new, or left out when
// the value did not change. Details that are
// not a JSON object (some older entries) come back as plain text.
func auditDetailFields(e types.AuditLogEntry) ([]UIAuditDetail, string) {
	if e.Details == "" {
		return nil, ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(e.Details), &m); err != nil {
		return nil, e.Details
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if strings.HasPrefix(k, "previous_") {
			if _, paired := m[strings.TrimPrefix(k, "previous_")]; paired {
				continue
			}
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fields := make([]UIAuditDetail, 0, len(keys))
	for _, k := range keys {
		f := UIAuditDetail{Key: humanizeKey(k), Value: detailValue(m[k])}
		if old, ok := m["previous_"+k]; ok {
			f.Old, f.Changed = detailValue(old), true
			if f.Old == f.Value {
				continue // recorded but not changed; the raw details keep it
			}
		}
		if k == "credential_id" {
			f.CredentialID = f.Value
		}
		if k == "reason" {
			f.Value = humanizeKey(f.Value)
		}
		fields = append(fields, f)
	}
	return fields, ""
}

// detailKeyNames are details keys that read better as a noun than spelled
// out; others are humanized ("revoked_grants" becomes "Revoked grants").
var detailKeyNames = map[string]string{"credential_id": "Credential", "door_id": "Door"}

func humanizeKey(k string) string {
	if n, ok := detailKeyNames[k]; ok {
		return n
	}
	s := strings.ReplaceAll(k, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func detailValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "—"
	case string:
		if x == "" {
			return "(empty)"
		}
		return x
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case float64:
		return fmt.Sprintf("%g", x)
	case []any:
		if len(x) == 0 {
			return "none"
		}
		parts := make([]string, len(x))
		for i, v := range x {
			parts[i] = detailValue(v)
		}
		return strings.Join(parts, ", ")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// parseAuditQuery reads the audit log's filters from a URL query. The UI
// page and GET /admin/v1/audit take the same parameters: actor, action,
// resource_type, resource, subject and subject_id (a History panel's
// selection), result (success or failure), since, until, before, limit.
func parseAuditQuery(q url.Values) (types.AuditLogQuery, error) {
	lq, err := parseListQuery(q, "success", "failure")
	if err != nil {
		return types.AuditLogQuery{}, err
	}
	out := types.AuditLogQuery{Since: lq.Since, Until: lq.Until, Limit: lq.Limit, Result: lq.Result}
	if lq.Before != nil {
		// Audit pages on (time, id): a cursor without an id is from another list.
		if lq.Before.Tie == "" {
			return types.AuditLogQuery{}, badParam("before: invalid page cursor")
		}
		out.Before = &types.AuditCursor{OccurredAtMS: lq.Before.Key, ID: lq.Before.Tie}
	}
	for _, f := range []struct {
		name string
		dst  *string
	}{{"actor", &out.ActorUUID}, {"resource", &out.ResourceID}, {"subject_id", &out.SubjectID}} {
		v := q.Get(f.name)
		if len(v) > maxFilterValueLen {
			return types.AuditLogQuery{}, badParam("%s: too long", f.name)
		}
		*f.dst = v
	}
	if a := q.Get("action"); a != "" {
		if !slices.Contains(service.AuditActions(), a) {
			return types.AuditLogQuery{}, badParam("action: not an audit action")
		}
		out.Action = a
	}
	if rt := q.Get("resource_type"); rt != "" {
		if !slices.ContainsFunc(auditResourceTypes, func(o UIOption) bool { return o.Value == rt }) {
			return types.AuditLogQuery{}, badParam("resource_type: not a resource type")
		}
		out.ResourceType = rt
	}
	if k := q.Get("subject"); k != "" {
		if _, ok := subjectFilters[k]; !ok || out.SubjectID == "" {
			return types.AuditLogQuery{}, badParam("subject: needs a known kind and a subject_id")
		}
		out.SubjectKind = k
	}
	return out, nil
}

// subjectFilters maps a History panel's subject kind to a reader's word.
var subjectFilters = map[string]string{
	"credential": "credential", "door": "door", "module": "module", "admin_user": "console account", "role": "role",
}

// handleUIAuditLog serves GET /admin/ui/audit.
func (s *Server) handleUIAuditLog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	d := newUIPageData(r, "audit-log")
	d.ArchiveNotice = s.archiveNotice()
	view := &UIAuditLog{Filter: r.URL.Query(), ResourceTypes: auditResourceTypes}
	d.AuditLog = view
	for _, a := range service.AuditActions() {
		view.Actions = append(view.Actions, UIOption{a, auditActionText(a)})
	}
	if s.adminUserService != nil {
		if users, err := s.adminUserService.ListUsers(ctx); err == nil {
			for _, u := range users {
				view.Actors = append(view.Actors, UIOption{u.UUID, u.Username})
			}
		} else {
			s.logger.Printf("ui audit log: list users: %v", err)
		}
	}

	q, err := parseAuditQuery(r.URL.Query())
	if err != nil {
		var lqe *listQueryError
		if !errors.As(err, &lqe) {
			s.logger.Printf("ui audit log: %v", err)
		}
		view.Error = err.Error()
		w.WriteHeader(http.StatusBadRequest)
		render.render(w, "audit_log", d)
		return
	}
	if q.SubjectKind != "" {
		view.SubjectText = subjectFilters[q.SubjectKind] + " " + q.SubjectID
	}
	page, err := s.auditLogService.List(ctx, q)
	if err != nil {
		s.logger.Printf("ui audit log: %v", err)
		http.Error(w, "failed to load the audit log", http.StatusInternalServerError)
		return
	}
	view.Table = UIAuditTable{Rows: auditRows(page.Entries)}
	if page.Next != nil {
		view.OlderURL = nextPageURL(r.URL, &pageCursor{Key: page.Next.OccurredAtMS, Tie: page.Next.ID})
	}
	if q.Before != nil {
		first := r.URL.Query()
		first.Del("before")
		view.NewestURL = r.URL.Path + "?" + first.Encode()
	}
	render.render(w, "audit_log", d)
}

// auditResponse is the JSON body of GET /admin/v1/audit.
type auditResponse struct {
	OK      bool                  `json:"ok"`
	Entries []types.AuditLogEntry `json:"entries"`
	// NextBefore is the before= value for the next (older) page; omitted on
	// the last page.
	NextBefore string `json:"next_before,omitempty"`
}

// handleAdminListAudit serves GET /admin/v1/audit.
func (s *Server) handleAdminListAudit(w http.ResponseWriter, r *http.Request) {
	q, err := parseAuditQuery(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_query", err.Error())
		return
	}
	page, err := s.auditLogService.List(r.Context(), q)
	if err != nil {
		s.logger.Printf("admin list audit: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list audit entries")
		return
	}
	resp := auditResponse{OK: true, Entries: page.Entries}
	if resp.Entries == nil {
		resp.Entries = []types.AuditLogEntry{}
	}
	if page.Next != nil {
		resp.NextBefore = (pageCursor{Key: page.Next.OccurredAtMS, Tie: page.Next.ID}).String()
	}
	writeJSON(w, http.StatusOK, resp)
}

// history builds a detail page's History panel, or returns nil when the
// session may not read the audit log.
func (s *Server) history(ctx context.Context, r *http.Request, kind, id string) *UIHistory {
	sess := sessionFromContext(ctx)
	if s.auditLogService == nil || sess == nil || !sess.HasPermission(permissions.AuditLogList) {
		return nil
	}
	h := &UIHistory{
		Table:  UIAuditTable{HideResource: kind != "credential" && kind != "door"},
		LogURL: "/admin/ui/audit?" + url.Values{"subject": {kind}, "subject_id": {id}}.Encode(),
	}
	page, err := s.auditLogService.List(ctx, types.AuditLogQuery{SubjectKind: kind, SubjectID: id, Limit: historyPanelRows})
	if err != nil {
		s.logger.Printf("ui history %s=%s (%s): %v", kind, id, r.URL.Path, err)
		h.Unavailable = true
		return h
	}
	h.Table.Rows = auditRows(page.Entries)
	return h
}

// uiAuditLogRoutes registers the audit log page.
func (s *Server) uiAuditLogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/ui/audit",
		requireUIPermission(permissions.AuditLogList, s.handleUIAuditLog))
}
