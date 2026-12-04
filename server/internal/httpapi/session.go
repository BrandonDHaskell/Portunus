package httpapi

import (
	"context"
	"net/http"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
)

const sessionCookieName = "portunus_session"

type contextKey string

const (
	sessionKey   contextKey = "admin_session"
	forbiddenKey contextKey = "forbidden_recorder"
)

// recordForbidden audits a change request the route guard refused for a
// permission the session lacks (SRV-ARCH-03). Reads are not recorded: a page
// a role cannot see is not an attempt to change anything.
func recordForbidden(r *http.Request, missing string) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return
	}
	auth, _ := r.Context().Value(forbiddenKey).(*service.AuthService)
	sess := sessionFromContext(r.Context())
	if auth == nil || sess == nil {
		return
	}
	route := r.Pattern
	if route == "" {
		route = r.Method + " " + r.URL.Path
	}
	auth.RecordForbidden(r.Context(), sess.AdminUUID, route, r.URL.Path, missing)
}

func sessionFromContext(ctx context.Context) *service.AdminSession {
	s, _ := ctx.Value(sessionKey).(*service.AdminSession)
	return s
}

func withSession(ctx context.Context, sess *service.AdminSession) context.Context {
	return context.WithValue(ctx, sessionKey, sess)
}

// sessionMiddleware resolves the session cookie on every request. If a valid
// session is found it is injected into the request context. Requests with no
// cookie or an invalid/expired session pass through with no session in context.
func sessionMiddleware(authSvc *service.AuthService, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName)
		if err == nil && cookie.Value != "" {
			sess, err := authSvc.ResolveSession(r.Context(), cookie.Value)
			if err == nil {
				ctx := withSession(r.Context(), sess)
				r = r.WithContext(context.WithValue(ctx, forbiddenKey, authSvc))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// requireSession wraps a handler and rejects requests with no valid session.
func requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sessionFromContext(r.Context()) == nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "valid session required")
			return
		}
		next(w, r)
	}
}

// requirePermission wraps a handler and enforces:
//  1. A valid session is present.
//  2. The session carries the required permission.
//  3. The session does not have must_change_pw set (except for the change-password
//     endpoint, which uses requireSession directly).
func requirePermission(perm string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFromContext(r.Context())
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "valid session required")
			return
		}
		if sess.MustChangePW {
			writeError(w, http.StatusForbidden, "password_change_required",
				"you must change your password before performing other actions")
			return
		}
		if !sess.HasPermission(perm) {
			recordForbidden(r, perm)
			writeError(w, http.StatusForbidden, "forbidden", "insufficient permissions")
			return
		}
		next(w, r)
	}
}

// hstsMiddleware adds Strict-Transport-Security to every response. Only wire
// this in when the server is running with TLS.
func hstsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		next.ServeHTTP(w, r)
	})
}

// setSessionCookie writes the session cookie with HttpOnly + SameSite=Strict.
// The Secure flag is only set when tls is true.
func setSessionCookie(w http.ResponseWriter, sessionID string, tls bool) {
	// Secure follows TLS: prod refuses to start without TLS (config.Validate),
	// and the local profile serves plain HTTP where a Secure cookie is dropped.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is tls, see above
		Name:     sessionCookieName,
		Value:    sessionID,
		Path:     "/admin/",
		HttpOnly: true,
		Secure:   tls,
		SameSite: http.SameSiteStrictMode,
	})
}

// clearSessionCookie expires the session cookie with the same attributes it
// was set with.
func clearSessionCookie(w http.ResponseWriter, tls bool) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is tls, as in setSessionCookie
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/admin/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   tls,
		SameSite: http.SameSiteStrictMode,
	})
}
