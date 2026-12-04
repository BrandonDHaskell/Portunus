package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

// handleAdminLogin handles POST /admin/v1/login.
// Body: {"username": "...", "password": "..."}
func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}
	if body.Username == "" || body.Password == "" {
		writeError(w, http.StatusBadRequest, "missing_fields", "username and password are required")
		return
	}

	sessionID, outcome := s.login(r, body.Username, body.Password)
	switch outcome {
	case loginLockedOut:
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "too many failed login attempts, try again later")
		return
	case loginRefused:
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "invalid username or password")
		return
	case loginFault:
		writeError(w, http.StatusInternalServerError, "internal_error", "login failed")
		return
	}
	setSessionCookie(w, sessionID, s.tlsEnabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type loginOutcome int

const (
	loginOK loginOutcome = iota
	loginLockedOut
	loginRefused
	loginFault
)

// login runs one sign-in attempt for either login route, counted against the
// client's limit before the password is checked. A lockout is audited too:
// AuthService.Login audits the rest.
func (s *Server) login(r *http.Request, username, password string) (string, loginOutcome) {
	at, ok := s.loginLimiter.Attempt(r.RemoteAddr)
	if !ok {
		s.authService.LoginLockedOut(r.Context())
		return "", loginLockedOut
	}
	sessionID, err := s.authService.Login(r.Context(), username, password)
	switch {
	case err == nil:
		s.loginLimiter.Reset(r.RemoteAddr)
		return sessionID, loginOK
	case errors.Is(err, service.ErrInvalidCredentials) || errors.Is(err, service.ErrAccountArchived):
		return "", loginRefused
	default:
		s.loginLimiter.Forget(r.RemoteAddr, at)
		s.logger.Printf("login error: %v", err)
		return "", loginFault
	}
}

// handleAdminLogout handles POST /admin/v1/logout.
// Requires a valid session (enforced by requireSession in the route).
func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		clearSessionCookie(w, s.tlsEnabled)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	if err := s.authService.Logout(r.Context(), cookie.Value); err != nil {
		s.logger.Printf("logout error: %v", err)
	}

	clearSessionCookie(w, s.tlsEnabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAdminChangePassword handles POST /admin/v1/change-password.
// Requires a valid session. Does NOT require a specific permission — any
// authenticated admin can change their own password.
// Body: {"current_password": "...", "new_password": "..."}
func (s *Server) handleAdminChangePassword(w http.ResponseWriter, r *http.Request) {
	sess := sessionFromContext(r.Context())
	if sess == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "valid session required")
		return
	}

	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
		return
	}
	if body.CurrentPassword == "" || body.NewPassword == "" {
		writeError(w, http.StatusBadRequest, "missing_fields", "current_password and new_password are required")
		return
	}

	err := s.authService.ChangePassword(r.Context(), sess.AdminUUID, body.CurrentPassword, body.NewPassword)
	if err != nil {
		if errors.Is(err, service.ErrInvalidCredentials) {
			writeError(w, http.StatusUnauthorized, "invalid_credentials", "current password is incorrect")
			return
		}
		if errors.Is(err, service.ErrPasswordChangeFailed) {
			writeError(w, http.StatusBadRequest, "password_change_failed", err.Error())
			return
		}
		s.logger.Printf("change-password error: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "password change failed")
		return
	}

	s.logger.Printf("admin: password changed for user %q", sess.Username)
	clearSessionCookie(w, s.tlsEnabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
