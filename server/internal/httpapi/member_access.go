package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ── Members ──────────────────────────────────────────────────────────────────

func (s *Server) handleAdminListMembers(w http.ResponseWriter, r *http.Request) {
	members, err := s.memberAccessService.ListMembers(r.Context())
	if err != nil {
		s.logger.Printf("admin list members: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list members")
		return
	}
	infos := make([]types.MemberInfo, len(members))
	for i := range members {
		infos[i] = memberRecordToInfo(&members[i])
	}
	writeJSON(w, http.StatusOK, types.ListMembersResponse{OK: true, Members: infos})
}

func (s *Server) handleAdminListPendingAuthorizations(w http.ResponseWriter, r *http.Request) {
	members, err := s.memberAccessService.ListPendingAuthorizations(r.Context())
	if err != nil {
		s.logger.Printf("admin list pending authorizations: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to list pending authorizations")
		return
	}
	infos := make([]types.MemberInfo, len(members))
	for i := range members {
		infos[i] = memberRecordToInfo(&members[i])
	}
	writeJSON(w, http.StatusOK, types.ListPendingAuthorizationsResponse{OK: true, Members: infos})
}

func (s *Server) handleAdminGetMember(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if memberUUID == "" {
		writeError(w, http.StatusBadRequest, "missing_member_uuid", "member_uuid path parameter is required")
		return
	}
	rec, err := s.memberAccessService.GetMember(r.Context(), memberUUID)
	if err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "member not found")
			return
		}
		s.logger.Printf("admin get member: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to get member")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "member": memberRecordToInfo(rec)})
}

func (s *Server) handleAdminProvisionMember(w http.ResponseWriter, r *http.Request) {
	var req types.ProvisionMemberRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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

	sess := sessionFromContext(r.Context())
	createdByUUID := ""
	if sess != nil {
		createdByUUID = sess.AdminUUID
	}

	rec, err := s.memberAccessService.ProvisionMember(r.Context(), createdByUUID, expiresAt, req.InactivityLimitDays)
	if err != nil {
		s.logger.Printf("admin provision member: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to provision member")
		return
	}

	s.logger.Printf("admin: provisioned member uuid=%s", rec.UUID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "member": memberRecordToInfo(rec)})
}

func (s *Server) handleAdminApprovePending(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if memberUUID == "" {
		writeError(w, http.StatusBadRequest, "missing_member_uuid", "member_uuid path parameter is required")
		return
	}

	var req types.ApprovePendingRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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

	sess := sessionFromContext(r.Context())
	approvedByUUID := ""
	if sess != nil {
		approvedByUUID = sess.AdminUUID
	}

	if err := s.memberAccessService.ApprovePending(r.Context(), memberUUID, approvedByUUID, expiresAt, req.InactivityLimitDays); err != nil {
		switch {
		case errors.Is(err, service.ErrMemberNotFound):
			writeError(w, http.StatusNotFound, "not_found", "member not found")
		case errors.Is(err, service.ErrMemberNotPending):
			writeError(w, http.StatusConflict, "not_pending", "member is not pending authorization")
		case errors.Is(err, service.ErrInactivityLimitRequired):
			writeError(w, http.StatusBadRequest, "missing_inactivity_limit", err.Error())
		default:
			s.logger.Printf("admin approve pending: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to approve member")
		}
		return
	}

	s.logger.Printf("admin: approved pending member %s by %s", memberUUID, approvedByUUID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "member_uuid": memberUUID})
}

