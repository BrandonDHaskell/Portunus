package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

const (
	sessionDuration = 8 * time.Hour
	bcryptCost      = 12
	bcryptMaxLen    = 72
)

// dummyHash is a bcrypt hash of a fixed string computed once at first use.
// It is compared against the supplied password on the "user not found" path so
// that both paths spend the same bcrypt work before returning ErrInvalidCredentials,
// preventing username-enumeration via response timing (F-2).
var (
	dummyHashOnce sync.Once
	dummyHash     []byte
)

// compareHashAndPassword is a variable so tests can count comparisons.
var compareHashAndPassword = bcrypt.CompareHashAndPassword

func getDummyHash() []byte {
	dummyHashOnce.Do(func() {
		h, _ := bcrypt.GenerateFromPassword([]byte("portunus-timing-dummy-constant"), bcryptCost)
		dummyHash = h
	})
	return dummyHash
}

var (
	ErrInvalidCredentials   = errors.New("invalid username or password")
	ErrAccountArchived      = errors.New("account is archived")
	ErrPasswordChangeFailed = errors.New("password change failed")
)

// AdminSession is the resolved identity injected into request context after
// session validation.
type AdminSession struct {
	AdminUUID    string
	Username     string
	RoleID       string
	MustChangePW bool
	Permissions  map[string]struct{}
}

// HasPermission reports whether the session carries the given permission.
func (s *AdminSession) HasPermission(p string) bool {
	_, ok := s.Permissions[p]
	return ok
}

// AuthService handles admin authentication: bootstrap, login, logout, session
// resolution, and password changes.
type AuthService struct {
	users           store.AdminUserStore
	sessions        store.SessionStore
	roles           store.RoleStore
	logger          *log.Logger
	bootstrapPWFile string           // path to write the initial admin password; empty → log it
	auditStore      store.AuditStore // nil disables auditing (tests only)
}

func NewAuthService(
	users store.AdminUserStore,
	sessions store.SessionStore,
	roles store.RoleStore,
	logger *log.Logger,
	audit store.AuditStore,
) *AuthService {
	return &AuthService{users: users, sessions: sessions, roles: roles, logger: logger, auditStore: audit}
}

// SetBootstrapPasswordFile configures the path where the initial admin password
// is written on first boot instead of to the log stream (F-9).  The file is
// created with mode 0600 so only the service user can read it.
// Call before Bootstrap.  An empty path reverts to logging (test/dev use only).
func (s *AuthService) SetBootstrapPasswordFile(path string) {
	s.bootstrapPWFile = path
}

