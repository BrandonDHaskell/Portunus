package httpapi

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"time"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/devicesig"
	"github.com/BrandonDHaskell/Portunus/server/internal/pbconvert"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
	"github.com/BrandonDHaskell/Portunus/server/internal/replay"
)

type Dependencies struct {
	Logger            *log.Logger
	Addr              string
	HeartbeatService  *service.HeartbeatService
	AccessService     *service.AccessService
	ProvisionService  *service.ProvisionService
	AdminService      *service.AdminService
	AuthService       *service.AuthService
	AdminUserService  *service.AdminUserService
	RoleService       *service.RoleService
	CredentialService *service.CredentialService
	DoorGrantService  *service.DoorGrantService
	DashboardService  *service.DashboardService
	AccessLogService  *service.AccessLogService
	AuditLogService   *service.AuditLogService
	// HMACSecret is the pre-shared key for X-Portunus-Sig verification.
	// Leave empty to disable HMAC enforcement (not recommended for production).
	HMACSecret string
	// ReplayStore is the shared nonce+timestamp replay-protection store.
	// Must be the same instance used by the gRPC server so nonces are
	// deduplicated across both transports.  Required when HMACSecret is set.
	ReplayStore *replay.Store
	// DeviceAuthMonitor records device requests whose HMAC signature was
	// missing or invalid, per claimed module id. Shared with the gRPC
	// interceptor so both transports report into one place. May be nil.
	DeviceAuthMonitor *service.DeviceAuthMonitor
	// IntegrityMonitor counts records found contradicting themselves; shown
	// on /admin/v1/health. Optional.
	IntegrityMonitor *service.IntegrityMonitor
	// SettingsService and NightlyJobs back the Settings page and its REST
	// routes; both optional (no routes without SettingsService).
	SettingsService *service.SettingsService
	NightlyJobs     *service.NightlyJobs
	// LogArchiver, when set, puts the archive thresholds and backlog on the
	// Settings page and health.
	LogArchiver *service.LogArchiver
	// TLSEnabled controls whether the Secure cookie flag and HSTS header are set.
	TLSEnabled bool
}

type Server struct {
	httpServer        *http.Server
	logger            *log.Logger
	mux               *http.ServeMux
	heartbeatService  *service.HeartbeatService
	accessService     *service.AccessService
	provisionService  *service.ProvisionService
	adminService      *service.AdminService
	authService       *service.AuthService
	adminUserService  *service.AdminUserService
	dashboardService  *service.DashboardService
	accessLogService  *service.AccessLogService
	auditLogService   *service.AuditLogService
	roleService       *service.RoleService
	credentialService *service.CredentialService
	doorGrantService  *service.DoorGrantService
	settingsService   *service.SettingsService
	nightlyJobs       *service.NightlyJobs
	logArchiver       *service.LogArchiver
	hmacSecret        string
	replayStore       *replay.Store
	loginLimiter      *loginLimiter
	deviceAuthMonitor *service.DeviceAuthMonitor
	integrityMonitor  *service.IntegrityMonitor
	tlsEnabled        bool
}