func (s *Server) handleAdminAttachCredential(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if memberUUID == "" {
		writeError(w, http.StatusBadRequest, "missing_member_uuid", "member_uuid path parameter is required")
		return
	}

	var req types.AttachCredentialRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}

	credHash, err := s.credentialHashFromUID(req.CredentialID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_credential_id", "credential_id must be colon-separated hex, e.g. 04:A3:2B:1C")
		return
	}

	if err := s.memberAccessService.AttachCredential(r.Context(), memberUUID, credHash, actorOf(r)); err != nil {
		switch {
		case errors.Is(err, service.ErrMemberNotFound):
			writeError(w, http.StatusNotFound, "not_found", "member not found")
		case errors.Is(err, service.ErrDuplicateCredentialActive):
			writeError(w, http.StatusConflict, "duplicate_credential_active", "credential is already assigned to an active member")
		case errors.Is(err, service.ErrDuplicateCredentialPending):
			writeError(w, http.StatusConflict, "duplicate_credential_pending", "credential is already attached to a pending member — resolve the pending record first")
		case errors.Is(err, service.ErrDuplicateCredentialInactive):
			writeError(w, http.StatusConflict, "duplicate_credential_inactive", "credential belongs to an expired or archived member — archive and re-provision if intentional")
		default:
			s.logger.Printf("admin attach credential: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to attach credential")
		}
		return
	}

	s.logger.Printf("admin: attached credential to member %s", memberUUID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "member_uuid": memberUUID})
}

func (s *Server) handleAdminDisableMember(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if memberUUID == "" {
		writeError(w, http.StatusBadRequest, "missing_member_uuid", "member_uuid path parameter is required")
		return
	}
	if err := s.memberAccessService.Disable(r.Context(), memberUUID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "member not found")
			return
		}
		s.logger.Printf("admin disable member: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to disable member")
		return
	}
	s.logger.Printf("admin: disabled member %s", memberUUID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "member_uuid": memberUUID, "enabled": false})
}

func (s *Server) handleAdminArchiveMember(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if memberUUID == "" {
		writeError(w, http.StatusBadRequest, "missing_member_uuid", "member_uuid path parameter is required")
		return
	}

	// clear_label=true also clears the member's label (personal data).
	var clearLabel bool
	switch r.URL.Query().Get("clear_label") {
	case "", "false":
	case "true":
		clearLabel = true
	default:
		writeError(w, http.StatusBadRequest, "invalid_clear_label", "clear_label must be true or false")
		return
	}

	sess := sessionFromContext(r.Context())
	archivedByUUID := ""
	if sess != nil {
		archivedByUUID = sess.AdminUUID
	}

	doors, err := s.memberAccessService.Archive(r.Context(), memberUUID, archivedByUUID, clearLabel)
	if err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "member not found")
			return
		}
		s.logger.Printf("admin archive member: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to archive member")
		return
	}
	s.logger.Printf("admin: archived member %s by %s", memberUUID, archivedByUUID)
	if doors == nil {
		doors = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "member_uuid": memberUUID, "status": "archived",
		"revoked_grants": len(doors), "revoked_doors": doors,
	})
}

// ── helpers ──────────────────────────────────────────────────────────────────

// memberLabels maps each labeled member's UUID to its label.
func memberLabels(recs []store.MemberAccessRecord) map[string]string {
	out := map[string]string{}
	for _, r := range recs {
		if r.Label != "" {
			out[r.UUID] = r.Label
		}
	}
	return out
}

func memberRecordToInfo(rec *store.MemberAccessRecord) types.MemberInfo {
	info := types.MemberInfo{
		UUID:                rec.UUID,
		Label:               rec.Label,
		Status:              string(rec.Status),
		Enabled:             rec.Enabled,
		ProvisioningStatus:  string(rec.ProvisioningStatus),
		CreatedAt:           rec.CreatedAt.Format(time.RFC3339),
		CreatedByUUID:       rec.CreatedByUUID,
		InactivityLimitDays: rec.InactivityLimitDays,
	}
	// Expose only an 8-byte (16 hex char) prefix of the hash — enough to
	// cross-reference without exposing the full value.
	if len(rec.CredentialHash) > 0 {
		info.CredentialHash = hex.EncodeToString(rec.CredentialHash[:8]) + "…"
	}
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
	return info
}

// credentialHashFromUID is the only way an admin path turns a typed UID into a
// stored credential hash. Both the REST and UI attach handlers go through it so
// they cannot drift from the door lookup in AccessService.Decide (hazard #1).
func (s *Server) credentialHashFromUID(credentialID string) ([]byte, error) {
	rawUID, err := service.ParseCredentialUID(credentialID)
	if err != nil {
		return nil, err
	}
	return service.HashCredentialID(rawUID, s.credentialHashSecret), nil
}