// Bootstrap checks whether any admin user exists. If none does, it creates the
// initial "admin" account, generates a random password, prints it to the
// logger (stdout), and sets must_change_pw = 1.
func (s *AuthService) Bootstrap(ctx context.Context) error {
	exists, err := s.users.AnyAdminExists(ctx)
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	if exists {
		return nil
	}

	password, err := generateRandomPassword()
	if err != nil {
		return fmt.Errorf("bootstrap: generate password: %w", err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return fmt.Errorf("bootstrap: hash password: %w", err)
	}

	uuid, err := generateUUID()
	if err != nil {
		return fmt.Errorf("bootstrap: generate uuid: %w", err)
	}

	err = audited(ctx, s.auditStore, func(ctx context.Context) error {
		return s.users.CreateAdminUser(ctx, uuid, "admin", string(hash), adminRoleID)
	}, func(err error) []store.AuditEntry {
		if err != nil {
			return nil // nothing was created; startup fails with the error
		}
		return []store.AuditEntry{{
			Action:       ActionAdminUserCreated,
			ResourceType: "admin_user",
			ResourceID:   uuid,
			Details:      auditDetails(map[string]any{"username": "admin", "role_id": adminRoleID, "via": "first_run"}),
		}}
	})
	if err != nil {
		return fmt.Errorf("bootstrap: create admin user: %w", err)
	}

	if s.bootstrapPWFile != "" {
		content := fmt.Sprintf("username: admin\npassword: %s\n", password)
		if err := os.WriteFile(s.bootstrapPWFile, []byte(content), 0o600); err != nil {
			// Fall back to logging if we can't write the file.
			s.logger.Printf("WARNING: could not write bootstrap password file %q: %v — printing to log instead", s.bootstrapPWFile, err)
			s.logger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			s.logger.Printf("FIRST RUN — initial admin account created")
			s.logger.Printf("  username: admin")
			s.logger.Printf("  password: %s", password)
			s.logger.Printf("  You will be required to change this password on first login.")
			s.logger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		} else {
			s.logger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
			s.logger.Printf("FIRST RUN — initial admin account created")
			s.logger.Printf("  username: admin")
			s.logger.Printf("  password written to: %s  (removed when admin changes it)", s.bootstrapPWFile)
			s.logger.Printf("  You will be required to change this password on first login.")
			s.logger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		}
	} else {
		s.logger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
		s.logger.Printf("FIRST RUN — initial admin account created")
		s.logger.Printf("  username: admin")
		s.logger.Printf("  password: %s", password)
		s.logger.Printf("  You will be required to change this password on first login.")
		s.logger.Printf("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	}

	return nil
}

// Why a sign-in was refused, in its admin_user.login_failed entry.
const (
	loginFailUnknownUser = "unknown_user"
	loginFailPassword    = "wrong_password"
	loginFailArchived    = "archived"
	loginFailExpired     = "expired"
	loginFailNoRole      = "no_role"
	loginFailLockedOut   = "locked_out"
)

// Login validates credentials and returns a new session ID on success. Every
// attempt is audited (audit Q10): a sign-in as admin_user.login in the same
// write as its session, a refusal as admin_user.login_failed with why. A
// refusal names the account only when it exists, so a password typed into
// the username field is never recorded.
func (s *AuthService) Login(ctx context.Context, username, password string) (string, error) {
	user, err := s.users.GetAdminUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// Run a dummy bcrypt compare so that a missing username takes the
			// same wall-clock time as a present-but-wrong-password attempt,
			// preventing username enumeration via response timing (F-2).
			_ = compareHashAndPassword(getDummyHash(), []byte(password))
			s.loginFailed(ctx, "", loginFailUnknownUser)
			return "", ErrInvalidCredentials
		}
		return "", fmt.Errorf("login: %w", err)
	}

	// Compare before any account-state check so archived, expired and
	// role-less accounts cost the same bcrypt work as a wrong password (F-2).
	if err := compareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		s.loginFailed(ctx, user.UUID, loginFailPassword)
		return "", ErrInvalidCredentials
	}

	switch {
	case user.Archived:
		s.loginFailed(ctx, user.UUID, loginFailArchived)
		return "", ErrAccountArchived
	case user.ExpiresAt != nil && time.Now().UTC().After(*user.ExpiresAt):
		s.loginFailed(ctx, user.UUID, loginFailExpired)
		return "", ErrInvalidCredentials
	case user.RoleID == "":
		s.loginFailed(ctx, user.UUID, loginFailNoRole)
		return "", ErrInvalidCredentials
	}

	sessionID, err := generateSessionID()
	if err != nil {
		return "", fmt.Errorf("login: generate session: %w", err)
	}

	now := time.Now().UTC()
	err = audited(ctx, s.auditStore, func(ctx context.Context) error {
		if err := s.sessions.CreateSession(ctx, sessionID, user.UUID, now.Add(sessionDuration)); err != nil {
			return fmt.Errorf("login: create session: %w", err)
		}
		return s.users.UpdateLastLogin(ctx, user.UUID, now)
	}, func(err error) []store.AuditEntry {
		if err != nil {
			return nil // a server fault, not a refusal; the caller logs it
		}
		return []store.AuditEntry{{
			ActorUUID:    user.UUID,
			Action:       ActionAdminUserLogin,
			ResourceType: "admin_user",
			ResourceID:   user.UUID,
			Details:      auditDetails(map[string]any{"role_id": user.RoleID}),
		}}
	})
	if err != nil {
		return "", err
	}
	return sessionID, nil
}

