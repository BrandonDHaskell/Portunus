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
// A member is granted a physical door, never a module, so replacing the
// module on a door changes nobody's access.

func grantActorFrom(r *http.Request) service.GrantActor {
	if sess := sessionFromContext(r.Context()); sess != nil {
		return service.GrantActor{
			AdminUUID:  sess.AdminUUID,
			MemberUUID: sess.MemberUUID,
			Perms:      sess.Permissions,
		}
	}
	return service.GrantActor{}
}

func (s *Server) handleAdminGrantDoorAuthorization(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")

	var req types.GrantAuthorizationRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	if req.MemberUUID == "" {
		writeError(w, http.StatusBadRequest, "missing_member_uuid", "member_uuid is required")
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

	actor := grantActorFrom(r)
	if err := s.doorAuthService.GrantAuthorization(r.Context(), actor, req.MemberUUID, doorID, expiresAt); err != nil {
		switch {
		case errors.Is(err, service.ErrAuthorizationAlreadyExists):
			writeError(w, http.StatusConflict, "authorization_exists", "an active authorization already exists for this member and door")
		case errors.Is(err, service.ErrGrantOutOfScope):
			writeError(w, http.StatusForbidden, "grant_out_of_scope", "actor's linked member does not hold access to this door")
		case errors.Is(err, service.ErrMemberInactive):
			writeError(w, http.StatusConflict, "member_inactive", err.Error())
		case errors.Is(err, service.ErrMemberArchived):
			writeError(w, http.StatusConflict, "member_archived", err.Error())
		case errors.Is(err, service.ErrMemberNotFound):
			writeError(w, http.StatusNotFound, "not_found", "member not found")
		case errors.Is(err, service.ErrDoorNotFound):
			writeError(w, http.StatusNotFound, "door_not_found", "door not found")
		case errors.Is(err, service.ErrDoorRetired):
			writeError(w, http.StatusConflict, "door_retired", err.Error())
		case errors.Is(err, service.ErrMemberUUIDRequired):
			writeError(w, http.StatusBadRequest, "missing_member_uuid", err.Error())
		case errors.Is(err, service.ErrDoorIDRequired):
			writeError(w, http.StatusBadRequest, "missing_door_id", err.Error())
		default:
			s.logger.Printf("admin grant door authorization: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to grant authorization")
		}
		return
	}

	s.logger.Printf("admin: granted authorization member=%s door=%s by=%s", req.MemberUUID, doorID, actor.AdminUUID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "member_uuid": req.MemberUUID, "door_id": doorID})
}

func (s *Server) handleAdminRevokeDoorAuthorization(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	memberUUID := r.PathValue("member_uuid")

	actor := grantActorFrom(r)
	if err := s.doorAuthService.RevokeAuthorization(r.Context(), actor, memberUUID, doorID); err != nil {
		switch {
		case errors.Is(err, service.ErrAuthorizationNotFound):
			writeError(w, http.StatusNotFound, "not_found", "no active authorization found for this member and door")
		case errors.Is(err, service.ErrGrantOutOfScope):
			writeError(w, http.StatusForbidden, "grant_out_of_scope", "actor's linked member does not hold access to this door")
		default:
			s.logger.Printf("admin revoke door authorization: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to revoke authorization")
		}
		return
	}

	s.logger.Printf("admin: revoked authorization member=%s door=%s by=%s", memberUUID, doorID, actor.AdminUUID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "member_uuid": memberUUID, "door_id": doorID, "status": "revoked"})
}

func (s *Server) handleAdminListAuthorizationsByDoor(w http.ResponseWriter, r *http.Request) {
	recs, err := s.doorAuthService.ListByDoor(r.Context(), r.PathValue("door_id"))
	if err != nil {
		s.logger.Printf("admin list authorizations by door: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list authorizations")
		return
	}
	writeJSON(w, http.StatusOK, types.ListDoorAuthorizationsResponse{OK: true, Authorizations: doorAuthInfos(recs)})
}

func (s *Server) handleAdminListAuthorizationsByMember(w http.ResponseWriter, r *http.Request) {
	recs, err := s.doorAuthService.ListByMember(r.Context(), r.PathValue("member_uuid"))
	if err != nil {
		s.logger.Printf("admin list authorizations by member: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list authorizations")
		return
	}
	writeJSON(w, http.StatusOK, types.ListDoorAuthorizationsResponse{OK: true, Authorizations: doorAuthInfos(recs)})
}

// ── helpers ──────────────────────────────────────────────────────────────────

func doorAuthInfos(recs []store.DoorAuthorizationRecord) []types.DoorAuthorizationInfo {
	infos := make([]types.DoorAuthorizationInfo, len(recs))
	for i := range recs {
		infos[i] = doorAuthRecordToInfo(&recs[i])
	}
	return infos
}

func doorAuthRecordToInfo(rec *store.DoorAuthorizationRecord) types.DoorAuthorizationInfo {
	info := types.DoorAuthorizationInfo{
		AuthorizationID: rec.AuthorizationID,
		MemberUUID:      rec.MemberUUID,
		DoorID:          rec.DoorID,
		GrantedAt:       rec.GrantedAt.Format(time.RFC3339),
		GrantedByUUID:   rec.GrantedByUUID,
		RevokedByUUID:   rec.RevokedByUUID,
		RevokedReason:   string(rec.RevokedReason),
	}
	if rec.ExpiresAt != nil {
		info.ExpiresAt = rec.ExpiresAt.Format(time.RFC3339)
	}
	if rec.RevokedAt != nil {
		info.RevokedAt = rec.RevokedAt.Format(time.RFC3339)
	}
	return info
}
