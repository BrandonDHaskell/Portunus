package httpapi

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// showAll reports whether a list page should include revoked modules or
// retired doors (?all=1). They are permanent, so they are hidden, not gone.
func showAll(r *http.Request) bool { return r.URL.Query().Get("all") == "1" }

// ── Module list ───────────────────────────────────────────────────────────────

func (s *Server) handleUIModulesList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "modules")
	d.ShowAll = showAll(r)

	mods, err := s.adminService.ListModules(r.Context())
	if err != nil {
		s.logger.Printf("ui list modules: %v", err)
		d.Flash = "Failed to load modules."
		d.FlashType = "error"
	} else {
		for _, m := range mods {
			if d.ShowAll || m.Status != types.ModuleStatusRevoked {
				d.Modules = append(d.Modules, m)
			}
		}
	}

	render.render(w, "modules_list", d)
}

// ── Module detail ─────────────────────────────────────────────────────────────

func (s *Server) handleUIModulesDetail(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	d := newUIPageData(r, "modules")

	mod, err := s.adminService.GetModule(r.Context(), moduleID)
	if err != nil {
		if errors.Is(err, service.ErrModuleNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get module %s: %v", moduleID, err)
		flashRedirect(w, r, "/admin/ui/modules", "Failed to load module.", "error")
		return
	}
	d.Module = mod
	if f, ok := s.deviceAuthMonitor.ForModule(mod.ModuleID); ok {
		d.DeviceAuthFailure = &f
	}

	if mod.DoorID != "" {
		if door, err := s.adminService.GetDoor(r.Context(), mod.DoorID); err == nil {
			d.Door = door
		}
	}

	// Doors in service, for the commission form of a discovered module.
	if mod.Status == types.ModuleStatusDiscovered {
		d.Doors = s.activeDoors(r)
	}

	// A discovered module's refused requests are in the log too.
	d.Activity = s.recentActivity(r.Context(), r, "module", mod.ModuleID)
	d.History = s.history(r.Context(), r, "module", mod.ModuleID)
	render.render(w, "modules_detail", d)
}

func (s *Server) activeDoors(r *http.Request) []types.DoorInfo {
	doors, err := s.adminService.ListDoors(r.Context())
	if err != nil {
		s.logger.Printf("ui list doors: %v", err)
		return nil
	}
	var active []types.DoorInfo
	for _, door := range doors {
		if !door.Retired {
			active = append(active, door)
		}
	}
	return active
}

// moduleErrorMessage turns a module lifecycle error into UI text.
func (s *Server) moduleErrorMessage(op string, err error) string {
	switch {
	case errors.Is(err, service.ErrModuleIDFormat):
		return "Only modules that report a chip-derived ID (pm-…) can be commissioned. Update this module's firmware."
	case errors.Is(err, service.ErrModuleDoorRequired):
		return "Select a door for this access control unit."
	case errors.Is(err, service.ErrModuleDoorNotAllowed):
		return "A provisioning console has no door; give it a location instead."
	case errors.Is(err, service.ErrModuleLocationRequired):
		return "Enter where this provisioning console is."
	case errors.Is(err, service.ErrDoorNotFound):
		return "The selected door no longer exists."
	case errors.Is(err, service.ErrDoorRetired):
		return "The selected door is retired."
	case errors.Is(err, service.ErrInvalidModuleType):
		return "Invalid module type."
	case errors.Is(err, service.ErrModuleAlreadyCommissioned):
		return "This module is already commissioned. Its door and type cannot change."
	case errors.Is(err, service.ErrModuleRevoked):
		return "This module is revoked. Revocation is permanent."
	}
	s.logger.Printf("ui %s: %v", op, err)
	return "Failed to " + op + "."
}

// ── Module commission / details / revoke ──────────────────────────────────────

func (s *Server) handleUIModulesCommission(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	back := "/admin/ui/modules/" + moduleID
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, back, "Invalid form submission.", "error")
		return
	}

	req := types.CommissionModuleRequest{
		DoorID:      r.FormValue("door_id"),
		DisplayName: r.FormValue("display_name"),
		Location:    r.FormValue("location"),
		ModuleType:  r.FormValue("module_type"),
	}
	if _, err := s.adminService.CommissionModule(r.Context(), moduleID, req, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrModuleNotFound) {
			http.NotFound(w, r)
			return
		}
		flashRedirect(w, r, back, s.moduleErrorMessage("commission module", err), "error")
		return
	}

	s.logger.Printf("admin ui: commissioned module %s", moduleID)
	flashRedirect(w, r, back, "Module commissioned.", "success")
}

