package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/schedule"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ── List ─────────────────────────────────────────────────────────────────────

// handleUICredentialsPending serves GET /admin/ui/credentials/pending: the credentials
// waiting for a door (state created), oldest first.
func (s *Server) handleUICredentialsPending(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "credentials")

	recs, err := s.credentialService.ListCreated(r.Context())
	if err != nil {
		s.logger.Printf("ui list credentials waiting for a door: %v", err)
		d.Flash = "Failed to load the credentials waiting for a door."
		d.FlashType = "error"
	} else {
		d.Credentials = credentialRecsToInfos(recs)
	}

	render.render(w, "credentials_pending", d)
}

// ── Detail ────────────────────────────────────────────────────────────────────

// handleUICredentialsDetail serves GET /admin/ui/credentials/{credential_id}.
func (s *Server) handleUICredentialsDetail(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	d := newUIPageData(r, "credentials")

	rec, err := s.credentialService.GetCredential(r.Context(), credentialID)
	if err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get credential: %v", err)
		flashRedirect(w, r, "/admin/ui/credentials", "Failed to load credential.", "error")
		return
	}
	info := credentialRecordToInfo(rec)
	d.Credential = &info

	// Door authorizations for this credential.
	authRecs, err := s.doorGrantService.ListByCredential(r.Context(), credentialID)
	if err != nil {
		s.logger.Printf("ui list authorizations for credential %s: %v", credentialID, err)
	} else {
		d.Authorizations = doorGrantInfos(authRecs)
		for _, a := range d.Authorizations {
			if a.RevokedAt == "" {
				d.ActiveGrantDoors = append(d.ActiveGrantDoors, a.DoorID)
			}
		}
	}

	// Doors in service — used by the grant-authorization form.
	if s.adminService != nil {
		d.Doors = s.activeDoors(r)
	}

	// Recent door decisions about this credential, by credential rather than by
	// card so a reissued card keeps its history; only for sessions that may
	// read the access log.
	d.Activity = s.recentActivity(r.Context(), r, "credential", credentialID)
	d.History = s.history(r.Context(), r, "credential", credentialID)

	render.render(w, "credentials_detail", d)
}

// ── Provision ─────────────────────────────────────────────────────────────────

// handleUICredentialsNew serves GET /admin/ui/credentials/new.
func (s *Server) handleUICredentialsNew(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "credentials")
	render.render(w, "credentials_provision", d)
}

// handleUICredentialsCreate handles POST /admin/ui/credentials: enrolls a card.
func (s *Server) handleUICredentialsCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/credentials/new", "Invalid form submission.", "error")
		return
	}

	credHash, err := s.credentialHashFromUID(r.FormValue("card_uid"))
	if err != nil {
		flashRedirect(w, r, "/admin/ui/credentials/new", "Invalid card UID: use colon-separated hex, e.g. 04:A3:2B:1C.", "error")
		return
	}

	var expiresAt *time.Time
	if v := r.FormValue("expires_at"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			flashRedirect(w, r, "/admin/ui/credentials/new", "Invalid expiry date format (use YYYY-MM-DD).", "error")
			return
		}
		u := t.UTC()
		expiresAt = &u
	}

	var inactivityDays *int
	if v := r.FormValue("inactivity_limit_days"); v != "" {
		var n int
		if _, err := parseIntFormValue(v, &n); err != nil || n < 1 {
			flashRedirect(w, r, "/admin/ui/credentials/new", "Inactivity limit must be a positive number.", "error")
			return
		}
		inactivityDays = &n
	}

	rec, err := s.credentialService.Enroll(r.Context(), actorOf(r), credHash, expiresAt, inactivityDays)
	if err != nil {
		msg := "Failed to enroll the card."
		switch {
		case errors.Is(err, service.ErrDuplicateCredentialActive):
			msg = "That card is already enrolled and active."
		case errors.Is(err, service.ErrDuplicateCredentialPending):
			msg = "That card is already enrolled and has not scanned yet."
		case errors.Is(err, service.ErrDuplicateCredentialInactive):
			msg = "That card is inactive or archived. Reactivate or restore it instead."
		default:
			s.logger.Printf("ui enroll credential: %v", err)
		}
		flashRedirect(w, r, "/admin/ui/credentials/new", msg, "error")
		return
	}

	s.logger.Printf("admin ui: enrolled credential uuid=%s", rec.CredentialID)
	flashRedirect(w, r, "/admin/ui/credentials/"+rec.CredentialID, "Card enrolled.", "success")
}

