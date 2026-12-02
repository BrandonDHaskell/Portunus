package httpapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// handleUIRolesList serves GET /admin/ui/roles.
func (s *Server) handleUIRolesList(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "roles")

	roles, err := s.roleService.ListRoles(r.Context())
	if err != nil {
		s.logger.Printf("ui list roles: %v", err)
		d.Flash = "Failed to load roles."
		d.FlashType = "error"
	} else {
		d.Roles = roles
	}

	render.render(w, "roles_list", d)
}

// handleUIRolesNew serves GET /admin/ui/roles/new.
func (s *Server) handleUIRolesNew(w http.ResponseWriter, r *http.Request) {
	d := newUIPageData(r, "roles")
	d.Form = map[string]string{}
	render.render(w, "roles_create", d)
}

// handleUIRolesCreate handles POST /admin/ui/roles.
func (s *Server) handleUIRolesCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/roles/new", "Invalid form submission.", "error")
		return
	}

	name := r.FormValue("name")
	description := r.FormValue("description")

	role, err := s.roleService.CreateRole(r.Context(), actorOf(r), name, description)
	if err != nil {
		s.logger.Printf("ui create role: %v", err)
		d := newUIPageData(r, "roles")
		d.Form = map[string]string{
			"Name":        name,
			"Description": description,
		}
		d.Flash = roleErrorText(err, "Failed to create role.")
		d.FlashType = "error"
		render.render(w, "roles_create", d)
		return
	}

	s.logger.Printf("admin ui: created role %q", role.RoleID)
	// Redirect to edit page to assign permissions immediately.
	flashRedirect(w, r, "/admin/ui/roles/"+role.RoleID, "Role created. Assign permissions below.", "success")
}

// handleUIRolesEdit serves GET /admin/ui/roles/{role_id}.
func (s *Server) handleUIRolesEdit(w http.ResponseWriter, r *http.Request) {
	roleID := r.PathValue("role_id")
	d := newUIPageData(r, "roles")

	role, err := s.roleService.GetRole(r.Context(), roleID)
	if err != nil {
		if errors.Is(err, service.ErrRoleNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui get role: %v", err)
		flashRedirect(w, r, "/admin/ui/roles", "Failed to load role.", "error")
		return
	}
	d.Role = role
	d.RoleArchivedBy = s.accountName(r, role.ArchivedByUUID)
	d.RoleRestoredBy = s.accountName(r, role.RestoredByUUID)
	d.PermGroups = permGroups()
	d.History = s.history(r.Context(), r, "role", roleID)

	render.render(w, "roles_edit", d)
}

// handleUIRolesUpdate handles POST /admin/ui/roles/{role_id} (metadata update).
func (s *Server) handleUIRolesUpdate(w http.ResponseWriter, r *http.Request) {
	roleID := r.PathValue("role_id")
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Invalid form submission.", "error")
		return
	}

	name := r.FormValue("name")
	description := r.FormValue("description")

	if err := s.roleService.UpdateRole(r.Context(), actorOf(r), roleID, name, description); err != nil {
		if errors.Is(err, service.ErrRoleNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui update role: %v", err)
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, roleErrorText(err, "Failed to update role."), "error")
		return
	}

	s.logger.Printf("admin ui: updated role %q", roleID)
	flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Role updated.", "success")
}

// handleUIRolesSetPermissions handles POST /admin/ui/roles/{role_id}/permissions.
func (s *Server) handleUIRolesSetPermissions(w http.ResponseWriter, r *http.Request) {
	roleID := r.PathValue("role_id")
	if err := r.ParseForm(); err != nil {
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Invalid form submission.", "error")
		return
	}

	// All checked permission checkboxes come in as repeated "permission" values.
	perms := r.Form["permission"]
	if perms == nil {
		perms = []string{}
	}

	// Validate: only accept known permission strings to prevent injection.
	allPerms := make(map[string]bool, len(permissions.All()))
	for _, p := range permissions.All() {
		allPerms[p] = true
	}
	valid := make([]string, 0, len(perms))
	for _, p := range perms {
		if allPerms[p] {
			valid = append(valid, p)
		}
	}

	sess := sessionFromContext(r.Context())
	if sess == nil {
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Session expired.", "error")
		return
	}

	if err := s.roleService.SetPermissions(r.Context(), actorOf(r), sess.Permissions, roleID, valid); err != nil {
		if errors.Is(err, service.ErrAdminRoleImmutable) {
			flashRedirect(w, r, "/admin/ui/roles/"+roleID, "The admin role's permissions cannot be modified.", "error")
			return
		}
		if errors.Is(err, service.ErrPermissionSubsetViolation) {
			flashRedirect(w, r, "/admin/ui/roles/"+roleID, "You cannot grant a permission you do not hold.", "error")
			return
		}
		s.logger.Printf("ui set permissions: %v", err)
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, roleErrorText(err, "Failed to save permissions."), "error")
		return
	}

	s.logger.Printf("admin ui: set %d permissions for role %q", len(valid), roleID)
	flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Permissions saved.", "success")
}

