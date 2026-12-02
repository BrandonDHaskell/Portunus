package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
)

// ErrResetOwnPassword refuses a reset of the caller's own account: knowing
// the current password, they use Change Password instead.
var ErrResetOwnPassword = errors.New("use Change Password for your own account")

// ResetPassword gives another console account a new temporary password and
// returns it, the only time it is ever available. The account must change
// it at its next sign-in, and every session it has is ended. A caller cannot
// reset their own account, nor one holding a permission they do not. The
// audit entry never contains the password.
func (s *AdminUserService) ResetPassword(ctx context.Context, callerUUID string, callerPerms map[string]struct{}, targetUUID string) (string, error) {
	fail := func(reason string, err error) (string, error) {
		s.recordAudit(ctx, callerUUID, ActionAdminUserPasswordReset, targetUUID, "failure",
			auditDetails(map[string]any{"reason": reason}))
		return "", err
	}
	if targetUUID == callerUUID {
		return fail("own_account", ErrResetOwnPassword)
	}
	target, err := s.loadTargetWithinCaller(ctx, targetUUID, callerPerms)
	switch {
	case errors.Is(err, ErrAdminUserNotFound):
		return fail("not_found", err)
	case errors.Is(err, ErrTargetOutranksCaller):
		return fail("target_outranks_caller", err)
	case err != nil:
		return fail("error", err)
	}
	password, err := s.resetPassword(ctx, target.UUID)
	if err != nil {
		return fail("error", err)
	}
	s.recordAudit(ctx, callerUUID, ActionAdminUserPasswordReset, target.UUID, "success",
		auditDetails(map[string]any{"sessions_ended": true}))
	return password, nil
}

// HostActor is the operator running a host command, for its audit entry.
type HostActor struct {
	OSUser string
	Host   string
}

// HostResetResult reports what ResetPasswordFromHost changed.
type HostResetResult struct {
	Password      string
	AdminUUID     string
	Reenabled     bool // the account had been disabled
	ExpiryCleared bool // the account's expiry had passed
}

// ResetPasswordFromHost is the break-glass reset, run on the server host by
// `portunus-server admin reset-password` when no admin can sign in. It needs
// no console session; its audit entry names the OS user and host as a cli
// actor. With enable it also re-enables a disabled account and clears an
// expiry that has passed, so the account can sign in again.
func (s *AdminUserService) ResetPasswordFromHost(ctx context.Context, actor HostActor, username string, enable bool) (HostResetResult, error) {
	details := map[string]any{"os_user": actor.OSUser, "host": actor.Host, "username": username}
	var res HostResetResult
	var resourceID string
	err := func() error {
		user, err := s.users.GetAdminUserByUsername(ctx, username)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				details["reason"] = "not_found"
				return ErrAdminUserNotFound
			}
			return fmt.Errorf("load user: %w", err)
		}
		resourceID, res.AdminUUID = user.UUID, user.UUID
		if res.Password, err = s.resetPassword(ctx, user.UUID); err != nil {
			return err
		}
		if enable && !user.Enabled {
			if err := s.users.SetAdminUserEnabled(ctx, user.UUID, true); err != nil {
				return fmt.Errorf("re-enable: %w", err)
			}
			res.Reenabled = true
		}
		if enable && user.ExpiresAt != nil && time.Now().UTC().After(*user.ExpiresAt) {
			if err := s.users.SetAdminUserExpiry(ctx, user.UUID, nil); err != nil {
				return fmt.Errorf("clear expiry: %w", err)
			}
			res.ExpiryCleared = true
		}
		return nil
	}()
	result := "success"
	if err != nil {
		result = "failure"
		if details["reason"] == nil {
			details["reason"] = "error"
		}
	} else {
		details["sessions_ended"] = true
		details["reenabled"] = res.Reenabled
		details["expiry_cleared"] = res.ExpiryCleared
	}
	writeAudit(ctx, s.auditStore, store.AuditEntry{
		ActorType:    store.ActorTypeCLI,
		Action:       ActionAdminUserPasswordReset,
		ResourceType: "admin_user",
		ResourceID:   resourceID,
		Result:       result,
		Details:      auditDetails(details),
	})
	if err != nil {
		return HostResetResult{}, err
	}
	return res, nil
}

// resetPassword sets a fresh temporary password, forced to change, and ends
// every session of the account so nobody stays signed in on the old one.
func (s *AdminUserService) resetPassword(ctx context.Context, adminUUID string) (string, error) {
	if s.sessions == nil {
		return "", errors.New("reset password: no session store wired")
	}
	password, err := generateRandomPassword()
	if err != nil {
		return "", fmt.Errorf("reset password: generate: %w", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return "", fmt.Errorf("reset password: hash: %w", err)
	}
	if err := s.users.ResetPassword(ctx, adminUUID, string(hash)); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", ErrAdminUserNotFound
		}
		return "", fmt.Errorf("reset password: %w", err)
	}
	if err := s.sessions.DeleteSessionsForAdmin(ctx, adminUUID); err != nil {
		return "", fmt.Errorf("reset password: end sessions: %w", err)
	}
	return password, nil
}
