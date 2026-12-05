package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// UISettings is the Settings page.
type UISettings struct {
	NightlyStartTime string // HH:MM, UTC
	LastRun          *service.NightlyRun
	CanEdit          bool
	Archive          *logArchiveJSON
}

// settingsJSON is GET /admin/v1/settings.
type settingsJSON struct {
	NightlyStartTime string          `json:"nightly_start_time"` // HH:MM
	TimeZone         string          `json:"time_zone"`          // always UTC
	LastRun          *lastRunJSON    `json:"last_run"`           // null before the first run since start
	LogArchive       *logArchiveJSON `json:"log_archive"`        // null when not wired
}

// logArchiveJSON is the log archive's thresholds, set in the environment,
// and how many rows are past them and still waiting to move.
type logArchiveJSON struct {
	AccessLogAfterDays int   `json:"access_log_after_days"` // 0: kept in the main database
	AuditLogAfterDays  int   `json:"audit_log_after_days"`
	AccessLogBacklog   int64 `json:"access_log_backlog"`
	AuditLogBacklog    int64 `json:"audit_log_backlog"`
}

func (s *Server) logArchiveView(r *http.Request) *logArchiveJSON {
	if s.logArchiver == nil {
		return nil
	}
	cfg := s.logArchiver.Config()
	v := &logArchiveJSON{AccessLogAfterDays: cfg.AccessLogAfterDays, AuditLogAfterDays: cfg.AuditLogAfterDays}
	backlog, err := s.logArchiver.Backlog(r.Context())
	if err != nil {
		s.logger.Printf("log archive backlog: %v", err)
		return v
	}
	v.AccessLogBacklog, v.AuditLogBacklog = backlog[store.LogAccessEvents], backlog[store.LogAudit]
	return v
}

type lastRunJSON struct {
	Started    string            `json:"started"`
	Finished   string            `json:"finished"`
	Incomplete bool              `json:"incomplete"`
	Results    map[string]string `json:"results"` // job name: "" or its error
}

func (s *Server) lastRun() *service.NightlyRun {
	if s.nightlyJobs == nil {
		return nil
	}
	return s.nightlyJobs.LastRun()
}

// handleAdminGetSettings handles GET /admin/v1/settings.
func (s *Server) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	start, err := s.settingsService.NightlyStartTime(r.Context())
	if err != nil {
		s.logger.Printf("get settings: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not read settings")
		return
	}
	out := settingsJSON{NightlyStartTime: start, TimeZone: "UTC", LogArchive: s.logArchiveView(r)}
	if lr := s.lastRun(); lr != nil {
		out.LastRun = &lastRunJSON{
			Started: lr.Started.Format(time.RFC3339), Finished: lr.Finished.Format(time.RFC3339),
			Incomplete: lr.Incomplete, Results: lr.Results,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAdminPutNightlyStartTime handles PUT /admin/v1/settings/nightly-start-time.
// Body: {"value": "HH:MM"} (UTC).
func (s *Server) handleAdminPutNightlyStartTime(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Value string `json:"value"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}
	if err := s.settingsService.SetNightlyStartTime(r.Context(), actorOf(r), body.Value); err != nil {
		if errors.Is(err, service.ErrStartTimeFormat) {
			writeError(w, http.StatusBadRequest, "invalid_start_time", err.Error())
			return
		}
		s.logger.Printf("set nightly start time: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not save the start time")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "nightly_start_time": body.Value})
}

// handleUISettings handles GET /admin/ui/settings.
func (s *Server) handleUISettings(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "settings")
	start, err := s.settingsService.NightlyStartTime(r.Context())
	if err != nil {
		s.logger.Printf("ui settings: %v", err)
		d.Flash, d.FlashType = "Could not read settings.", "error"
	}
	d.Settings = &UISettings{
		NightlyStartTime: start,
		LastRun:          s.lastRun(),
		CanEdit:          d.Session != nil && d.Session.HasPermission(permissions.SettingsEdit),
		Archive:          s.logArchiveView(r),
	}
	render.render(w, "settings", d)
}

// handleUISetNightlyStartTime handles POST /admin/ui/settings/nightly-start-time.
func (s *Server) handleUISetNightlyStartTime(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/settings", "Invalid form submission.", "error")
		return
	}
	err := s.settingsService.SetNightlyStartTime(r.Context(), actorOf(r), r.FormValue("nightly_start_time"))
	switch {
	case errors.Is(err, service.ErrStartTimeFormat):
		flashRedirect(w, r, "/admin/ui/settings", "Start time must be HH:MM, 24-hour, UTC.", "error")
	case err != nil:
		s.logger.Printf("ui set nightly start time: %v", err)
		flashRedirect(w, r, "/admin/ui/settings", "Could not save the start time.", "error")
	default:
		flashRedirect(w, r, "/admin/ui/settings", "Nightly start time saved; it takes effect tonight.", "success")
	}
}

// settingsRoutes registers the Settings page and its REST routes.
func (s *Server) settingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/v1/settings",
		requirePermission(permissions.SettingsView, s.handleAdminGetSettings))
	mux.HandleFunc("PUT /admin/v1/settings/nightly-start-time",
		requirePermission(permissions.SettingsEdit, s.handleAdminPutNightlyStartTime))
	mux.HandleFunc("GET /admin/ui/settings",
		requireUIPermission(permissions.SettingsView, s.handleUISettings))
	mux.HandleFunc("POST /admin/ui/settings/nightly-start-time",
		requireUIPermission(permissions.SettingsEdit, s.handleUISetNightlyStartTime))
}

// archiveNotice is what the log pages say has moved to the archive.
func (s *Server) archiveNotice() *service.LogArchiveConfig {
	if s.logArchiver == nil || !s.logArchiver.Enabled() {
		return nil
	}
	cfg := s.logArchiver.Config()
	return &cfg
}