// ── Actions ───────────────────────────────────────────────────────────────────

// handleUICredentialsEdit serves GET /admin/ui/credentials/{credential_id}/edit.
func (s *Server) handleUICredentialsEdit(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	d := newUIPageData(r, "credentials")

	rec, err := s.credentialService.GetCredential(r.Context(), credentialID)
	if err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get credential for edit: %v", err)
		flashRedirect(w, r, "/admin/ui/credentials", "Failed to load credential.", "error")
		return
	}
	info := credentialRecordToInfo(rec)
	d.Credential = &info

	render.render(w, "credentials_edit", d)
}

// handleUICredentialsUpdate handles POST /admin/ui/credentials/{credential_id}/edit.
func (s *Server) handleUICredentialsUpdate(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/credentials/"+credentialID+"/edit", "Invalid form submission.", "error")
		return
	}

	expiresAtStr := r.FormValue("expires_at")
	inactivityStr := r.FormValue("inactivity_limit_days")

	var expiresAt *time.Time
	if expiresAtStr != "" {
		t, err := time.Parse("2006-01-02", expiresAtStr)
		if err != nil {
			flashRedirect(w, r, "/admin/ui/credentials/"+credentialID+"/edit", "Invalid expiry date format (use YYYY-MM-DD).", "error")
			return
		}
		u := t.UTC()
		expiresAt = &u
	}

	var inactivityDays *int
	if inactivityStr != "" {
		var n int
		if _, err := parseIntFormValue(inactivityStr, &n); err != nil || n < 1 {
			flashRedirect(w, r, "/admin/ui/credentials/"+credentialID+"/edit", "Inactivity limit must be a positive number.", "error")
			return
		}
		inactivityDays = &n
	}

	if err := s.credentialService.UpdateCredentialPolicy(r.Context(), credentialID, expiresAt, inactivityDays, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui update credential policy %s: %v", credentialID, err)
		flashRedirect(w, r, "/admin/ui/credentials/"+credentialID+"/edit", "Failed to update credential.", "error")
		return
	}

	s.logger.Printf("admin ui: updated policy for credential %s", credentialID)
	flashRedirect(w, r, "/admin/ui/credentials/"+credentialID, "Credential updated.", "success")
}

// handleUICredentialsDisable handles POST /admin/ui/credentials/{credential_id}/disable.
func (s *Server) handleUICredentialsDisable(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if err := s.credentialService.Disable(r.Context(), credentialID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui disable credential %s: %v", credentialID, err)
		flashRedirect(w, r, "/admin/ui/credentials/"+credentialID, "Failed to disable credential.", "error")
		return
	}
	s.logger.Printf("admin ui: disabled credential %s", credentialID)
	flashRedirect(w, r, "/admin/ui/credentials/"+credentialID, "Credential disabled.", "success")
}

// handleUICredentialsEnable handles POST /admin/ui/credentials/{credential_id}/enable.
func (s *Server) handleUICredentialsEnable(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	if err := s.credentialService.Enable(r.Context(), credentialID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui enable credential %s: %v", credentialID, err)
		flashRedirect(w, r, "/admin/ui/credentials/"+credentialID, "Failed to enable credential.", "error")
		return
	}
	s.logger.Printf("admin ui: enabled credential %s", credentialID)
	flashRedirect(w, r, "/admin/ui/credentials/"+credentialID, "Credential enabled.", "success")
}