func (s *Server) handleUIModulesDetails(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	back := "/admin/ui/modules/" + moduleID
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, back, "Invalid form submission.", "error")
		return
	}

	req := types.UpdateModuleDetailsRequest{
		DisplayName: r.FormValue("display_name"),
		Location:    r.FormValue("location"),
	}
	if _, err := s.adminService.UpdateModuleDetails(r.Context(), moduleID, req, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrModuleNotFound) {
			http.NotFound(w, r)
			return
		}
		flashRedirect(w, r, back, s.moduleErrorMessage("update module", err), "error")
		return
	}
	flashRedirect(w, r, back, "Module details saved.", "success")
}

func (s *Server) handleUIModulesRevoke(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	back := "/admin/ui/modules/" + moduleID

	if err := s.adminService.RevokeModule(r.Context(), moduleID, actorOf(r)); err != nil {
		if errors.Is(err, service.ErrModuleNotFound) {
			http.NotFound(w, r)
			return
		}
		flashRedirect(w, r, back, s.moduleErrorMessage("revoke module", err), "error")
		return
	}

	s.logger.Printf("admin ui: revoked module %s", moduleID)
	flashRedirect(w, r, back, "Module revoked permanently.", "success")
}

// ── Doors list ────────────────────────────────────────────────────────────────

func (s *Server) handleUIDoorsList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "doors")
	d.ShowAll = showAll(r)

	doors, err := s.adminService.ListDoors(r.Context())
	if err != nil {
		s.logger.Printf("ui list doors: %v", err)
		d.Flash = "Failed to load doors."
		d.FlashType = "error"
	} else {
		for _, door := range doors {
			if d.ShowAll || !door.Retired {
				d.Doors = append(d.Doors, door)
			}
		}
	}

	render.render(w, "doors_list", d)
}

// ── Door detail ───────────────────────────────────────────────────────────────

func (s *Server) handleUIDoorsDetail(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	d := newUIPageData(r, "doors")

	door, err := s.adminService.GetDoor(r.Context(), doorID)
	if err != nil {
		if errors.Is(err, service.ErrDoorNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get door %s: %v", doorID, err)
		flashRedirect(w, r, "/admin/ui/doors", "Failed to load door.", "error")
		return
	}
	d.Door = door

	// Modules bound to this door, revoked ones included: they are its history.
	if mods, err := s.adminService.ListModules(r.Context()); err != nil {
		s.logger.Printf("ui list modules for door %s: %v", doorID, err)
	} else {
		for _, m := range mods {
			if m.DoorID == doorID {
				d.Modules = append(d.Modules, m)
			}
		}
	}

	if s.doorAuthService != nil {
		recs, err := s.doorAuthService.ListByDoor(r.Context(), doorID)
		if err != nil {
			s.logger.Printf("ui list authorizations for door %s: %v", doorID, err)
		} else {
			d.Authorizations = doorAuthInfos(recs)
		}
	}

	// Members: labels for the grants table, and the grant form's choices
	// while the door is in service.
	if s.memberAccessService != nil && (len(d.Authorizations) > 0 || !door.Retired) {
		members, err := s.memberAccessService.ListMembers(r.Context())
		if err != nil {
			s.logger.Printf("ui list members for door %s: %v", doorID, err)
		} else {
			d.MemberLabels = memberLabels(members)
			if !door.Retired {
				d.Members = memberRecsToInfos(members)
			}
		}
	}

	for _, m := range d.Modules {
		if m.Status == types.ModuleStatusActive {
			d.RetireBlockers = append(d.RetireBlockers, m)
		}
	}
	for _, a := range d.Authorizations {
		if a.RevokedAt == "" {
			d.ActiveGrants++
		}
	}
	d.Activity = s.recentActivity(r.Context(), r, "door", doorID)
	d.History = s.history(r.Context(), r, "door", doorID)
	render.render(w, "doors_detail", d)
}

// ── Door register ─────────────────────────────────────────────────────────────

func (s *Server) handleUIDoorsNew(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "doors")
	render.render(w, "doors_register", d)
}