// LoginLockedOut records a sign-in refused because its address made too many
// failed attempts. The password was not checked.
func (s *AuthService) LoginLockedOut(ctx context.Context) {
	s.loginFailed(ctx, "", loginFailLockedOut)
}

// RecordForbidden records a change request refused because the account's
// role lacks a permission the route needs (SRV-ARCH-03). route is the
// matched route pattern, so entries for one route group together.
func (s *AuthService) RecordForbidden(ctx context.Context, adminUUID, route, path, missing string) {
	recordEvent(ctx, s.auditStore, store.AuditEntry{
		ActorUUID:    adminUUID,
		Action:       ActionRequestForbidden,
		ResourceType: "route",
		ResourceID:   route,
		Result:       "failure",
		Details:      auditDetails(map[string]any{"reason": "permission_not_held", "permission": missing, "path": path}),
	})
}

// RecordStartup records the configuration the server started with as
// system.start (audit Q10), so a change between restarts shows in the log.
// It changes nothing else, so a failed write is only returned to be logged.
func RecordStartup(ctx context.Context, as store.AuditStore, config map[string]any) error {
	if as == nil {
		return nil
	}
	return as.RecordAuditEntry(ctx, fillAudit(ctx, []store.AuditEntry{{
		Action:       ActionSystemStart,
		ResourceType: "system",
		Details:      auditDetails(config),
	}})[0])
}

func (s *AuthService) loginFailed(ctx context.Context, uuid, reason string) {
	recordEvent(ctx, s.auditStore, store.AuditEntry{
		ActorUUID:    uuid,
		Action:       ActionAdminUserLoginFailed,
		ResourceType: "admin_user",
		ResourceID:   uuid,
		Result:       "failure",
		Details:      auditDetails(map[string]any{"reason": reason}),
	})
}

// Logout deletes the session and records the revocation against its owner.
func (s *AuthService) Logout(ctx context.Context, sessionID string) error {
	owner := ""
	if sess, err := s.sessions.GetSession(ctx, sessionID); err == nil {
		owner = sess.AdminUUID
	}
	return audited(ctx, s.auditStore, func(ctx context.Context) error {
		return s.sessions.DeleteSession(ctx, sessionID)
	}, func(err error) []store.AuditEntry {
		result := "success"
		if err != nil {
			result = "failure"
		}
		return []store.AuditEntry{{
			ActorUUID:    owner,
			Action:       ActionAdminUserLogout,
			ResourceType: "admin_user",
			ResourceID:   owner,
			Result:       result,
			Details:      auditDetails(map[string]any{"sessions_revoked": 1}),
		}}
	})
}

// ResolveSession looks up a session by ID, verifies it is not expired, loads
// the associated admin user, and returns an AdminSession with the user's role
// permissions resolved.
func (s *AuthService) ResolveSession(ctx context.Context, sessionID string) (*AdminSession, error) {
	sess, err := s.sessions.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}

	if time.Now().UTC().After(sess.ExpiresAt) {
		_ = s.sessions.DeleteSession(ctx, sessionID)
		return nil, store.ErrNotFound
	}

	user, err := s.users.GetAdminUserByUUID(ctx, sess.AdminUUID)
	if err != nil {
		return nil, fmt.Errorf("resolve session: load user: %w", err)
	}

	// Reject sessions for archived or expired accounts without invalidating the
	// session token (the user should see "invalid credentials" rather than a hint).
	if user.Archived {
		return nil, store.ErrNotFound
	}

	if user.ExpiresAt != nil && time.Now().UTC().After(*user.ExpiresAt) {
		return nil, store.ErrNotFound
	}

	// A user with no role holds no permissions. Fail closed: never default an
	// unassigned account to the superuser role.
	roleID := user.RoleID
	if roleID == "" {
		return nil, store.ErrNotFound
	}

	perms, err := s.roles.GetRolePermissions(ctx, roleID)
	if err != nil {
		return nil, fmt.Errorf("resolve session: load permissions: %w", err)
	}

	permSet := make(map[string]struct{}, len(perms))
	for _, p := range perms {
		permSet[p] = struct{}{}
	}

	return &AdminSession{
		AdminUUID:    user.UUID,
		Username:     user.Username,
		RoleID:       roleID,
		MustChangePW: user.MustChangePW,
		Permissions:  permSet,
	}, nil
}