// handleUIRolesArchive handles POST /admin/ui/roles/{role_id}/archive.
func (s *Server) handleUIRolesArchive(w http.ResponseWriter, r *http.Request) {
	roleID := r.PathValue("role_id")
	if err := s.roleService.ArchiveRole(r.Context(), actorOf(r), roleID); err != nil {
		if errors.Is(err, service.ErrRoleNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui archive role: %v", err)
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, roleErrorText(err, "Failed to archive role."), "error")
		return
	}
	s.logger.Printf("admin ui: archived role %q", roleID)
	flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Role archived. Restore it to assign or change it again.", "success")
}

// handleUIRolesRestore handles POST /admin/ui/roles/{role_id}/restore.
func (s *Server) handleUIRolesRestore(w http.ResponseWriter, r *http.Request) {
	roleID := r.PathValue("role_id")
	if err := s.roleService.RestoreRole(r.Context(), actorOf(r), roleID); err != nil {
		if errors.Is(err, service.ErrRoleNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Printf("ui restore role: %v", err)
		flashRedirect(w, r, "/admin/ui/roles/"+roleID, roleErrorText(err, "Failed to restore role."), "error")
		return
	}
	s.logger.Printf("admin ui: restored role %q", roleID)
	flashRedirect(w, r, "/admin/ui/roles/"+roleID, "Role restored.", "success")
}

// roleErrorText is the message shown for a refused role change. Errors it
// does not know get fallback, so no internal error text reaches the page.
func roleErrorText(err error, fallback string) string {
	var inUse *service.RoleInUseError
	switch {
	case errors.As(err, &inUse):
		if inUse.Holders == 1 {
			return "1 console account holds this role. Assign it another role first."
		}
		return fmt.Sprintf("%d console accounts hold this role. Assign them another role first.", inUse.Holders)
	case errors.Is(err, store.ErrRoleExists):
		return "A role with that name already exists (archived roles keep their names)."
	case errors.Is(err, store.ErrRoleIsSystem):
		return "System roles cannot be changed or archived."
	case errors.Is(err, store.ErrRoleArchived):
		return "This role is archived. Restore it first."
	case errors.Is(err, store.ErrRoleNotArchived):
		return "This role is not archived."
	case errors.Is(err, service.ErrRoleNameRequired):
		return "Name is required."
	case errors.Is(err, service.ErrRoleNameInvalid):
		return "The name needs at least one letter or digit."
	case errors.Is(err, service.ErrPermissionSubsetViolation):
		return "You can only grant permissions you hold."
	}
	return fallback
}

// uiRoleRoutes registers all /admin/ui/roles/* routes.
func (s *Server) uiRoleRoutes(mux *http.ServeMux) {
	perm := requireUIPermission
	mux.HandleFunc("GET /admin/ui/roles",
		perm(permissions.RoleList, s.handleUIRolesList))
	mux.HandleFunc("GET /admin/ui/roles/new",
		perm(permissions.RoleCreate, s.handleUIRolesNew))
	mux.HandleFunc("POST /admin/ui/roles",
		perm(permissions.RoleCreate, s.handleUIRolesCreate))
	mux.HandleFunc("GET /admin/ui/roles/{role_id}",
		perm(permissions.RoleList, s.handleUIRolesEdit))
	mux.HandleFunc("POST /admin/ui/roles/{role_id}",
		perm(permissions.RoleEdit, s.handleUIRolesUpdate))
	mux.HandleFunc("POST /admin/ui/roles/{role_id}/permissions",
		perm(permissions.RoleAssignPermission, s.handleUIRolesSetPermissions))
	mux.HandleFunc("POST /admin/ui/roles/{role_id}/archive",
		perm(permissions.RoleArchive, s.handleUIRolesArchive))
	mux.HandleFunc("POST /admin/ui/roles/{role_id}/restore",
		perm(permissions.RoleArchive, s.handleUIRolesRestore))
}

// accountName is a console account's username, or uuid itself when the
// account cannot be read.
func (s *Server) accountName(r *http.Request, uuid string) string {
	if uuid == "" || s.adminUserService == nil {
		return uuid
	}
	if u, err := s.adminUserService.GetUser(r.Context(), uuid); err == nil {
		return u.Username
	}
	return uuid
}
