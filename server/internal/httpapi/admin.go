package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// maxAdminBody is the body size limit for admin requests (16 KiB).
const maxAdminBody = 16384

// ── Modules ─────────────────────────────────────────────────────────────────

func (s *Server) handleAdminListModules(w http.ResponseWriter, r *http.Request) {
	modules, err := s.adminService.ListModules(r.Context())
	if err != nil {
		s.logger.Printf("admin list modules: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list modules")
		return
	}
	if modules == nil {
		modules = []types.ModuleInfo{}
	}
	writeJSON(w, http.StatusOK, types.ListModulesResponse{OK: true, Modules: modules})
}

func (s *Server) handleAdminGetModule(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	if moduleID == "" {
		writeError(w, http.StatusBadRequest, "missing_module_id", "module_id path parameter is required")
		return
	}

	info, err := s.adminService.GetModule(r.Context(), moduleID)
	if err != nil {
		if errors.Is(err, service.ErrModuleNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "module not found")
			return
		}
		s.logger.Printf("admin get module: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to get module")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "module": info})
}

// writeModuleError maps a module lifecycle error to its REST status.
func (s *Server) writeModuleError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, service.ErrModuleNotFound):
		writeError(w, http.StatusNotFound, "not_found", "module not found")
	case errors.Is(err, service.ErrModuleIDRequired):
		writeError(w, http.StatusBadRequest, "missing_module_id", err.Error())
	case errors.Is(err, service.ErrModuleIDFormat):
		writeError(w, http.StatusBadRequest, "invalid_module_id", err.Error())
	case errors.Is(err, service.ErrInvalidModuleType):
		writeError(w, http.StatusBadRequest, "invalid_module_type", err.Error())
	case errors.Is(err, service.ErrModuleTypeMismatch):
		writeError(w, http.StatusBadRequest, "module_type_mismatch", err.Error())
	case errors.Is(err, service.ErrModuleDoorRequired):
		writeError(w, http.StatusBadRequest, "module_door_required", err.Error())
	case errors.Is(err, service.ErrModuleDoorNotAllowed):
		writeError(w, http.StatusBadRequest, "module_door_not_allowed", err.Error())
	case errors.Is(err, service.ErrModuleLocationRequired):
		writeError(w, http.StatusBadRequest, "module_location_required", err.Error())
	case errors.Is(err, service.ErrDoorNotFound):
		writeError(w, http.StatusBadRequest, "door_not_found", "the specified door does not exist")
	case errors.Is(err, service.ErrDoorRetired):
		writeError(w, http.StatusConflict, "door_retired", err.Error())
	case errors.Is(err, service.ErrModuleAlreadyCommissioned):
		writeError(w, http.StatusConflict, "module_already_commissioned", err.Error())
	case errors.Is(err, service.ErrModuleRevoked):
		writeError(w, http.StatusConflict, "module_revoked", err.Error())
	case errors.Is(err, service.ErrModuleNotCommissioned):
		writeError(w, http.StatusConflict, "module_not_commissioned", err.Error())
	case errors.Is(err, service.ErrReplacementNotDiscovered):
		writeError(w, http.StatusConflict, "replacement_not_discovered", err.Error())
	case errors.Is(err, service.ErrReplaceSameModule):
		writeError(w, http.StatusBadRequest, "same_module", err.Error())
	default:
		s.logger.Printf("admin %s: %v", op, err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to "+op)
	}
}

// decodeStrict decodes a JSON body and rejects unknown fields, so a field the
// server would ignore (such as an unenforced time_restriction) is an error,
// not a silent no-op.
func decodeStrict(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func (s *Server) handleAdminCommissionModule(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	var req types.CommissionModuleRequest
	if !decodeStrict(w, r, &req) {
		return
	}

	info, err := s.adminService.CommissionModule(r.Context(), moduleID, req, actorOf(r))
	if err != nil {
		s.writeModuleError(w, "commission module", err)
		return
	}

	s.logger.Printf("admin: commissioned module %q", info.ModuleID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "module": info})
}

func (s *Server) handleAdminUpdateModuleDetails(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	var req types.UpdateModuleDetailsRequest
	if !decodeStrict(w, r, &req) {
		return
	}

	info, err := s.adminService.UpdateModuleDetails(r.Context(), moduleID, req, actorOf(r))
	if err != nil {
		s.writeModuleError(w, "update module details", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "module": info})
}

// replaceModuleRequest is the body of POST /admin/v1/modules/{id}/replace.
type replaceModuleRequest struct {
	NewModuleID string `json:"new_module_id"`
}

