package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ── Door Authorizations ───────────────────────────────────────────────────────
//
// A credential is granted a physical door, never a module, so replacing the
// module on a door changes nobody's access.

func grantActorFrom(r *http.Request) service.GrantActor {
	if sess := sessionFromContext(r.Context()); sess != nil {
		return service.GrantActor{
			AdminUUID: sess.AdminUUID,
			Perms:     sess.Permissions,
		}
	}
	return service.GrantActor{}
}

func (s *Server) handleAdminGrantDoorGrant(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")

	var req types.GrantAuthorizationRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	if req.CredentialID == "" {
		writeError(w, http.StatusBadRequest, "missing_credential_id", "credential_id is required")
		return
	}

	var expiresAt *time.Time
	if req.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_expires_at", "expires_at must be RFC 3339")
			return
		}
		u := t.UTC()
		expiresAt = &u
	}

	sched, err := scheduleFromAPI(req.Schedule)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_schedule", err.Error())
		return
	}

	actor := grantActorFrom(r)
	if err := s.doorGrantService.GrantAuthorization(r.Context(), actor, req.CredentialID, doorID, expiresAt, sched); err != nil {
		switch {
		case errors.Is(err, service.ErrAuthorizationAlreadyExists):
			writeError(w, http.StatusConflict, "authorization_exists", "an active authorization already exists for this credential and door")
		case errors.Is(err, service.ErrGrantOutOfScope):
			writeError(w, http.StatusForbidden, "grant_out_of_scope", "insufficient permissions for door access changes")
		case errors.Is(err, service.ErrCredentialInactive):
			writeError(w, http.StatusConflict, "credential_inactive", err.Error())
		case errors.Is(err, service.ErrCredentialArchived):
			writeError(w, http.StatusConflict, "credential_archived", err.Error())
		case errors.Is(err, service.ErrCredentialNotFound):
			writeError(w, http.StatusNotFound, "not_found", "credential not found")
		case errors.Is(err, service.ErrDoorNotFound):
			writeError(w, http.StatusNotFound, "door_not_found", "door not found")
		case errors.Is(err, service.ErrDoorRetired):
			writeError(w, http.StatusConflict, "door_retired", err.Error())
		case errors.Is(err, service.ErrCredentialIDRequired):
			writeError(w, http.StatusBadRequest, "missing_credential_id", err.Error())
		case errors.Is(err, service.ErrDoorIDRequired):
			writeError(w, http.StatusBadRequest, "missing_door_id", err.Error())
		default:
			s.logger.Printf("admin grant door authorization: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to grant authorization")
		}
		return
	}

	s.logger.Printf("admin: granted authorization credential=%s door=%s by=%s", req.CredentialID, doorID, actor.AdminUUID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "credential_id": req.CredentialID, "door_id": doorID})
}

// handleAdminSetGrantSchedule replaces the schedule on an active grant.
func (s *Server) handleAdminSetGrantSchedule(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	credentialID := r.PathValue("credential_id")

	var req types.Schedule
	if !decodeStrict(w, r, &req) {
		return
	}
	sched, err := scheduleFromAPI(&req)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_schedule", err.Error())
		return
	}
	actor := grantActorFrom(r)
	if err := s.doorGrantService.SetSchedule(r.Context(), actor, credentialID, doorID, sched); err != nil {
		switch {
		case errors.Is(err, service.ErrAuthorizationNotFound):
			writeError(w, http.StatusNotFound, "not_found", "no active grant for this credential and door")
		case errors.Is(err, service.ErrGrantOutOfScope):
			writeError(w, http.StatusForbidden, "grant_out_of_scope", "insufficient permissions for door access changes")
		default:
			s.logger.Printf("admin set grant schedule: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to set the schedule")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credential_id": credentialID, "door_id": doorID, "schedule": scheduleToAPI(sched)})
}

func (s *Server) handleAdminRevokeDoorGrant(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	credentialID := r.PathValue("credential_id")

	actor := grantActorFrom(r)
	if err := s.doorGrantService.RevokeAuthorization(r.Context(), actor, credentialID, doorID); err != nil {
		switch {
		case errors.Is(err, service.ErrAuthorizationNotFound):
			writeError(w, http.StatusNotFound, "not_found", "no active authorization found for this credential and door")
		case errors.Is(err, service.ErrGrantOutOfScope):
			writeError(w, http.StatusForbidden, "grant_out_of_scope", "insufficient permissions for door access changes")
		default:
			s.logger.Printf("admin revoke door authorization: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to revoke authorization")
		}
		return
	}

	s.logger.Printf("admin: revoked authorization credential=%s door=%s by=%s", credentialID, doorID, actor.AdminUUID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credential_id": credentialID, "door_id": doorID, "status": "revoked"})
}

func (s *Server) handleAdminListAuthorizationsByDoor(w http.ResponseWriter, r *http.Request) {
	recs, err := s.doorGrantService.ListByDoor(r.Context(), r.PathValue("door_id"))
	if err != nil {
		s.logger.Printf("admin list authorizations by door: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list authorizations")
		return
	}
	writeJSON(w, http.StatusOK, types.ListDoorGrantsResponse{OK: true, Authorizations: doorGrantInfos(recs)})
}

func (s *Server) handleAdminListAuthorizationsByCredential(w http.ResponseWriter, r *http.Request) {
	recs, err := s.doorGrantService.ListByCredential(r.Context(), r.PathValue("credential_id"))
	if err != nil {
		s.logger.Printf("admin list authorizations by credential: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list authorizations")
		return
	}
	writeJSON(w, http.StatusOK, types.ListDoorGrantsResponse{OK: true, Authorizations: doorGrantInfos(recs)})
}

// ── helpers ──────────────────────────────────────────────────────────────────

func doorGrantInfos(recs []store.DoorGrantRecord) []types.DoorGrantInfo {
	infos := make([]types.DoorGrantInfo, len(recs))
	for i := range recs {
		infos[i] = doorGrantRecordToInfo(&recs[i])
	}
	return infos
}

func doorGrantRecordToInfo(rec *store.DoorGrantRecord) types.DoorGrantInfo {
	info := types.DoorGrantInfo{
		GrantID:               rec.GrantID,
		CredentialID:          rec.CredentialID,
		DoorID:                rec.DoorID,
		GrantedAt:             rec.GrantedAt.Format(time.RFC3339),
		GrantedByUUID:         rec.GrantedByUUID,
		GrantedByCredentialID: rec.GrantedByCredentialID,
		RevokedByUUID:         rec.RevokedByUUID,
		RevokedReason:         string(rec.RevokedReason),
		Schedule:              scheduleToAPI(rec.Schedule),
	}
	if rec.ExpiresAt != nil {
		info.ExpiresAt = rec.ExpiresAt.Format(time.RFC3339)
	}
	if rec.RevokedAt != nil {
		info.RevokedAt = rec.RevokedAt.Format(time.RFC3339)
	}
	return info
}