// ChangePassword verifies the current password and replaces it with the new one.
// Clears must_change_pw on success.
func (s *AuthService) ChangePassword(ctx context.Context, adminUUID, currentPassword, newPassword string) error {
	user, err := s.users.GetAdminUserByUUID(ctx, adminUUID)
	if err != nil {
		return fmt.Errorf("change password: %w", err)
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(currentPassword)); err != nil {
		return ErrInvalidCredentials
	}

	if len(newPassword) < 12 {
		return fmt.Errorf("%w: password must be at least 12 characters", ErrPasswordChangeFailed)
	}
	if len(newPassword) > bcryptMaxLen {
		return fmt.Errorf("%w: password must not exceed %d characters", ErrPasswordChangeFailed, bcryptMaxLen)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcryptCost)
	if err != nil {
		return fmt.Errorf("change password: hash: %w", err)
	}

	err = audited(ctx, s.auditStore, func(ctx context.Context) error {
		if err := s.users.UpdatePasswordHash(ctx, adminUUID, string(hash)); err != nil {
			return err
		}
		// Revoke all sessions so the new password takes effect everywhere and
		// any previously issued (or stolen) token is invalidated. The user must
		// log in again.
		if err := s.sessions.DeleteSessionsForAdmin(ctx, adminUUID); err != nil {
			return fmt.Errorf("change password: revoke sessions: %w", err)
		}
		return nil
	}, func(err error) []store.AuditEntry {
		result := "success"
		if err != nil {
			result = "failure"
		}
		return []store.AuditEntry{{
			ActorUUID:    adminUUID,
			Action:       ActionAdminUserPasswordChange,
			ResourceType: "admin_user",
			ResourceID:   adminUUID,
			Result:       result,
			Details:      auditDetails(map[string]any{"all_sessions_revoked": err == nil}),
		}}
	})
	if err != nil {
		return err
	}
	s.removeBootstrapPasswordFile(user.Username)
	return nil
}

// removeBootstrapPasswordFile deletes the first-run password file once the
// account it names has chosen its own password: until then it holds a live
// credential, and it goes into every copy of the data directory (SRV-DEP-03).
// A file naming another account, or none, is left alone.
func (s *AuthService) removeBootstrapPasswordFile(username string) {
	if s.bootstrapPWFile == "" {
		return
	}
	data, err := os.ReadFile(s.bootstrapPWFile)
	if err != nil {
		return // already gone, or unreadable: nothing to do
	}
	first, _, _ := strings.Cut(string(data), "\n")
	if strings.TrimSpace(strings.TrimPrefix(first, "username:")) != username {
		return
	}
	if err := os.Remove(s.bootstrapPWFile); err != nil {
		s.logger.Printf("WARNING: could not remove the first-run password file %q: %v; delete it by hand", s.bootstrapPWFile, err)
		return
	}
	s.logger.Printf("first-run password file %q removed: %s has its own password now", s.bootstrapPWFile, username)
}

func generateSessionID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func generateRandomPassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// generateUUID produces a v4 UUID using crypto/rand.
func generateUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant RFC 4122
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