func (s *Server) handleUIDoorsCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/doors/new", "Invalid form submission.", "error")
		return
	}

	req := types.RegisterDoorRequest{
		DoorID:   r.FormValue("door_id"),
		Name:     r.FormValue("name"),
		Location: r.FormValue("location"),
	}

	_, err := s.adminService.RegisterDoor(r.Context(), req, actorOf(r))
	if err != nil {
		msg := "Failed to register door."
		switch {
		case errors.Is(err, service.ErrDoorIDRequired):
			msg = "Door ID is required."
		case errors.Is(err, service.ErrDoorNameRequired):
			msg = "Door name is required."
		case errors.Is(err, service.ErrDoorIDTaken):
			msg = "That door ID is already in use. Door IDs are never reused, even after a door is retired."
		default:
			s.logger.Printf("ui register door: %v", err)
		}
		flashRedirect(w, r, "/admin/ui/doors/new", msg, "error")
		return
	}

	s.logger.Printf("admin ui: registered door %s", req.DoorID)
	flashRedirect(w, r, "/admin/ui/doors/"+req.DoorID, "Door registered.", "success")
}

// ── Door retire ───────────────────────────────────────────────────────────────

func (s *Server) handleUIDoorsRetire(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	back := "/admin/ui/doors/" + doorID

	n, err := s.adminService.RetireDoor(r.Context(), doorID, actorOf(r))
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDoorNotFound):
			http.NotFound(w, r)
		case errors.Is(err, service.ErrDoorHasActiveModules):
			flashRedirect(w, r, back, "Revoke this door's active modules before retiring it.", "error")
		case errors.Is(err, service.ErrDoorRetired):
			flashRedirect(w, r, back, "This door is already retired.", "error")
		default:
			s.logger.Printf("ui retire door %s: %v", doorID, err)
			flashRedirect(w, r, back, "Failed to retire door.", "error")
		}
		return
	}

	s.logger.Printf("admin ui: retired door %s (%d grants revoked)", doorID, n)
	flashRedirect(w, r, back, "Door retired permanently.", "success")
}

// ── Door authorizations (door-centric) ────────────────────────────────────────

// grantErrorMessage turns a grant/revoke error into UI text.
func (s *Server) grantErrorMessage(op string, err error) string {
	switch {
	case errors.Is(err, service.ErrAuthorizationAlreadyExists):
		return "An active authorization already exists for that member and door."
	case errors.Is(err, service.ErrAuthorizationNotFound):
		return "No active authorization found for that member and door."
	case errors.Is(err, service.ErrGrantOutOfScope):
		return "Your linked member does not currently hold access to that door."
	case errors.Is(err, service.ErrMemberNotApproved):
		return "This member must be approved before granting door access."
	case errors.Is(err, service.ErrMemberNotFound):
		return "Member not found."
	case errors.Is(err, service.ErrDoorNotFound):
		return "Door not found."
	case errors.Is(err, service.ErrDoorRetired):
		return "That door is retired."
	case errors.Is(err, service.ErrMemberUUIDRequired), errors.Is(err, service.ErrDoorIDRequired):
		return "Member and door are required."
	}
	s.logger.Printf("ui %s: %v", op, err)
	return "Failed to " + op + "."
}