func NewServer(d Dependencies) *Server {
	mux := http.NewServeMux()

	s := &Server{
		logger:            d.Logger,
		mux:               mux,
		heartbeatService:  d.HeartbeatService,
		accessService:     d.AccessService,
		provisionService:  d.ProvisionService,
		adminService:      d.AdminService,
		authService:       d.AuthService,
		adminUserService:  d.AdminUserService,
		dashboardService:  d.DashboardService,
		accessLogService:  d.AccessLogService,
		auditLogService:   d.AuditLogService,
		roleService:       d.RoleService,
		credentialService: d.CredentialService,
		doorGrantService:  d.DoorGrantService,
		settingsService:   d.SettingsService,
		nightlyJobs:       d.NightlyJobs,
		logArchiver:       d.LogArchiver,
		hmacSecret:        d.HMACSecret,
		replayStore:       d.ReplayStore,
		deviceAuthMonitor: d.DeviceAuthMonitor,
		integrityMonitor:  d.IntegrityMonitor,
		// 5 failures from one client host within 60 seconds triggers a 429,
		// whatever usernames were tried.
		loginLimiter: newLoginLimiter(60*time.Second, 5),
		tlsEnabled:   d.TLSEnabled,
	}

	// ── Device endpoints (ESP32 modules) ────────────────────────────────
	mux.HandleFunc("POST /v1/heartbeat", s.handleHeartbeat)
	mux.HandleFunc("POST /v1/access_request", s.handleAccessRequest)
	if d.ProvisionService != nil {
		mux.HandleFunc("POST /v1/provision_credential", s.handleProvisionCredential)
		mux.HandleFunc("POST /v1/sponsor_doors", s.handleSponsorDoors)
	}

	// ── Admin auth endpoints (no permission guard — open to any caller) ─
	if d.AuthService != nil {
		mux.HandleFunc("POST /admin/v1/login", s.handleAdminLogin)
		mux.HandleFunc("POST /admin/v1/logout", requireSession(s.handleAdminLogout))
		mux.HandleFunc("POST /admin/v1/change-password", requireSession(s.handleAdminChangePassword))
		// Health lists failing devices by peer address and claimed module ID:
		// module.list, and no account that must still change its password
		// (SRV-RBAC-04).
		mux.HandleFunc("GET /admin/v1/health", requirePermission(permissions.ModuleList, s.handleAdminHealth))
	}

	// ── Admin endpoints (session + permission required) ─────────────────
	if d.AdminService != nil {
		// Modules
		mux.HandleFunc("GET /admin/v1/modules",
			requirePermission(permissions.ModuleList, s.handleAdminListModules))
		mux.HandleFunc("GET /admin/v1/modules/{module_id}",
			requirePermission(permissions.ModuleGet, s.handleAdminGetModule))
		// Modules appear by reporting in (their ID comes from the hardware)
		// and are commissioned from there; none is ever deleted.
		mux.HandleFunc("POST /admin/v1/modules/{module_id}/commission",
			requirePermission(permissions.ModuleRegister, s.handleAdminCommissionModule))
		mux.HandleFunc("POST /admin/v1/modules/{module_id}/details",
			requirePermission(permissions.ModuleEdit, s.handleAdminUpdateModuleDetails))
		mux.HandleFunc("POST /admin/v1/modules/{module_id}/revoke",
			requirePermission(permissions.ModuleRevoke, s.handleAdminRevokeModule))
		mux.HandleFunc("POST /admin/v1/modules/{module_id}/replace",
			requireAllPermissions([]string{permissions.ModuleRegister, permissions.ModuleRevoke}, s.handleAdminReplaceModule))

		// Doors
		mux.HandleFunc("GET /admin/v1/doors",
			requirePermission(permissions.DoorList, s.handleAdminListDoors))
		mux.HandleFunc("POST /admin/v1/doors",
			requirePermission(permissions.DoorRegister, s.handleAdminRegisterDoor))
		mux.HandleFunc("GET /admin/v1/doors/{door_id}",
			requirePermission(permissions.DoorList, s.handleAdminGetDoor))
		mux.HandleFunc("POST /admin/v1/doors/{door_id}/retire",
			requirePermission(permissions.DoorRetire, s.handleAdminRetireDoor))

		d.Logger.Printf("admin API: ENABLED")
	}

	// ── Credential access endpoints (session + permission required) ──────────
	if d.CredentialService != nil {
		mux.HandleFunc("GET /admin/v1/credentials",
			requirePermission(permissions.CredentialList, s.handleAdminListCredentials))
		mux.HandleFunc("GET /admin/v1/credentials/pending",
			requirePermission(permissions.CredentialList, s.handleAdminListPendingAuthorizations))
		mux.HandleFunc("GET /admin/v1/credentials/{credential_id}",
			requirePermission(permissions.CredentialView, s.handleAdminGetCredential))
		mux.HandleFunc("POST /admin/v1/credentials",
			requirePermission(permissions.CredentialEnroll, s.handleAdminEnrollCredential))
		mux.HandleFunc("POST /admin/v1/credentials/{credential_id}/archive",
			requirePermission(permissions.CredentialArchive, s.handleAdminArchiveCredential))
		mux.HandleFunc("POST /admin/v1/credentials/{credential_id}/reactivate",
			requirePermission(permissions.CredentialReactivate, s.handleAdminReactivateCredential))
		mux.HandleFunc("POST /admin/v1/credentials/{credential_id}/restore",
			requirePermission(permissions.CredentialRestore, s.handleAdminRestoreCredential))
		mux.HandleFunc("POST /admin/v1/credentials/{credential_id}/activate",
			requirePermission(permissions.CredentialActivate, s.handleAdminActivateCredential))
	}

	// ── Door authorization endpoints (session + permission required) ──────
	if d.DoorGrantService != nil {
		mux.HandleFunc("GET /admin/v1/doors/{door_id}/grants",
			requirePermission(permissions.DoorGrantList, s.handleAdminListAuthorizationsByDoor))
		mux.HandleFunc("POST /admin/v1/doors/{door_id}/grants",
			requirePermission(permissions.DoorGrantGrant, s.handleAdminGrantDoorGrant))
		mux.HandleFunc("DELETE /admin/v1/doors/{door_id}/grants/{credential_id}",
			requirePermission(permissions.DoorGrantRevoke, s.handleAdminRevokeDoorGrant))
		mux.HandleFunc("PUT /admin/v1/doors/{door_id}/grants/{credential_id}/schedule",
			requirePermission(permissions.DoorGrantGrant, s.handleAdminSetGrantSchedule))
		mux.HandleFunc("GET /admin/v1/credentials/{credential_id}/grants",
			requirePermission(permissions.DoorGrantList, s.handleAdminListAuthorizationsByCredential))
	}

	// ── Access log (session + access_log.list) ────────────────────────────
	if d.AccessLogService != nil && d.AuthService != nil {
		mux.HandleFunc("GET /admin/v1/access-events",
			requirePermission(permissions.AccessLogList, s.handleAdminListAccessEvents))
	}

	// ── Audit log (session + audit_log.list) ──────────────────────────────
	if d.AuditLogService != nil && d.AuthService != nil {
		mux.HandleFunc("GET /admin/v1/audit",
			requirePermission(permissions.AuditLogList, s.handleAdminListAudit))
	}

	// ── Admin UI (HTML) ────────────────────────────────────────────────────
	if d.AuthService != nil {
		// Auth routes (no permission required — handled per-route).
		mux.HandleFunc("GET /admin/ui/login", s.handleUILogin)
		mux.HandleFunc("POST /admin/ui/login", s.handleUILogin)
		mux.HandleFunc("POST /admin/ui/logout", requireUISession(s.handleUILogout))
		mux.HandleFunc("GET /admin/ui/change-password", requireUISession(s.handleUIChangePassword))
		mux.HandleFunc("POST /admin/ui/change-password", requireUISession(s.handleUIChangePassword))
		mux.HandleFunc("GET /admin/ui/", s.handleUIDashboard)

		// Static assets (no auth required).
		mux.Handle("GET /admin/ui/static/", http.StripPrefix("/admin/ui/static/", staticHandler()))
	}
	if d.AdminUserService != nil {
		s.uiUserRoutes(mux)
	}
	if d.RoleService != nil {
		s.uiRoleRoutes(mux)
	}
	if d.CredentialService != nil {
		s.uiCredentialRoutes(mux)
	}
	if d.AdminService != nil {
		s.uiModuleRoutes(mux)
	}
	if d.AccessLogService != nil && d.AuthService != nil {
		s.uiAccessLogRoutes(mux)
	}
	if d.AuditLogService != nil && d.AuthService != nil {
		s.uiAuditLogRoutes(mux)
	}
	if d.SettingsService != nil && d.AuthService != nil {
		s.settingsRoutes(mux)
	}

	// Build middleware chain: logging → HMAC (if set) → HSTS (if TLS) → UI CSP → session → mux
	var handler http.Handler = mux

	if d.AuthService != nil {
		// Inside the session middleware: it needs the session.
		handler = s.uiNavBadges(handler)
		handler = sessionMiddleware(d.AuthService, handler)
		// Outside the session check, so its redirects carry the policy too.
		handler = uiSecurityHeaders(handler)
	}

	if d.TLSEnabled {
		handler = hstsMiddleware(handler)
		d.Logger.Printf("HSTS: ENABLED")
	}

	if d.HMACSecret != "" {
		handler = hmacAuthMiddleware(d.Logger, d.HMACSecret, d.DeviceAuthMonitor, handler)
		d.Logger.Printf("HMAC request signing enforcement: ENABLED")
	} else {
		d.Logger.Printf("HMAC request signing enforcement: DISABLED (set PORTUNUS_HMAC_SECRET to enable)")
	}
	// SameSite=Strict alone lets another service on the same host, a
	// different port, post with the console cookie: refuse cross-origin
	// browser writes, and REST bodies that are not JSON (a text/plain form
	// post is a "simple" request a browser sends without asking) (SRV-AUTH-03).
	handler = requireJSONBody(handler)
	handler = http.NewCrossOriginProtection().Handler(handler)
	handler = requestIPMiddleware(handler)
	handler = loggingMiddleware(d.Logger, handler)

	s.httpServer = &http.Server{
		Addr:              d.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		// A client that sends headers and then trickles a body, or never
		// reads the reply, must not hold a connection forever (SRV-CFG-03).
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	return s
}

func (s *Server) Handler() http.Handler { return s.httpServer.Handler }

// actorOf returns the acting admin's UUID for audit attribution, or "" when
// the request carries no session.
func actorOf(r *http.Request) string {
	if sess := sessionFromContext(r.Context()); sess != nil {
		return sess.AdminUUID
	}
	return ""
}

// requestIPMiddleware records the client address in the request context so
// audit entries written in the service layer say where an action came from.
func requestIPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(service.WithRequestIP(r.Context(), r.RemoteAddr)))
	})
}

