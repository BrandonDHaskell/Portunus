package service_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

type resetFixture struct {
	users *sqlitestore.AdminUserStore
	roles *sqlitestore.RoleStore
	audit *sqlitestore.AuditStore
	auth  *service.AuthService
	svc   *service.AdminUserService
}

func newResetFixture(t *testing.T) resetFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	f := resetFixture{
		users: sqlitestore.NewAdminUserStore(conn, w),
		roles: sqlitestore.NewRoleStore(conn, w),
		audit: sqlitestore.NewAuditStore(conn, w),
	}
	sessions := sqlitestore.NewSessionStore(conn, w)
	f.auth = service.NewAuthService(f.users, sessions, f.roles, log.New(&bytes.Buffer{}, "", 0), f.audit)
	f.svc = service.NewAdminUserService(f.users, f.roles, sessions, f.audit)
	for _, u := range []struct{ uuid, name, role string }{
		{"uuid-adm", "alice", "admin"}, {"uuid-op", "olivia", "operator"}, {"uuid-op2", "oscar", "operator"},
	} {
		if err := f.users.CreateAdminUser(context.Background(), u.uuid, u.name, hashPW(t, lifecyclePass), u.role); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f resetFixture) perms(t *testing.T, role string) map[string]struct{} {
	t.Helper()
	ps, err := f.roles.GetRolePermissions(context.Background(), role)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]struct{}{}
	for _, p := range ps {
		m[p] = struct{}{}
	}
	return m
}

// lastAudit returns the newest audit entry for an action.
func (f resetFixture) lastAudit(t *testing.T, action string) store.AuditEntry {
	t.Helper()
	got, err := f.audit.ListAudit(context.Background(), store.AuditFilter{Action: action, Limit: 1})
	if err != nil || len(got) == 0 {
		t.Fatalf("no %s audit entry: %v", action, err)
	}
	return got[0]
}

func TestResetPassword_ByAdmin(t *testing.T) {
	f := newResetFixture(t)
	ctx := context.Background()
	s1, err := f.auth.Login(ctx, "olivia", lifecyclePass)
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := f.auth.Login(ctx, "olivia", lifecyclePass)

	pw, err := f.svc.ResetPassword(ctx, "uuid-adm", f.perms(t, "admin"), "uuid-op")
	if err != nil {
		t.Fatal(err)
	}
	if len(pw) < 32 {
		t.Errorf("temporary password has %d characters, want at least 32", len(pw))
	}
	for _, sid := range []string{s1, s2} {
		if _, err := f.auth.ResolveSession(ctx, sid); err == nil {
			t.Error("a session from before the reset still works")
		}
	}
	if _, err := f.auth.Login(ctx, "olivia", lifecyclePass); err == nil {
		t.Error("the old password still works")
	}
	sid, err := f.auth.Login(ctx, "olivia", pw)
	if err != nil {
		t.Fatalf("the temporary password does not work: %v", err)
	}
	if sess, err := f.auth.ResolveSession(ctx, sid); err != nil || !sess.MustChangePW {
		t.Errorf("after a reset the account must change its password: %+v, %v", sess, err)
	}

	e := f.lastAudit(t, service.ActionAdminUserPasswordReset)
	if e.ActorUUID != "uuid-adm" || e.ResourceID != "uuid-op" || e.Result != "success" || e.ActorType != store.ActorTypeAdmin {
		t.Errorf("audit entry = %+v", e)
	}
	if strings.Contains(e.Details, pw) {
		t.Error("the temporary password was written to the audit log")
	}
}