// parseUIExpiry parses an optional YYYY-MM-DD expiry form value.
func parseUIExpiry(v string) (*time.Time, bool) {
	if v == "" {
		return nil, true
	}
	t, err := time.Parse("2006-01-02", v)
	if err != nil {
		return nil, false
	}
	u := t.UTC()
	return &u, true
}

func (s *Server) handleUIDoorsGrantAuthorization(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	back := "/admin/ui/doors/" + doorID
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, back, "Invalid form submission.", "error")
		return
	}

	memberUUID := r.FormValue("member_uuid")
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

	s.logger.Printf("admin ui: granted authorization door=%s member=%s by=%s", doorID, memberUUID, actor.AdminUUID)
	flashRedirect(w, r, back, "Authorization granted.", "success")
}

func (s *Server) handleUIDoorsRevokeAuthorization(w http.ResponseWriter, r *http.Request) {
	doorID := r.PathValue("door_id")
	memberUUID := r.PathValue("member_uuid")
	back := "/admin/ui/doors/" + doorID

	actor := grantActorFrom(r)
	if err := s.doorAuthService.RevokeAuthorization(r.Context(), actor, memberUUID, doorID); err != nil {
		flashRedirect(w, r, back, s.grantErrorMessage("revoke authorization", err), "error")
		return
	}

	s.logger.Printf("admin ui: revoked authorization door=%s member=%s by=%s", doorID, memberUUID, actor.AdminUUID)
	flashRedirect(w, r, back, "Authorization revoked.", "success")
}

// ── Route registration ────────────────────────────────────────────────────────

func (s *Server) uiModuleRoutes(mux *http.ServeMux) {
	perm := requireUIPermission

	// Modules appear by reporting in; they are commissioned from their detail
	// page and never deleted.
	mux.HandleFunc("GET /admin/ui/modules",
		perm(permissions.ModuleList, s.handleUIModulesList))
	mux.HandleFunc("GET /admin/ui/modules/{module_id}",
		perm(permissions.ModuleGet, s.handleUIModulesDetail))
	mux.HandleFunc("POST /admin/ui/modules/{module_id}/commission",
		perm(permissions.ModuleRegister, s.handleUIModulesCommission))
	mux.HandleFunc("POST /admin/ui/modules/{module_id}/details",
		perm(permissions.ModuleEdit, s.handleUIModulesDetails))
	mux.HandleFunc("POST /admin/ui/modules/{module_id}/revoke",
		perm(permissions.ModuleRevoke, s.handleUIModulesRevoke))
	replacePerms := []string{permissions.ModuleRegister, permissions.ModuleRevoke}
	mux.HandleFunc("GET /admin/ui/modules/{module_id}/replace",
		requireUIAllPermissions(replacePerms, s.handleUIModulesReplaceForm))
	mux.HandleFunc("POST /admin/ui/modules/{module_id}/replace",
		requireUIAllPermissions(replacePerms, s.handleUIModulesReplace))

	// Doors
	mux.HandleFunc("GET /admin/ui/doors",
		perm(permissions.DoorList, s.handleUIDoorsList))
	mux.HandleFunc("GET /admin/ui/doors/new",
		perm(permissions.DoorRegister, s.handleUIDoorsNew))
	mux.HandleFunc("POST /admin/ui/doors",
		perm(permissions.DoorRegister, s.handleUIDoorsCreate))
	mux.HandleFunc("GET /admin/ui/doors/{door_id}",
		perm(permissions.DoorList, s.handleUIDoorsDetail))
	mux.HandleFunc("POST /admin/ui/doors/{door_id}/retire",
		perm(permissions.DoorRetire, s.handleUIDoorsRetire))

	// Door authorizations (either _held or _any passes the gate).
	mux.HandleFunc("POST /admin/ui/doors/{door_id}/authorizations",
		requireUIEitherPermission(permissions.DoorAuthGrantHeld, permissions.DoorAuthGrantAny, s.handleUIDoorsGrantAuthorization))
	mux.HandleFunc("POST /admin/ui/doors/{door_id}/authorizations/{member_uuid}/revoke",
		requireUIEitherPermission(permissions.DoorAuthRevokeHeld, permissions.DoorAuthRevokeAny, s.handleUIDoorsRevokeAuthorization))
}

