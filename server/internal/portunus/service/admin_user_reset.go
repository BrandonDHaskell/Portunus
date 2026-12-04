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
	password, hash, err := newTemporaryPassword()
	if err != nil {
		return "", err
	}
	err = s.auditedAccount(ctx, callerUUID, ActionAdminUserPasswordReset, targetUUID, func(ctx context.Context) error {
		if targetUUID == callerUUID {
			return ErrResetOwnPassword
		}
		if _, err := s.loadTargetWithinCaller(ctx, targetUUID, callerPerms); err != nil {
			return err
		}
		return s.setTemporaryPassword(ctx, targetUUID, hash)
	}, func(err error) map[string]any {
		if err != nil {
			return nil
		}
		return map[string]any{"sessions_ended": true}
	})
	if err != nil {
		return "", err
	}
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
	Restored      bool // the account had been archived
	ExpiryCleared bool // the account's expiry had passed
}

// ResetPasswordFromHost is the break-glass reset, run on the server host by
// `portunus-server admin reset-password` when no admin can sign in. It needs
// no console session; its audit entry names the OS user and host as a cli
// actor. With enable it also restores an archived account and clears an
// expiry that has passed, so the account can sign in again.
func (s *AdminUserService) ResetPasswordFromHost(ctx context.Context, actor HostActor, username string, enable bool) (HostResetResult, error) {
	password, hash, err := newTemporaryPassword()
	if err != nil {
		return HostResetResult{}, err
	}
	var res HostResetResult
	err = audited(ctx, s.auditStore, func(ctx context.Context) error {
		res = HostResetResult{Password: password}
		user, err := s.users.GetAdminUserByUsername(ctx, username)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrAdminUserNotFound
			}
			return fmt.Errorf("load user: %w", err)
		}
		res.AdminUUID = user.UUID
		if err := s.setTemporaryPassword(ctx, user.UUID, hash); err != nil {
			return err
		}
		if enable && user.Archived {
			if err := s.users.RestoreAdminUser(ctx, user.UUID, ""); err != nil {
				return fmt.Errorf("restore: %w", err)
			}
			res.Restored = true
		}
		if enable && user.ExpiresAt != nil && time.Now().UTC().After(*user.ExpiresAt) {
			if err := s.users.SetAdminUserExpiry(ctx, user.UUID, nil); err != nil {
				return fmt.Errorf("clear expiry: %w", err)
			}
			res.ExpiryCleared = true
		}
		return nil
	}, func(err error) []store.AuditEntry {
		d := map[string]any{"os_user": actor.OSUser, "host": actor.Host, "username": username}
		if err == nil {
			d["sessions_ended"], d["restored"], d["expiry_cleared"] = true, res.Restored, res.ExpiryCleared
		}
		e := accountEntry("", ActionAdminUserPasswordReset, res.AdminUUID, err, d)
		e.ActorType = store.ActorTypeCLI
		return []store.AuditEntry{e}
	})
	if err != nil {
		return HostResetResult{}, err
	}
	return res, nil
}

// newTemporaryPassword makes a fresh temporary password and its hash. It
// runs before the write: bcrypt is slow, and the write holds the only writer.
func newTemporaryPassword() (password, hash string, err error) {
	password, err = generateRandomPassword()
	if err != nil {
		return "", "", fmt.Errorf("reset password: generate: %w", err)
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return "", "", fmt.Errorf("reset password: hash: %w", err)
	}
	return password, string(h), nil
}

// setTemporaryPassword stores a temporary password hash, forced to change,
// and ends every session of the account so nobody stays signed in on the old
// password.
func (s *AdminUserService) setTemporaryPassword(ctx context.Context, adminUUID, hash string) error {
	if s.sessions == nil {
		return errors.New("reset password: no session store wired")
	}
	if err := s.users.ResetPassword(ctx, adminUUID, hash); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return ErrAdminUserNotFound
		}
		return fmt.Errorf("reset password: %w", err)
	}
	if err := s.sessions.DeleteSessionsForAdmin(ctx, adminUUID); err != nil {
		return fmt.Errorf("reset password: end sessions: %w", err)
	}
	return nil
}