func TestResetPassword_Refusals(t *testing.T) {
	f := newResetFixture(t)
	ctx := context.Background()
	for _, tt := range []struct {
		name, caller, callerRole, target, reason string
		want                                     error
	}{
		{"own account", "uuid-op", "operator", "uuid-op", "own_account", service.ErrResetOwnPassword},
		{"target holds more", "uuid-op", "operator", "uuid-adm", "target_outranks_caller", service.ErrTargetOutranksCaller},
		{"unknown account", "uuid-adm", "admin", "uuid-nobody", "not_found", service.ErrAdminUserNotFound},
	} {
		pw, err := f.svc.ResetPassword(ctx, tt.caller, f.perms(t, tt.callerRole), tt.target)
		if !errors.Is(err, tt.want) || pw != "" {
			t.Errorf("%s: %q, %v; want %v and no password", tt.name, pw, err, tt.want)
		}
		e := f.lastAudit(t, service.ActionAdminUserPasswordReset)
		if e.Result != "failure" || !strings.Contains(e.Details, tt.reason) || e.ActorUUID != tt.caller {
			t.Errorf("%s: audit entry = %+v", tt.name, e)
		}
	}
	// Nothing changed for the accounts involved.
	for _, name := range []string{"olivia", "alice"} {
		if _, err := f.auth.Login(ctx, name, lifecyclePass); err != nil {
			t.Errorf("%s can no longer sign in after a refused reset: %v", name, err)
		}
	}
	// An operator may reset another operator: same permissions, not more.
	if _, err := f.svc.ResetPassword(ctx, "uuid-op", f.perms(t, "operator"), "uuid-op2"); err != nil {
		t.Errorf("operator resetting an equal account: %v", err)
	}
}

func TestResetPasswordFromHost(t *testing.T) {
	f := newResetFixture(t)
	ctx := context.Background()
	actor := service.HostActor{OSUser: "portunus", Host: "epiphany"}
	past := time.Now().UTC().Add(-time.Hour)
	if err := f.users.SetAdminUserEnabled(ctx, "uuid-adm", false); err != nil {
		t.Fatal(err)
	}
	if err := f.users.SetAdminUserExpiry(ctx, "uuid-adm", &past); err != nil {
		t.Fatal(err)
	}

	// Without --enable the password is reset but the account stays locked.
	res, err := f.svc.ResetPasswordFromHost(ctx, actor, "alice", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reenabled || res.ExpiryCleared || res.AdminUUID != "uuid-adm" {
		t.Errorf("result without enable = %+v", res)
	}
	if _, err := f.auth.Login(ctx, "alice", res.Password); err == nil {
		t.Error("a disabled account signed in without --enable")
	}

	res, err = f.svc.ResetPasswordFromHost(ctx, actor, "alice", true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Reenabled || !res.ExpiryCleared {
		t.Errorf("result with enable = %+v", res)
	}
	sid, err := f.auth.Login(ctx, "alice", res.Password)
	if err != nil {
		t.Fatalf("sign-in after the host reset: %v", err)
	}
	if sess, _ := f.auth.ResolveSession(ctx, sid); sess == nil || !sess.MustChangePW {
		t.Error("the host reset does not force a password change")
	}

	e := f.lastAudit(t, service.ActionAdminUserPasswordReset)
	if e.ActorType != store.ActorTypeCLI || e.ActorUUID != "" || e.ResourceID != "uuid-adm" || e.Result != "success" {
		t.Errorf("audit entry = %+v", e)
	}
	for _, want := range []string{`"os_user":"portunus"`, `"host":"epiphany"`, `"reenabled":true`, `"expiry_cleared":true`} {
		if !strings.Contains(e.Details, want) {
			t.Errorf("audit details lack %s: %s", want, e.Details)
		}
	}
	if strings.Contains(e.Details, res.Password) {
		t.Error("the temporary password was written to the audit log")
	}

	if _, err := f.svc.ResetPasswordFromHost(ctx, actor, "nobody", true); !errors.Is(err, service.ErrAdminUserNotFound) {
		t.Errorf("unknown username: %v", err)
	}
	if e := f.lastAudit(t, service.ActionAdminUserPasswordReset); e.Result != "failure" || !strings.Contains(e.Details, "not_found") || e.ActorType != store.ActorTypeCLI {
		t.Errorf("unknown username audit = %+v", e)
	}
}