// ── Module replacement ─────────────────────────────────────────────────────────

// handleUIModulesReplaceForm serves GET /admin/ui/modules/{module_id}/replace:
// what replacing the hardware does, and the discovered modules to choose from.
func (s *Server) handleUIModulesReplaceForm(w http.ResponseWriter, r *http.Request) {
	moduleID := r.PathValue("module_id")
	mod, err := s.adminService.GetModule(r.Context(), moduleID)
	if err != nil {
		if errors.Is(err, service.ErrModuleNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui replace form %s: %v", moduleID, err)
		flashRedirect(w, r, "/admin/ui/modules", "Failed to load module.", "error")
		return
	}
	if mod.Status != types.ModuleStatusActive {
		flashRedirect(w, r, "/admin/ui/modules/"+moduleID, "Only a commissioned module in service can be replaced.", "error")
		return
	}
	d := newUIPageData(r, "modules")
	d.Module = mod
	if mod.DoorID != "" {
		if door, err := s.adminService.GetDoor(r.Context(), mod.DoorID); err == nil {
			d.Door = door
		}
	}
	mods, err := s.adminService.ListModules(r.Context())
	if err != nil {
		s.logger.Printf("ui replace form: list modules: %v", err)
	}
	// Candidates: discovered, never commissioned, and with the chip-derived ID
	// only real hardware reports. Most recently heard from first: the new
	// module was most likely just powered on.
	for _, m := range mods {
		if m.Status == types.ModuleStatusDiscovered && service.IsChipModuleID(m.ModuleID) {
			d.Modules = append(d.Modules, m)
		}
	}
	slices.SortStableFunc(d.Modules, func(a, b types.ModuleInfo) int { return strings.Compare(b.LastSeenAt, a.LastSeenAt) })
	render.render(w, "modules_replace", d)
}

// handleUIModulesReplace handles POST /admin/ui/modules/{module_id}/replace.
func (s *Server) handleUIModulesReplace(w http.ResponseWriter, r *http.Request) {
	oldID := r.PathValue("module_id")
	form := "/admin/ui/modules/" + oldID + "/replace"
	newID := strings.TrimSpace(r.FormValue("new_module_id"))
	info, err := s.adminService.ReplaceModule(r.Context(), oldID, newID, actorOf(r))
	if err != nil {
		var msg string
		switch {
		case errors.Is(err, service.ErrModuleIDRequired):
			msg = "Choose the new module."
		case errors.Is(err, service.ErrModuleNotFound):
			msg = "That module was not found."
		case errors.Is(err, service.ErrReplacementNotDiscovered):
			msg = "The new module must be a discovered module that has never been commissioned."
		case errors.Is(err, service.ErrModuleIDFormat):
			msg = "The new module's ID is not chip-derived (pm- and 12 hex digits); it cannot be commissioned."
		case errors.Is(err, service.ErrReplaceSameModule):
			msg = "A module cannot replace itself."
		case errors.Is(err, service.ErrModuleRevoked), errors.Is(err, service.ErrModuleNotCommissioned):
			flashRedirect(w, r, "/admin/ui/modules/"+oldID, "Only a commissioned module in service can be replaced.", "error")
			return
		default:
			s.logger.Printf("ui replace module %s: %v", oldID, err)
			msg = "Failed to replace the module."
		}
		flashRedirect(w, r, form, msg, "error")
		return
	}
	s.logger.Printf("admin ui: replaced module %s with %s", oldID, info.ModuleID)
	flashRedirect(w, r, "/admin/ui/modules/"+info.ModuleID,
		"Replaced "+oldID+" with "+info.ModuleID+". "+oldID+" is revoked; access to the door is unchanged.", "success")
}
