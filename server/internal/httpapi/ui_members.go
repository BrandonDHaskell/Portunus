package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// ── List ─────────────────────────────────────────────────────────────────────

// handleUIMembersPending serves GET /admin/ui/members/pending: the members
// waiting for a door (state created), oldest first.
func (s *Server) handleUIMembersPending(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "members")

	recs, err := s.memberAccessService.ListCreated(r.Context())
	if err != nil {
		s.logger.Printf("ui list members waiting for a door: %v", err)
		d.Flash = "Failed to load the members waiting for a door."
		d.FlashType = "error"
	} else {
		d.Members = memberRecsToInfos(recs)
	}

	render.render(w, "members_pending", d)
}

// ── Detail ────────────────────────────────────────────────────────────────────

// handleUIMembersDetail serves GET /admin/ui/members/{member_uuid}.
func (s *Server) handleUIMembersDetail(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	d := newUIPageData(r, "members")

	rec, err := s.memberAccessService.GetMember(r.Context(), memberUUID)
	if err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get member: %v", err)
		flashRedirect(w, r, "/admin/ui/members", "Failed to load member.", "error")
		return
	}
	info := memberRecordToInfo(rec)
	d.Member = &info

	// Door authorizations for this member.
	authRecs, err := s.doorAuthService.ListByMember(r.Context(), memberUUID)
	if err != nil {
		s.logger.Printf("ui list authorizations for member %s: %v", memberUUID, err)
	} else {
		d.Authorizations = doorAuthInfos(authRecs)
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

	// Recent door decisions about this member, by member rather than by
	// card so a reissued card keeps its history; only for sessions that may
	// read the access log.
	d.Activity = s.recentActivity(r.Context(), r, "member", memberUUID)
	d.History = s.history(r.Context(), r, "member", memberUUID)

	render.render(w, "members_detail", d)
}

// ── Provision ─────────────────────────────────────────────────────────────────

// handleUIMembersNew serves GET /admin/ui/members/new.
func (s *Server) handleUIMembersNew(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "members")
	render.render(w, "members_provision", d)
}

// handleUIMembersCreate handles POST /admin/ui/members.
func (s *Server) handleUIMembersCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/members/new", "Invalid form submission.", "error")
		return
	}

	expiresAtStr := r.FormValue("expires_at")
	inactivityStr := r.FormValue("inactivity_limit_days")

	var expiresAt *time.Time
	if expiresAtStr != "" {
		t, err := time.Parse("2006-01-02", expiresAtStr)
		if err != nil {
			flashRedirect(w, r, "/admin/ui/members/new", "Invalid expiry date format (use YYYY-MM-DD).", "error")
			return
		}
		u := t.UTC()
		expiresAt = &u
	}

	var inactivityDays *int
	if inactivityStr != "" {
		var n int
		if _, err := parseIntFormValue(inactivityStr, &n); err != nil || n < 1 {
			flashRedirect(w, r, "/admin/ui/members/new", "Inactivity limit must be a positive number.", "error")
			return
		}
		inactivityDays = &n
	}

	sess := sessionFromContext(r.Context())
	createdBy := ""
	if sess != nil {
		createdBy = sess.AdminUUID
	}

	rec, err := s.memberAccessService.ProvisionMember(r.Context(), createdBy, expiresAt, inactivityDays)
	if err != nil {
		s.logger.Printf("ui provision member: %v", err)
		flashRedirect(w, r, "/admin/ui/members/new", "Failed to provision member.", "error")
		return
	}

	s.logger.Printf("admin ui: provisioned member uuid=%s by=%s", rec.UUID, createdBy)
	http.Redirect(w, r, "/admin/ui/members/"+rec.UUID+"?flash=Member+provisioned.+Copy+UUID+below.&ft=success", http.StatusSeeOther)
}

// ── Actions ───────────────────────────────────────────────────────────────────

