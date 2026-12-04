package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ── Credentials ──────────────────────────────────────────────────────────────────

func (s *Server) handleAdminListCredentials(w http.ResponseWriter, r *http.Request) {
	credentials, err := s.credentialService.ListCredentials(r.Context())
	if err != nil {
		s.logger.Printf("admin list credentials: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list credentials")
		return
	}
	infos := make([]types.CredentialInfo, len(credentials))
	for i := range credentials {
		infos[i] = credentialRecordToInfo(&credentials[i])
	}
	writeJSON(w, http.StatusOK, types.ListCredentialsResponse{OK: true, Credentials: infos})
}

func (s *Server) handleAdminListPendingAuthorizations(w http.ResponseWriter, r *http.Request) {
	credentials, err := s.credentialService.ListCreated(r.Context())
	if err != nil {
		s.logger.Printf("admin list credentials waiting for a door: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list credentials waiting for a door")
		return
	}
	infos := make([]types.CredentialInfo, len(credentials))
	for i := range credentials {
		infos[i] = credentialRecordToInfo(&credentials[i])
	}
	writeJSON(w, http.StatusOK, types.ListPendingAuthorizationsResponse{OK: true, Credentials: infos})
}

func (s *Server) handleAdminGetCredential(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if credentialID == "" {
		writeError(w, http.StatusBadRequest, "missing_credential_uuid", "credential_id path parameter is required")
		return
	}
	rec, err := s.credentialService.GetCredential(r.Context(), credentialID)
	if err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "credential not found")
			return
		}
		s.logger.Printf("admin get credential: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to get credential")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credential": credentialRecordToInfo(rec)})
}

func (s *Server) handleAdminEnrollCredential(w http.ResponseWriter, r *http.Request) {
	var req types.EnrollCredentialRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}

	credHash, err := s.credentialHashFromUID(req.CardUID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_card_uid", "card_uid must be colon-separated hex, e.g. 04:A3:2B:1C")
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

	rec, err := s.credentialService.Enroll(r.Context(), actorOf(r), credHash, expiresAt, req.InactivityLimitDays)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDuplicateCredentialActive):
			writeError(w, http.StatusConflict, "duplicate_credential_active", "credential is already enrolled and active")
		case errors.Is(err, service.ErrDuplicateCredentialPending):
			writeError(w, http.StatusConflict, "duplicate_credential_pending", "credential is already enrolled and has not scanned yet")
		case errors.Is(err, service.ErrDuplicateCredentialInactive):
			writeError(w, http.StatusConflict, "duplicate_credential_inactive", "credential is inactive or archived: reactivate or restore it instead")
		default:
			s.logger.Printf("admin enroll credential: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to enroll credential")
		}
		return
	}

	s.logger.Printf("admin: enrolled credential uuid=%s", rec.CredentialID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "credential": credentialRecordToInfo(rec)})
}

func (s *Server) handleAdminDisableCredential(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if credentialID == "" {
		writeError(w, http.StatusBadRequest, "missing_credential_uuid", "credential_id path parameter is required")
		return
	}
	if err := s.credentialService.Disable(r.Context(), credentialID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "credential not found")
			return
		}
		s.logger.Printf("admin disable credential: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to disable credential")
		return
	}
	s.logger.Printf("admin: disabled credential %s", credentialID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credential_id": credentialID, "enabled": false})
}

func (s *Server) handleAdminArchiveCredential(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if credentialID == "" {
		writeError(w, http.StatusBadRequest, "missing_credential_uuid", "credential_id path parameter is required")
		return
	}

	sess := sessionFromContext(r.Context())
	archivedByUUID := ""
	if sess != nil {
		archivedByUUID = sess.AdminUUID
	}

	doors, err := s.credentialService.Archive(r.Context(), credentialID, archivedByUUID)
	if err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "credential not found")
			return
		}
		s.logger.Printf("admin archive credential: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to archive credential")
		return
	}
	s.logger.Printf("admin: archived credential %s by %s", credentialID, archivedByUUID)
	if doors == nil {
		doors = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "credential_id": credentialID, "status": "archived",
		"revoked_grants": len(doors), "revoked_doors": doors,
	})
}

// ── helpers ──────────────────────────────────────────────────────────────────

func credentialRecordToInfo(rec *store.CredentialRecord) types.CredentialInfo {
	info := types.CredentialInfo{
		CredentialID:        rec.CredentialID,
		State:               string(rec.State),
		InactiveReason:      string(rec.InactiveReason),
		StateChangedAt:      rec.StateChangedAt.Format(time.RFC3339),
		Enabled:             rec.Enabled,
		CreatedAt:           rec.CreatedAt.Format(time.RFC3339),
		CreatedByUUID:       rec.CreatedByUUID,
		InactivityLimitDays: rec.InactivityLimitDays,
	}
	// Expose only an 8-byte (16 hex char) prefix of the hash — enough to
	// cross-reference without exposing the full value.
	if rec.ExpiresAt != nil {
		info.ExpiresAt = rec.ExpiresAt.Format(time.RFC3339)
	}
	if rec.ActivatedAt != nil {
		info.ActivatedAt = rec.ActivatedAt.Format(time.RFC3339)
	}
	if rec.LastAccessAt != nil {
		info.LastAccessAt = rec.LastAccessAt.Format(time.RFC3339)
	}
	if rec.ArchivedAt != nil {
		info.ArchivedAt = rec.ArchivedAt.Format(time.RFC3339)
		info.ArchivedByUUID = rec.ArchivedByUUID
	}
	info.SponsoredByCredentialID, info.EnrolledAtModuleID = rec.SponsoredByCredentialID, rec.EnrolledAtModuleID
	if rec.RestoredAt != nil {
		info.RestoredAt = rec.RestoredAt.Format(time.RFC3339)
		info.RestoredByUUID = rec.RestoredByUUID
	}
	return info
}