// Serve serves plain HTTP on a listener main.go bound before startup wrote
// anything, so a port already in use fails startup early.
func (s *Server) Serve(l net.Listener) error {
	return s.httpServer.Serve(l)
}

// ServeTLS serves TLS on l with an in-memory certificate. Both the prod path
// (cert loaded from PEM files) and the ci path (ephemeral self-signed cert)
// converge here, so the handshake code exercised in CI is the same code that
// serves prod. NextProtos is left to the standard library so HTTP/2 and
// HTTP/1.1 are negotiated as before.
func (s *Server) ServeTLS(l net.Listener, cert tls.Certificate) error {
	s.httpServer.TLSConfig = &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	return s.httpServer.ServeTLS(l, "", "")
}

func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	var req types.HeartbeatRequest
	protoReq := isProtobuf(r)

	if protoReq {
		var pbReq pb.HeartbeatRequest
		if err := readProto(r, &pbReq); err != nil {
			writeError(w, http.StatusBadRequest, "bad_proto", "invalid protobuf body")
			return
		}
		req = heartbeatRequestFromProto(&pbReq)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
			return
		}
	}

	resp, err := s.heartbeatService.Record(r.Context(), req)
	if err != nil {
		if errors.Is(err, service.ErrInvalidModuleID) {
			writeError(w, http.StatusBadRequest, "invalid_module_id", err.Error())
			return
		}
		s.logger.Printf("heartbeat error: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "unexpected server error")
		return
	}

	if protoReq {
		writeProto(w, http.StatusOK, heartbeatResponseToProto(resp))
	} else {
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) handleAccessRequest(w http.ResponseWriter, r *http.Request) {
	var req types.AccessRequest
	protoReq := isProtobuf(r)

	if protoReq {
		var pbReq pb.AccessRequest
		if err := readProto(r, &pbReq); err != nil {
			writeError(w, http.StatusBadRequest, "bad_proto", "invalid protobuf body")
			return
		}
		req = accessRequestFromProto(&pbReq)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
			return
		}
	}

	if !s.checkReplay(w, req.ModuleID, req.Nonce, req.RequestedAt) {
		return
	}

	resp, err := s.accessService.Decide(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidModuleID):
			writeError(w, http.StatusBadRequest, "invalid_module_id", err.Error())
			return
		case errors.Is(err, service.ErrInvalidCardUID):
			writeError(w, http.StatusBadRequest, "invalid_card_uid", err.Error())
			return
		default:
			s.logger.Printf("access_request error: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "unexpected server error")
			return
		}
	}

	if sig := devicesig.AccessResponseSig(s.hmacSecret, req.ModuleID, req.CardUID, req.Nonce, resp.Granted); sig != "" {
		w.Header().Set("X-Portunus-Sig", sig)
	}

	if !resp.Known {
		if protoReq {
			writeProto(w, http.StatusForbidden, accessResponseToProto(resp))
		} else {
			writeJSON(w, http.StatusForbidden, resp)
		}
		return
	}

	if protoReq {
		writeProto(w, http.StatusOK, accessResponseToProto(resp))
	} else {
		writeJSON(w, http.StatusOK, resp)
	}
}