// handleUICredentialsArchive handles POST /admin/ui/credentials/{credential_id}/archive.
func (s *Server) handleUICredentialsArchive(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	sess := sessionFromContext(r.Context())
	archivedBy := ""
	if sess != nil {
		archivedBy = sess.AdminUUID
	}

	doors, err := s.credentialService.Archive(r.Context(), credentialID, archivedBy)
	if err != nil {
		if errors.Is(err, service.ErrCredentialNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui archive credential %s: %v", credentialID, err)
		flashRedirect(w, r, "/admin/ui/credentials/"+credentialID, "Failed to archive credential.", "error")
		return
	}
	s.logger.Printf("admin ui: archived credential %s by %s", credentialID, archivedBy)
	msg := "Credential archived."
	switch n := len(doors); n {
	case 0:
	case 1:
		msg += " Their access to 1 door was revoked."
	default:
		msg += fmt.Sprintf(" Their access to %d doors was revoked.", n)
	}
	flashRedirect(w, r, "/admin/ui/credentials", msg, "success")
}

// ── Door Authorizations ───────────────────────────────────────────────────────

// handleUIGrantAuthorization handles POST /admin/ui/credentials/{credential_id}/grants.
func (s *Server) handleUIGrantAuthorization(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	back := "/admin/ui/credentials/" + credentialID
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, back, "Invalid form submission.", "error")
		return
	}

	doorID := r.FormValue("door_id")
	expiresAt, ok := parseUIExpiry(r.FormValue("expires_at"))
	if !ok {
		flashRedirect(w, r, back, "Invalid expiry date format (use YYYY-MM-DD).", "error")
		return
	}

	actor := grantActorFrom(r)
	if err := s.doorGrantService.GrantAuthorization(r.Context(), actor, credentialID, doorID, expiresAt, schedule.Schedule{}); err != nil {
		flashRedirect(w, r, back, s.grantErrorMessage("grant authorization", err), "error")
		return
	}

	s.logger.Printf("admin ui: granted authorization credential=%s door=%s by=%s", credentialID, doorID, actor.AdminUUID)
	flashRedirect(w, r, back, "Door access granted.", "success")
}

// handleUIRevokeAuthorization handles POST /admin/ui/credentials/{credential_id}/grants/{door_id}/revoke.
func (s *Server) handleUIRevokeAuthorization(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	doorID := r.PathValue("door_id")
	back := "/admin/ui/credentials/" + credentialID

	actor := grantActorFrom(r)
	if err := s.doorGrantService.RevokeAuthorization(r.Context(), actor, credentialID, doorID); err != nil {
		flashRedirect(w, r, back, s.grantErrorMessage("revoke authorization", err), "error")
		return
	}

	s.logger.Printf("admin ui: revoked authorization credential=%s door=%s by=%s", credentialID, doorID, actor.AdminUUID)
	flashRedirect(w, r, back, "Authorization revoked.", "success")
}

// ── Route registration ────────────────────────────────────────────────────────

// uiCredentialRoutes registers all /admin/ui/credentials/* routes on the given mux.
func (s *Server) uiCredentialRoutes(mux *http.ServeMux) {
	perm := requireUIPermission

	// List + pending queue
	mux.HandleFunc("GET /admin/ui/credentials",
		perm(permissions.CredentialList, s.handleUICredentialsList))
	mux.HandleFunc("GET /admin/ui/credentials/pending",
		perm(permissions.CredentialList, s.handleUICredentialsPending))

	// Provision new credential (must be registered before /{credential_id} to avoid ambiguity)
	mux.HandleFunc("GET /admin/ui/credentials/new",
		perm(permissions.CredentialEnroll, s.handleUICredentialsNew))
	mux.HandleFunc("POST /admin/ui/credentials",
		perm(permissions.CredentialEnroll, s.handleUICredentialsCreate))

	// Credential detail + actions
	mux.HandleFunc("GET /admin/ui/credentials/{credential_id}",
		perm(permissions.CredentialView, s.handleUICredentialsDetail))
	mux.HandleFunc("GET /admin/ui/credentials/{credential_id}/edit",
		perm(permissions.CredentialEdit, s.handleUICredentialsEdit))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/edit",
		perm(permissions.CredentialEdit, s.handleUICredentialsUpdate))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/disable",
		perm(permissions.CredentialDisable, s.handleUICredentialsDisable))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/enable",
		perm(permissions.CredentialDisable, s.handleUICredentialsEnable))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/archive",
		perm(permissions.CredentialArchive, s.handleUICredentialsArchive))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/reactivate",
		perm(permissions.CredentialReactivate, s.handleUICredentialsReactivate))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/restore",
		perm(permissions.CredentialRestore, s.handleUICredentialsRestore))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/activate",
		perm(permissions.CredentialActivate, s.handleUICredentialsActivate))

	// Door authorization grant/revoke.
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/grants",
		requireUIPermission(permissions.DoorGrantGrant, s.handleUIGrantAuthorization))
	mux.HandleFunc("POST /admin/ui/credentials/{credential_id}/grants/{door_id}/revoke",
		requireUIPermission(permissions.DoorGrantRevoke, s.handleUIRevokeAuthorization))
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func credentialRecsToInfos(recs []store.CredentialRecord) []types.CredentialInfo {
	out := make([]types.CredentialInfo, len(recs))
	for i := range recs {
		out[i] = credentialRecordToInfo(&recs[i])
	}
	return out
}