// handleUIMembersAttachCredential handles POST /admin/ui/members/{member_uuid}/credential.
func (s *Server) handleUIMembersAttachCredential(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Invalid form submission.", "error")
		return
	}

	credentialID := r.FormValue("credential_id")
	credHash, err := s.credentialHashFromUID(credentialID)
	if err != nil {
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Invalid credential UID — use colon-separated hex, e.g. 04:A3:2B:1C.", "error")
		return
	}

	if err := s.memberAccessService.AttachCredential(r.Context(), memberUUID, credHash, actorOf(r)); err != nil {
		msg := "Failed to attach credential."
		switch {
		case errors.Is(err, service.ErrMemberNotFound):
			http.NotFound(w, r)
			return
		case errors.Is(err, service.ErrDuplicateCredentialActive):
			msg = "That credential is already assigned to an active member."
		case errors.Is(err, service.ErrDuplicateCredentialPending):
			msg = "That credential is already attached to a pending member — resolve the pending record first."
		case errors.Is(err, service.ErrDuplicateCredentialInactive):
			msg = "That credential belongs to an inactive or archived member. Reactivate or restore that member instead."
		default:
			s.logger.Printf("ui attach credential: %v", err)
		}
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID, msg, "error")
		return
	}

	s.logger.Printf("admin ui: attached credential to member %s", memberUUID)
	flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Credential attached.", "success")
}

// handleUIMembersEdit serves GET /admin/ui/members/{member_uuid}/edit.
func (s *Server) handleUIMembersEdit(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	d := newUIPageData(r, "members")

	rec, err := s.memberAccessService.GetMember(r.Context(), memberUUID)
	if err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get member for edit: %v", err)
		flashRedirect(w, r, "/admin/ui/members", "Failed to load member.", "error")
		return
	}
	info := memberRecordToInfo(rec)
	d.Member = &info

	render.render(w, "members_edit", d)
}

// handleUIMembersUpdate handles POST /admin/ui/members/{member_uuid}/edit.
func (s *Server) handleUIMembersUpdate(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit", "Invalid form submission.", "error")
		return
	}

	expiresAtStr := r.FormValue("expires_at")
	inactivityStr := r.FormValue("inactivity_limit_days")

	var expiresAt *time.Time
	if expiresAtStr != "" {
		t, err := time.Parse("2006-01-02", expiresAtStr)
		if err != nil {
			flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit", "Invalid expiry date format (use YYYY-MM-DD).", "error")
			return
		}
		u := t.UTC()
		expiresAt = &u
	}

	var inactivityDays *int
	if inactivityStr != "" {
		var n int
		if _, err := parseIntFormValue(inactivityStr, &n); err != nil || n < 1 {
			flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit", "Inactivity limit must be a positive number.", "error")
			return
		}
		inactivityDays = &n
	}

	// The label first: an invalid one rejects the whole form before the
	// policy is saved. Only a changed label is written (and audited).
	if _, sent := r.PostForm["label"]; sent {
		rec, err := s.memberAccessService.GetMember(r.Context(), memberUUID)
		if err != nil {
			if errors.Is(err, service.ErrMemberNotFound) {
				http.NotFound(w, r)
				return
			}
			s.logger.Printf("ui get member %s for label: %v", memberUUID, err)
			flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit", "Failed to update member.", "error")
			return
		}
		if label := strings.TrimSpace(r.PostForm.Get("label")); label != rec.Label {
			if err := s.memberAccessService.SetLabel(r.Context(), actorOf(r), memberUUID, label); err != nil {
				if errors.Is(err, service.ErrInvalidLabel) {
					flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit",
						fmt.Sprintf("Label must be at most %d characters, with no control characters.", service.MaxMemberLabelLen), "error")
					return
				}
				s.logger.Printf("ui set member label %s: %v", memberUUID, err)
				flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit", "Failed to update member.", "error")
				return
			}
		}
	}

	if err := s.memberAccessService.UpdateMemberPolicy(r.Context(), memberUUID, expiresAt, inactivityDays, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui update member policy %s: %v", memberUUID, err)
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID+"/edit", "Failed to update member.", "error")
		return
	}

	s.logger.Printf("admin ui: updated policy for member %s", memberUUID)
	flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Member updated.", "success")
}

// handleUIMembersDisable handles POST /admin/ui/members/{member_uuid}/disable.
func (s *Server) handleUIMembersDisable(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if err := s.memberAccessService.Disable(r.Context(), memberUUID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui disable member %s: %v", memberUUID, err)
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Failed to disable member.", "error")
		return
	}
	s.logger.Printf("admin ui: disabled member %s", memberUUID)
	flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Member disabled.", "success")
}