func (s *Server) handleProvisionCredential(w http.ResponseWriter, r *http.Request) {
	var req types.ProvisionCredentialRequest
	protoReq := isProtobuf(r)

	if protoReq {
		var pbReq pb.ProvisionCredentialRequest
		if err := readProto(r, &pbReq); err != nil {
			writeError(w, http.StatusBadRequest, "bad_proto", "invalid protobuf body")
			return
		}
		req = provisionRequestFromProto(&pbReq)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
			return
		}
	}

	if !s.checkReplay(w, req.ModuleID, req.Nonce, req.RequestedAt) {
		return
	}

	resp, err := s.provisionService.Provision(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidModuleID):
			writeError(w, http.StatusBadRequest, "invalid_module_id", err.Error())
			return
		case errors.Is(err, service.ErrProvisionCredentialUIDRequired):
			writeError(w, http.StatusBadRequest, "invalid_credential_uid", err.Error())
			return
		default:
			s.logger.Printf("provision_credential error: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "unexpected server error")
			return
		}
	}

	if !resp.Known {
		writeError(w, http.StatusForbidden, "unknown_module", "module is not registered")
		return
	}

	if protoReq {
		writeProto(w, http.StatusOK, provisionResponseToProto(resp))
	} else {
		writeJSON(w, http.StatusOK, resp)
	}
}