// parseIntFormValue parses a decimal integer from a form string into *dst.
func parseIntFormValue(s string, dst *int) (int, error) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int(c-'0')
	}
	*dst = n
	return n, nil
}

// handleUICredentialsReactivate handles POST /admin/ui/credentials/{credential_id}/reactivate.
func (s *Server) handleUICredentialsReactivate(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	back := "/admin/ui/credentials/" + credentialID
	var expiresAt *time.Time
	if v := r.FormValue("expires_at"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil {
			flashRedirect(w, r, back, "Invalid expiry date format (use YYYY-MM-DD).", "error")
			return
		}
		u := t.UTC()
		expiresAt = &u
	}
	err := s.credentialService.Reactivate(r.Context(), credentialID, actorOf(r), expiresAt, r.FormValue("no_expiry") == "1")
	if err != nil {
		msg := "Failed to reactivate credential."
		switch {
		case errors.Is(err, service.ErrCredentialNotFound):
			http.NotFound(w, r)
			return
		case errors.Is(err, service.ErrCredentialNotInactive):
			msg = "Only an inactive credential can be reactivated."
		case errors.Is(err, service.ErrNewExpiryRequired):
			msg = "This credential's expiry date has passed: choose a new one, or No expiry."
		case errors.Is(err, service.ErrExpiryInPast):
			msg = "The new expiry date must be in the future."
		case errors.Is(err, service.ErrExpiryConflict):
			msg = "Choose a new expiry date or No expiry, not both."
		default:
			s.logger.Printf("ui reactivate credential %s: %v", credentialID, err)
		}
		flashRedirect(w, r, back, msg, "error")
		return
	}
	flashRedirect(w, r, back, "Credential reactivated. Its next successful scan makes it active.", "success")
}

// handleUICredentialsRestore handles POST /admin/ui/credentials/{credential_id}/restore.
func (s *Server) handleUICredentialsRestore(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	back := "/admin/ui/credentials/" + credentialID
	res, err := s.credentialService.Restore(r.Context(), credentialID, actorOf(r))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrCredentialNotFound):
			http.NotFound(w, r)
		case errors.Is(err, service.ErrCredentialNotArchived):
			flashRedirect(w, r, back, "Only an archived credential can be restored.", "error")
		default:
			s.logger.Printf("ui restore credential %s: %v", credentialID, err)
			flashRedirect(w, r, back, "Failed to restore credential.", "error")
		}
		return
	}
	msg := "Credential restored, waiting for a door."
	if len(res.Restored) > 0 {
		msg = "Credential restored with access to " + strings.Join(res.Restored, ", ") + "."
	}
	if len(res.Skipped) > 0 {
		var skipped []string
		for _, sk := range res.Skipped {
			skipped = append(skipped, sk.DoorID+" ("+strings.ReplaceAll(sk.Why, "_", " ")+")")
		}
		msg += " Not given back: " + strings.Join(skipped, ", ") + "."
	}
	flashRedirect(w, r, back, msg, "success")
}

// handleUICredentialsActivate handles POST /admin/ui/credentials/{credential_id}/activate.
func (s *Server) handleUICredentialsActivate(w http.ResponseWriter, r *http.Request) {
	credentialID := r.PathValue("credential_id")
	back := "/admin/ui/credentials/" + credentialID
	if err := s.credentialService.Activate(r.Context(), credentialID, actorOf(r)); err != nil {
		msg := "Failed to activate credential."
		switch {
		case errors.Is(err, service.ErrCredentialNotFound):
			http.NotFound(w, r)
			return
		case errors.Is(err, service.ErrCredentialNotPending):
			msg = "Only a credential waiting for its first scan can be activated."
		case errors.Is(err, service.ErrCredentialNoActiveDoor):
			msg = "Grant this credential a door before activating it."
		default:
			s.logger.Printf("ui activate credential %s: %v", credentialID, err)
		}
		flashRedirect(w, r, back, msg, "error")
		return
	}
	flashRedirect(w, r, back, "Credential activated. It can now sponsor at a PEU.", "success")
}