// handleUIMembersEnable handles POST /admin/ui/members/{member_uuid}/enable.
func (s *Server) handleUIMembersEnable(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	if err := s.memberAccessService.Enable(r.Context(), memberUUID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui enable member %s: %v", memberUUID, err)
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Failed to enable member.", "error")
		return
	}
	s.logger.Printf("admin ui: enabled member %s", memberUUID)
	flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Member enabled.", "success")
}

// handleUIMembersArchive handles POST /admin/ui/members/{member_uuid}/archive.
func (s *Server) handleUIMembersArchive(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	sess := sessionFromContext(r.Context())
	archivedBy := ""
	if sess != nil {
		archivedBy = sess.AdminUUID
	}

	// The archive form's "also clear the label" checkbox, checked by default.
	clearLabel := r.FormValue("clear_label") == "1"
	doors, err := s.memberAccessService.Archive(r.Context(), memberUUID, archivedBy, clearLabel)
	if err != nil {
		if errors.Is(err, service.ErrMemberNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui archive member %s: %v", memberUUID, err)
		flashRedirect(w, r, "/admin/ui/members/"+memberUUID, "Failed to archive member.", "error")
		return
	}
	s.logger.Printf("admin ui: archived member %s by %s", memberUUID, archivedBy)
	msg := "Member archived."
	switch n := len(doors); n {
	case 0:
	case 1:
		msg += " Their access to 1 door was revoked."
	default:
		msg += fmt.Sprintf(" Their access to %d doors was revoked.", n)
	}
	flashRedirect(w, r, "/admin/ui/members", msg, "success")
}

// ── Door Authorizations ───────────────────────────────────────────────────────

// handleUIGrantAuthorization handles POST /admin/ui/members/{member_uuid}/authorizations.
func (s *Server) handleUIGrantAuthorization(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	back := "/admin/ui/members/" + memberUUID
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
	if err := s.doorAuthService.GrantAuthorization(r.Context(), actor, memberUUID, doorID, expiresAt); err != nil {
		flashRedirect(w, r, back, s.grantErrorMessage("grant authorization", err), "error")
		return
	}

	s.logger.Printf("admin ui: granted authorization member=%s door=%s by=%s", memberUUID, doorID, actor.AdminUUID)
	flashRedirect(w, r, back, "Door access granted.", "success")
}

// handleUIRevokeAuthorization handles POST /admin/ui/members/{member_uuid}/authorizations/{door_id}/revoke.
func (s *Server) handleUIRevokeAuthorization(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	doorID := r.PathValue("door_id")
	back := "/admin/ui/members/" + memberUUID

	actor := grantActorFrom(r)
	if err := s.doorAuthService.RevokeAuthorization(r.Context(), actor, memberUUID, doorID); err != nil {
		flashRedirect(w, r, back, s.grantErrorMessage("revoke authorization", err), "error")
		return
	}

	s.logger.Printf("admin ui: revoked authorization member=%s door=%s by=%s", memberUUID, doorID, actor.AdminUUID)
	flashRedirect(w, r, back, "Authorization revoked.", "success")
}

// ── Route registration ────────────────────────────────────────────────────────

// uiMemberRoutes registers all /admin/ui/members/* routes on the given mux.
func (s *Server) uiMemberRoutes(mux *http.ServeMux) {
	perm := requireUIPermission

	// List + pending queue
	mux.HandleFunc("GET /admin/ui/members",
		perm(permissions.MemberList, s.handleUIMembersList))
	mux.HandleFunc("GET /admin/ui/members/pending",
		perm(permissions.MemberList, s.handleUIMembersPending))

	// Provision new member (must be registered before /{member_uuid} to avoid ambiguity)
	mux.HandleFunc("GET /admin/ui/members/new",
		perm(permissions.MemberEnroll, s.handleUIMembersNew))
	mux.HandleFunc("POST /admin/ui/members",
		perm(permissions.MemberEnroll, s.handleUIMembersCreate))

	// Member detail + actions
	mux.HandleFunc("GET /admin/ui/members/{member_uuid}",
		perm(permissions.MemberView, s.handleUIMembersDetail))
	mux.HandleFunc("GET /admin/ui/members/{member_uuid}/edit",
		perm(permissions.MemberEdit, s.handleUIMembersEdit))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/edit",
		perm(permissions.MemberEdit, s.handleUIMembersUpdate))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/credential",
		perm(permissions.MemberEnroll, s.handleUIMembersAttachCredential))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/disable",
		perm(permissions.MemberDisable, s.handleUIMembersDisable))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/enable",
		perm(permissions.MemberDisable, s.handleUIMembersEnable))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/archive",
		perm(permissions.MemberArchive, s.handleUIMembersArchive))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/reactivate",
		perm(permissions.MemberReactivate, s.handleUIMembersReactivate))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/restore",
		perm(permissions.MemberRestore, s.handleUIMembersRestore))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/activate",
		perm(permissions.MemberActivate, s.handleUIMembersActivate))

	// Door authorization grant/revoke (either _held or _any variant passes the gate;
	// the service performs the scope check for _held).
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/authorizations",
		requireUIEitherPermission(permissions.DoorAuthGrantHeld, permissions.DoorAuthGrantAny, s.handleUIGrantAuthorization))
	mux.HandleFunc("POST /admin/ui/members/{member_uuid}/authorizations/{door_id}/revoke",
		requireUIEitherPermission(permissions.DoorAuthRevokeHeld, permissions.DoorAuthRevokeAny, s.handleUIRevokeAuthorization))
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func memberRecsToInfos(recs []store.MemberAccessRecord) []types.MemberInfo {
	out := make([]types.MemberInfo, len(recs))
	for i := range recs {
		out[i] = memberRecordToInfo(&recs[i])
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

// handleUIMembersReactivate handles POST /admin/ui/members/{member_uuid}/reactivate.
func (s *Server) handleUIMembersReactivate(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	back := "/admin/ui/members/" + memberUUID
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
	err := s.memberAccessService.Reactivate(r.Context(), memberUUID, actorOf(r), expiresAt, r.FormValue("no_expiry") == "1")
	if err != nil {
		msg := "Failed to reactivate member."
		switch {
		case errors.Is(err, service.ErrMemberNotFound):
			http.NotFound(w, r)
			return
		case errors.Is(err, service.ErrMemberNotInactive):
			msg = "Only an inactive member can be reactivated."
		case errors.Is(err, service.ErrNewExpiryRequired):
			msg = "This member's expiry date has passed: choose a new one, or No expiry."
		case errors.Is(err, service.ErrExpiryInPast):
			msg = "The new expiry date must be in the future."
		case errors.Is(err, service.ErrExpiryConflict):
			msg = "Choose a new expiry date or No expiry, not both."
		default:
			s.logger.Printf("ui reactivate member %s: %v", memberUUID, err)
		}
		flashRedirect(w, r, back, msg, "error")
		return
	}
	flashRedirect(w, r, back, "Member reactivated. Its next successful scan makes it active.", "success")
}

// handleUIMembersRestore handles POST /admin/ui/members/{member_uuid}/restore.
func (s *Server) handleUIMembersRestore(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	back := "/admin/ui/members/" + memberUUID
	res, err := s.memberAccessService.Restore(r.Context(), memberUUID, actorOf(r))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrMemberNotFound):
			http.NotFound(w, r)
		case errors.Is(err, service.ErrMemberNotArchived):
			flashRedirect(w, r, back, "Only an archived member can be restored.", "error")
		default:
			s.logger.Printf("ui restore member %s: %v", memberUUID, err)
			flashRedirect(w, r, back, "Failed to restore member.", "error")
		}
		return
	}
	msg := "Member restored, waiting for a door."
	if len(res.Restored) > 0 {
		msg = "Member restored with access to " + strings.Join(res.Restored, ", ") + "."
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

// handleUIMembersActivate handles POST /admin/ui/members/{member_uuid}/activate.
func (s *Server) handleUIMembersActivate(w http.ResponseWriter, r *http.Request) {
	memberUUID := r.PathValue("member_uuid")
	back := "/admin/ui/members/" + memberUUID
	if err := s.memberAccessService.Activate(r.Context(), memberUUID, actorOf(r)); err != nil {
		msg := "Failed to activate member."
		switch {
		case errors.Is(err, service.ErrMemberNotFound):
			http.NotFound(w, r)
			return
		case errors.Is(err, service.ErrMemberNotPending):
			msg = "Only a member waiting for its first scan can be activated."
		case errors.Is(err, service.ErrMemberNoActiveDoor):
			msg = "Grant this member a door before activating it."
		default:
			s.logger.Printf("ui activate member %s: %v", memberUUID, err)
		}
		flashRedirect(w, r, back, msg, "error")
		return
	}
	flashRedirect(w, r, back, "Member activated. It can now sponsor at a PEU.", "success")
}