// handleSponsorDoors handles POST /v1/sponsor_doors: the doors a sponsor can
// hand on, for a PEU's door picker. The reply is signed (X-Portunus-Sig) so
// the PEU shows only names the server sent.
func (s *Server) handleSponsorDoors(w http.ResponseWriter, r *http.Request) {
	var req types.SponsorDoorsRequest
	protoReq := isProtobuf(r)
	if protoReq {
		var pbReq pb.SponsorDoorsRequest
		if err := readProto(r, &pbReq); err != nil {
			writeError(w, http.StatusBadRequest, "bad_proto", "invalid protobuf body")
			return
		}
		req = pbconvert.SponsorDoorsRequestFromProto(&pbReq)
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_json", "invalid JSON body")
			return
		}
	}
	if !s.checkReplay(w, req.ModuleID, req.Nonce, req.RequestedAt) {
		return
	}
	resp, err := s.provisionService.SponsorDoors(r.Context(), req)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidModuleID):
			writeError(w, http.StatusBadRequest, "invalid_module_id", err.Error())
		case errors.Is(err, service.ErrProvisionCredentialUIDRequired):
			writeError(w, http.StatusBadRequest, "invalid_sponsor_uid", err.Error())
		default:
			s.logger.Printf("sponsor_doors error: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "unexpected server error")
		}
		return
	}
	if !resp.Known {
		writeError(w, http.StatusForbidden, "unknown_module", "module is not registered")
		return
	}
	pbResp := pbconvert.SponsorDoorsResponseToProto(resp)
	if sig := devicesig.SponsorDoorsResponseSig(s.hmacSecret, req.ModuleID, req.Nonce, int32(pbResp.GetStatus()),
		resp.DoorsDigest, resp.Truncated, resp.DoorNames); sig != "" {
		w.Header().Set("X-Portunus-Sig", sig)
	}
	if protoReq {
		writeProto(w, http.StatusOK, pbResp)
	} else {
		writeJSON(w, http.StatusOK, resp)
	}
}

// checkReplay enforces replay protection on a signed device request (access
// or provision) when HMAC is enabled: a nonce is required, and the nonce and
// timestamp must pass the shared replay store, which the gRPC transport uses
// too. It writes the error and returns false when the request must stop.
func (s *Server) checkReplay(w http.ResponseWriter, moduleID string, nonce []byte, requestedAt string) bool {
	if s.hmacSecret == "" {
		return true
	}
	if len(nonce) == 0 {
		writeError(w, http.StatusUnauthorized, "missing_nonce", "nonce is required for this request")
		return false
	}
	if s.replayStore != nil {
		if err := s.replayStore.Check(moduleID, hex.EncodeToString(nonce), requestedAt); err != nil {
			writeError(w, http.StatusUnauthorized, "replay", err.Error())
			return false
		}
	}
	return true
}