// credentialHashFromUID is the only way an admin path turns a typed UID into a
// stored credential hash. Both the REST and UI attach handlers go through it so
// they cannot drift from the door lookup in AccessService.Decide (hazard #1).
func (s *Server) credentialHashFromUID(cardUID string) ([]byte, error) {
	rawUID, err := service.ParseCardUID(cardUID)
	if err != nil {
		return nil, err
	}
	return service.HashCardUID(rawUID, s.credentialHashSecret), nil
}

// reactivateRequest is the body of POST /admin/v1/credentials/{credential_id}/reactivate.
// Both fields are optional; a credential whose expiry has passed needs one.
type reactivateRequest struct {
	ExpiresAt string `json:"expires_at,omitempty"` // RFC 3339
	NoExpiry  bool   `json:"no_expiry,omitempty"`
}

// handleAdminReactivateCredential handles POST /admin/v1/credentials/{credential_id}/reactivate.
func (s *Server) handleAdminReactivateCredential(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	var req reactivateRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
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

	err := s.credentialService.Reactivate(r.Context(), credentialID, actorOf(r), expiresAt, req.NoExpiry)
	if err != nil {
		writeCredentialLifecycleError(w, s, "reactivate credential", err)
		return
	}
	rec, err := s.credentialService.GetCredential(r.Context(), credentialID)
	if err != nil {
		s.logger.Printf("admin reactivate credential: reload: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "credential reactivated but could not be reloaded")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credential": credentialRecordToInfo(rec)})
}

// handleAdminRestoreCredential handles POST /admin/v1/credentials/{credential_id}/restore.
func (s *Server) handleAdminRestoreCredential(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	res, err := s.credentialService.Restore(r.Context(), credentialID, actorOf(r))
	if err != nil {
		writeCredentialLifecycleError(w, s, "restore credential", err)
		return
	}
	skipped := make([]map[string]string, 0, len(res.Skipped))
	for _, sk := range res.Skipped {
		skipped = append(skipped, map[string]string{"door_id": sk.DoorID, "reason": sk.Why})
	}
	restored := res.Restored
	if restored == nil {
		restored = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "credential_id": credentialID, "state": string(res.State),
		"restored_doors": restored, "skipped_doors": skipped,
	})
}

// handleAdminActivateCredential handles POST /admin/v1/credentials/{credential_id}/activate.
func (s *Server) handleAdminActivateCredential(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if err := s.credentialService.Activate(r.Context(), credentialID, actorOf(r)); err != nil {
		writeCredentialLifecycleError(w, s, "activate credential", err)
		return
	}
	rec, err := s.credentialService.GetCredential(r.Context(), credentialID)
	if err != nil {
		s.logger.Printf("admin activate credential: reload: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "credential activated but could not be reloaded")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "credential": credentialRecordToInfo(rec)})
}

// writeCredentialLifecycleError maps an activate, reactivate or restore error to its REST status.
func writeCredentialLifecycleError(w http.ResponseWriter, s *Server, op string, err error) {
	switch {
	case errors.Is(err, service.ErrCredentialNotFound), errors.Is(err, service.ErrCredentialUUIDRequired):
		writeError(w, http.StatusNotFound, "not_found", "credential not found")
	case errors.Is(err, service.ErrCredentialNotInactive):
		writeError(w, http.StatusConflict, "credential_not_inactive", err.Error())
	case errors.Is(err, service.ErrCredentialNotArchived):
		writeError(w, http.StatusConflict, "credential_not_archived", err.Error())
	case errors.Is(err, service.ErrCredentialNotPending):
		writeError(w, http.StatusConflict, "credential_not_pending", err.Error())
	case errors.Is(err, service.ErrCredentialNoActiveDoor):
		writeError(w, http.StatusConflict, "credential_no_active_door", err.Error())
	case errors.Is(err, service.ErrNewExpiryRequired):
		writeError(w, http.StatusBadRequest, "new_expiry_required", err.Error())
	case errors.Is(err, service.ErrExpiryInPast):
		writeError(w, http.StatusBadRequest, "expiry_in_past", err.Error())
	case errors.Is(err, service.ErrExpiryConflict):
		writeError(w, http.StatusBadRequest, "expiry_conflict", err.Error())
	default:
		s.logger.Printf("admin %s: %v", op, err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to "+op)
	}
}