func (s *Server) handleAdminReplaceModule(w http.ResponseWriter, r *http.Request) {
	oldID := r.PathValue("module_id")
	var req replaceModuleRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	info, err := s.adminService.ReplaceModule(r.Context(), oldID, req.NewModuleID, actorOf(r))
	if err != nil {
		s.writeModuleError(w, "replace module", err)
		return
	}
	s.logger.Printf("admin: replaced module %q with %q", oldID, info.ModuleID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "replaced_module_id": oldID, "module": info})
}

func (s *Server) handleAdminRevokeModule(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	if err := s.adminService.RevokeModule(r.Context(), moduleID, actorOf(r)); err != nil {
		s.writeModuleError(w, "revoke module", err)
		return
	}

	s.logger.Printf("admin: revoked module %q", moduleID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "module_id": moduleID, "status": "revoked"})
}

// ── Doors ───────────────────────────────────────────────────────────────────

func (s *Server) handleAdminListDoors(w http.ResponseWriter, r *http.Request) {
	doors, err := s.adminService.ListDoors(r.Context())
	if err != nil {
		s.logger.Printf("admin list doors: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list doors")
		return
	}
	if doors == nil {
		doors = []types.DoorInfo{}
	}
	writeJSON(w, http.StatusOK, types.ListDoorsResponse{OK: true, Doors: doors})
}

func (s *Server) handleAdminRegisterDoor(w http.ResponseWriter, r *http.Request) {
	var req types.RegisterDoorRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}

	info, err := s.adminService.RegisterDoor(r.Context(), req, actorOf(r))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDoorIDRequired), errors.Is(err, service.ErrDoorNameRequired):
			writeError(w, http.StatusBadRequest, "validation_error", err.Error())
		case errors.Is(err, service.ErrDoorIDTaken):
			writeError(w, http.StatusConflict, "door_id_taken", err.Error())
		default:
			s.logger.Printf("admin register door: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to register door")
		}
		return
	}

	s.logger.Printf("admin: registered door %q", info.DoorID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "door": info})
}

func (s *Server) handleAdminGetDoor(w http.ResponseWriter, r *http.Request) {
	info, err := s.adminService.GetDoor(r.Context(), r.PathValue("door_id"))
	if err != nil {
		if errors.Is(err, service.ErrDoorNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "door not found")
			return
		}
		s.logger.Printf("admin get door: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to get door")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "door": info})
}

func (s *Server) handleAdminRetireDoor(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	n, err := s.adminService.RetireDoor(r.Context(), doorID, actorOf(r))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDoorNotFound):
			writeError(w, http.StatusNotFound, "not_found", "door not found")
		case errors.Is(err, service.ErrDoorRetired):
			writeError(w, http.StatusConflict, "door_retired", err.Error())
		case errors.Is(err, service.ErrDoorHasActiveModules):
			writeError(w, http.StatusConflict, "door_has_active_modules", "revoke the door's active modules before retiring it")
		default:
			s.logger.Printf("admin retire door: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to retire door")
		}
		return
	}

	s.logger.Printf("admin: retired door %q (%d grants revoked)", doorID, n)
	writeJSON(w, http.StatusOK, types.RetireDoorResponse{OK: true, DoorID: doorID, RevokedGrants: n})
}

// ── System health ────────────────────────────────────────────────────────────

func (s *Server) handleAdminHealth(w http.ResponseWriter, r *http.Request) {
	audit := s.accessService.AuditHealth()
	failures := s.deviceAuthMonitor.Snapshot()
	if failures == nil {
		failures = []service.DeviceAuthFailure{}
	}
	integrity := s.integrityMonitor.Snapshot()
	body := map[string]any{
		// Any contradictory record since the server started is a fault that
		// needs a look (audit Q6), so it holds ok false until a restart.
		"ok":        audit.ConsecutiveFailures == 0 && integrity.Errors == 0,
		"audit":     audit,
		"integrity": integrity,
		// Modules whose requests failed HMAC verification, most recent
		// first. Ids are as claimed by the (unauthenticated) requests.
		"device_auth_failures": failures,
	}
	// The log archive's thresholds and backlog, and the last nightly run, so
	// a run that keeps failing or a backlog that keeps growing shows here.
	if v := s.logArchiveView(r); v != nil {
		body["log_archive"] = v
	}
	if lr := s.lastRun(); lr != nil {
		body["last_nightly_run"] = lastRunJSON{
			Started: lr.Started.Format(time.RFC3339), Finished: lr.Finished.Format(time.RFC3339),
			Incomplete: lr.Incomplete, Results: lr.Results,
		}
	}
	writeJSON(w, http.StatusOK, body)
}
