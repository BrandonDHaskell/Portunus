package service_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/permissions"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// auditTrail reads the audit log oldest first.
func auditTrail(t *testing.T, as store.AuditStore) []store.AuditEntry {
	t.Helper()
	entries, err := as.ListAuditEntries(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	return entries
}

// wantAudit asserts the next audit entry and returns its decoded details.
func wantAudit(t *testing.T, got []store.AuditEntry, i int, action, resourceID, actor, result string) map[string]any {
	t.Helper()
	if i >= len(got) {
		t.Fatalf("entry %d (%s): only %d audit entries", i, action, len(got))
	}
	e := got[i]
	if e.Action != action || e.ResourceID != resourceID || e.ActorUUID != actor || e.Result != result {
		t.Fatalf("entry %d = %s %s by %q -> %s; want %s %s by %q -> %s",
			i, e.Action, e.ResourceID, e.ActorUUID, e.Result, action, resourceID, actor, result)
	}
	var d map[string]any
	if e.Details != "" {
		if err := json.Unmarshal([]byte(e.Details), &d); err != nil {
			t.Fatalf("entry %d details are not JSON: %q", i, e.Details)
		}
	}
	return d
}

func TestAudit_MemberLifecycle(t *testing.T) {
	conn, w := openSvcTestDB(t)
	ma := sqlitestore.NewMemberAccessStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewMemberAccessService(ma, audit)
	ctx := service.WithRequestIP(context.Background(), "10.1.2.3:5555")
	hash := service.HashCredentialID([]byte{0x04, 0x99}, []byte("s"))

	rec, err := svc.ProvisionMember(ctx, "adm", nil, intPtr(30))
	if err != nil {
		t.Fatal(err)
	}
	m := rec.UUID
	if err := svc.AttachCredential(ctx, m, hash, "adm"); err != nil {
		t.Fatal(err)
	}
	other, _ := svc.ProvisionMember(ctx, "adm", nil, nil)
	_ = svc.AttachCredential(ctx, other.UUID, hash, "adm") // duplicate: refused
	_ = svc.ApprovePending(ctx, m, "adm", nil, intPtr(30))
	_ = svc.ApprovePending(ctx, m, "adm", nil, intPtr(30)) // not pending any more
	exp := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = svc.UpdateMemberPolicy(ctx, m, &exp, intPtr(60), "adm")
	_ = svc.Disable(ctx, m, "adm")
	_ = svc.Enable(ctx, m, "adm")
	_ = svc.SetLabel(ctx, "adm", m, "  Alice Example ")
	_ = svc.SetLabel(ctx, "adm", m, "Alice\x1b[31m") // control character: refused
	_, _ = svc.Archive(ctx, m, "adm", true)
	_ = svc.Disable(ctx, "no-such-member", "adm")

	got := auditTrail(t, audit)
	wantAudit(t, got, 0, "member.create", m, "adm", "success")
	wantAudit(t, got, 1, "member.credential_attach", m, "adm", "success")
	wantAudit(t, got, 2, "member.create", other.UUID, "adm", "success")
	if d := wantAudit(t, got, 3, "member.credential_attach", other.UUID, "adm", "failure"); d["reason"] != "duplicate_credential_pending" {
		t.Errorf("duplicate attach reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 4, "member.approve", m, "adm", "success"); d["inactivity_limit_days"] != float64(30) {
		t.Errorf("approve details = %v", d)
	}
	if d := wantAudit(t, got, 5, "member.approve", m, "adm", "failure"); d["reason"] != "not_pending" {
		t.Errorf("second approve reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 6, "member.policy_update", m, "adm", "success"); d["expires_at"] != "2030-01-01T00:00:00Z" {
		t.Errorf("policy details = %v", d)
	}
	wantAudit(t, got, 7, "member.disable", m, "adm", "success")
	wantAudit(t, got, 8, "member.enable", m, "adm", "success")
	if d := wantAudit(t, got, 9, "member.label", m, "adm", "success"); d["label_set"] != true {
		t.Errorf("label details = %v", d)
	}
	if d := wantAudit(t, got, 10, "member.label", m, "adm", "failure"); d["reason"] != "invalid_label" {
		t.Errorf("invalid label reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 11, "member.archive", m, "adm", "success"); d["label_cleared"] != true {
		t.Errorf("archive details = %v", d)
	}
	if d := wantAudit(t, got, 12, "member.disable", "no-such-member", "adm", "failure"); d["reason"] != "member_not_found" {
		t.Errorf("unknown member reason = %v", d["reason"])
	}

	hashHex := hex.EncodeToString(hash)
	for _, e := range got {
		if e.IPAddress != "10.1.2.3:5555" || e.ActorType != store.ActorTypeAdmin {
			t.Errorf("%s: ip=%q actor_type=%q", e.Action, e.IPAddress, e.ActorType)
		}
		if strings.Contains(strings.ToLower(e.Details), hashHex[:16]) {
			t.Errorf("%s: credential hash written to the audit log", e.Action)
		}
		// A label is personal data and the audit log is never pruned.
		if strings.Contains(e.Details, "Alice") {
			t.Errorf("%s: member label written to the audit log: %s", e.Action, e.Details)
		}
	}
}

func TestAudit_ModulesAndDoors(t *testing.T) {
	conn, w := openSvcTestDB(t)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewAdminService(sqlitestore.NewModuleAdminStore(conn, w), nil, audit)
	ctx := context.Background()
	discover(t, conn, "pm-0000000000e1")
	discover(t, conn, "pm-0000000000e2")

	if _, err := svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "front", Name: "Front"}, "adm"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CommissionModule(ctx, "pm-0000000000e1", types.CommissionModuleRequest{DoorID: "front", DisplayName: "Front"}, "adm"); err != nil {
		t.Fatal(err)
	}
	_, _ = svc.CommissionModule(ctx, "pm-0000000000e2", types.CommissionModuleRequest{DoorID: "nowhere"}, "adm")
	if _, err := svc.UpdateModuleDetails(ctx, "pm-0000000000e1", types.UpdateModuleDetailsRequest{DisplayName: "Front entrance"}, "adm"); err != nil {
		t.Fatal(err)
	}
	_ = svc.RevokeModule(ctx, "pm-0000000000e1", "adm")
	_ = svc.RevokeModule(ctx, "ghost", "adm")
	_ = svc.RevokeModule(ctx, "pm-0000000000e1", "adm")
	_, _ = svc.RetireDoor(ctx, "front", "adm")
	_, _ = svc.RegisterDoor(ctx, types.RegisterDoorRequest{DoorID: "front", Name: "Again"}, "adm")

	got := auditTrail(t, audit)
	wantAudit(t, got, 0, "door.register", "front", "adm", "success")
	if d := wantAudit(t, got, 1, "module.commission", "pm-0000000000e1", "adm", "success"); d["door_id"] != "front" {
		t.Errorf("commission details = %v", d)
	}
	if d := wantAudit(t, got, 2, "module.commission", "pm-0000000000e2", "adm", "failure"); d["reason"] != "door_not_found" {
		t.Errorf("bad commission reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 3, "module.update_details", "pm-0000000000e1", "adm", "success"); d["previous_display_name"] != "Front" || d["display_name"] != "Front entrance" {
		t.Errorf("update details = %v", d)
	}
	wantAudit(t, got, 4, "module.revoke", "pm-0000000000e1", "adm", "success")
	if d := wantAudit(t, got, 5, "module.revoke", "ghost", "adm", "failure"); d["reason"] != "module_not_found" {
		t.Errorf("unknown revoke reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 6, "module.revoke", "pm-0000000000e1", "adm", "failure"); d["reason"] != "module_revoked" {
		t.Errorf("second revoke reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 7, "door.retire", "front", "adm", "success"); d["revoked_grants"] != float64(0) {
		t.Errorf("retire details = %v", d)
	}
	if d := wantAudit(t, got, 8, "door.register", "front", "adm", "failure"); d["reason"] != "door_id_taken" {
		t.Errorf("reused door reason = %v", d["reason"])
	}
}

func TestAudit_SessionRevocations(t *testing.T) {
	conn, w := openSvcTestDB(t)
	users := sqlitestore.NewAdminUserStore(conn, w)
	sessions := sqlitestore.NewSessionStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	auth := service.NewAuthService(users, sessions, sqlitestore.NewRoleStore(conn, w), log.New(&syncBuffer{}, "", 0), audit)
	ctx := context.Background()
	const pw = "correct-horse-battery"
	if err := users.CreateAdminUser(ctx, "u1", "alice", hashPW(t, pw), "admin"); err != nil {
		t.Fatal(err)
	}

	sid, err := auth.Login(ctx, "alice", pw)
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.Logout(ctx, sid); err != nil {
		t.Fatal(err)
	}
	if err := auth.ChangePassword(ctx, "u1", pw, "a-new-valid-password"); err != nil {
		t.Fatal(err)
	}

	got := auditTrail(t, audit)
	wantAudit(t, got, 0, "admin_user.logout", "u1", "u1", "success")
	if d := wantAudit(t, got, 1, "admin_user.password_change", "u1", "u1", "success"); d["all_sessions_revoked"] != true {
		t.Errorf("password change details = %v", d)
	}
}

func TestAudit_AutomaticExpiry(t *testing.T) {
	conn, w := openSvcTestDB(t)
	ma := sqlitestore.NewMemberAccessStore(conn, w)
	audit := sqlitestore.NewAuditStore(conn, w)
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	for _, id := range []string{"m-exp", "m-exp2"} {
		if err := ma.CreateMember(ctx, id, "", store.ProvisioningStatusActive, &past, nil); err != nil {
			t.Fatal(err)
		}
	}

	logs := &syncBuffer{}
	ew := service.NewExpiryWorker(ma, audit, service.ExpiryWorkerConfig{PendingTTLDays: 0}, log.New(logs, "", 0))
	ew.Start(ctx)
	eventually(t, "expiry recorded", func() bool { return len(auditTrail(t, audit)) >= 2 })
	ew.Stop()

	// One entry per member, naming them, so it shows in their History.
	got := auditTrail(t, audit)
	if len(got) != 2 {
		t.Fatalf("%d expiry entries, want one per member: %+v", len(got), got)
	}
	for i, id := range []string{"m-exp", "m-exp2"} {
		e := got[i]
		var d map[string]any
		_ = json.Unmarshal([]byte(e.Details), &d)
		if e.Action != "member.expire" || e.ActorType != store.ActorTypeSystem || e.ResourceID != id || e.ResourceType != "member" || d["reason"] != "hard_deadline" {
			t.Errorf("expiry audit %d = %+v details %v", i, e, d)
		}
	}
}

// Every role change is audited with the acting admin, the values it changed
// and, when refused, why.
func TestAudit_Roles(t *testing.T) {
	conn, w := openSvcTestDB(t)
	audit := sqlitestore.NewAuditStore(conn, w)
	svc := service.NewRoleService(sqlitestore.NewRoleStore(conn, w), audit)
	users := sqlitestore.NewAdminUserStore(conn, w)
	ctx := service.WithRequestIP(context.Background(), "10.1.2.3:5555")

	info, err := svc.CreateRole(ctx, "adm", "Front Desk", "weekday staff")
	if err != nil {
		t.Fatal(err)
	}
	r := info.RoleID
	_ = svc.SetPermissions(ctx, "adm", allPerms(), r, []string{permissions.MemberList, permissions.DoorList})
	_ = svc.SetPermissions(ctx, "adm", allPerms(), r, []string{permissions.MemberList, permissions.ModuleList})
	_ = svc.SetPermissions(ctx, "adm", map[string]struct{}{}, r, []string{permissions.MemberList}) // not held: refused
	_ = svc.SetPermissions(ctx, "adm", allPerms(), "admin", nil)                                   // admin role: refused
	_ = svc.UpdateRole(ctx, "adm", r, "Reception", "renamed")
	_ = svc.UpdateRole(ctx, "adm", "viewer", "Watchers", "")
	_ = svc.ArchiveRole(ctx, "adm", r)
	_ = svc.ArchiveRole(ctx, "adm", "no-such-role")
	_, _ = svc.CreateRole(ctx, "adm", "reception", "")                                // name taken by the archived role
	_, _ = svc.CreateRole(ctx, "adm", "  ", "")                                       // blank
	_, _ = svc.CreateRole(ctx, "adm", "!!!", "")                                      // no letters or digits
	_ = svc.UpdateRole(ctx, "adm", r, "Front", "")                                    // archived: read-only
	_ = svc.SetPermissions(ctx, "adm", allPerms(), r, []string{permissions.DoorList}) // archived: read-only
	_ = svc.RestoreRole(ctx, "adm", r)
	_ = svc.RestoreRole(ctx, "adm", r) // not archived
	if err := users.CreateAdminUser(ctx, "uuid-h", "holder", "x", r); err != nil {
		t.Fatal(err)
	}
	_ = svc.ArchiveRole(ctx, "adm", r) // held

	got := auditTrail(t, audit)
	if d := wantAudit(t, got, 0, "role.create", r, "adm", "success"); d["name"] != "Front Desk" || d["description"] != "weekday staff" {
		t.Errorf("create details = %v", d)
	}
	list := func(v any) string { return fmt.Sprint(v) }
	if d := wantAudit(t, got, 1, "role.permissions_set", r, "adm", "success"); list(d["added"]) != "[door.list member.list]" || list(d["removed"]) != "[]" {
		t.Errorf("first permissions details = %v", d)
	}
	if d := wantAudit(t, got, 2, "role.permissions_set", r, "adm", "success"); list(d["added"]) != "[module.list]" || list(d["removed"]) != "[door.list]" {
		t.Errorf("second permissions details = %v", d)
	}
	if d := wantAudit(t, got, 3, "role.permissions_set", r, "adm", "failure"); d["reason"] != "permission_not_held" {
		t.Errorf("refused subset reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 4, "role.permissions_set", "admin", "adm", "failure"); d["reason"] != "admin_role_immutable" {
		t.Errorf("admin role reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 5, "role.update", r, "adm", "success"); d["name"] != "Reception" || d["previous_name"] != "Front Desk" || d["previous_description"] != "weekday staff" {
		t.Errorf("update details = %v", d)
	}
	if d := wantAudit(t, got, 6, "role.update", "viewer", "adm", "failure"); d["reason"] != "system_role" {
		t.Errorf("system role update reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 7, "role.archive", r, "adm", "success"); d["name"] != "Reception" {
		t.Errorf("archive details = %v", d)
	}
	if d := wantAudit(t, got, 8, "role.archive", "no-such-role", "adm", "failure"); d["reason"] != "role_not_found" {
		t.Errorf("unknown role reason = %v", d["reason"])
	}
	for i, tt := range []struct{ action, id, reason string }{
		{"role.create", "reception", "role_exists"},
		{"role.create", "", "name_required"},
		{"role.create", "", "invalid_name"},
		{"role.update", r, "role_archived"},
		{"role.permissions_set", r, "role_archived"},
	} {
		if d := wantAudit(t, got, 9+i, tt.action, tt.id, "adm", "failure"); d["reason"] != tt.reason {
			t.Errorf("entry %d %s: reason %v, want %s", 9+i, tt.action, d["reason"], tt.reason)
		}
	}
	if d := wantAudit(t, got, 14, "role.restore", r, "adm", "success"); d["name"] != "Reception" {
		t.Errorf("restore details = %v", d)
	}
	if d := wantAudit(t, got, 15, "role.restore", r, "adm", "failure"); d["reason"] != "role_not_archived" {
		t.Errorf("restore active role reason = %v", d["reason"])
	}
	if d := wantAudit(t, got, 16, "role.archive", r, "adm", "failure"); d["reason"] != "role_in_use" || fmt.Sprint(d["holders"]) != "1" {
		t.Errorf("held role details = %v", d)
	}
	for _, e := range got {
		if e.IPAddress != "10.1.2.3:5555" || e.ActorType != store.ActorTypeAdmin {
			t.Errorf("%s: ip=%q actor_type=%q", e.Action, e.IPAddress, e.ActorType)
		}
	}
}
