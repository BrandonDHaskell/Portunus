package sqlite_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

// walk pages through a list with a cursor and returns the IDs in order.
func walk[T any](t *testing.T, page func(*store.ListCursor) []T, cursorOf func(T) store.ListCursor, id func(T) string) []string {
	t.Helper()
	var out []string
	var cur *store.ListCursor
	for range 20 {
		rows := page(cur)
		for _, r := range rows {
			out = append(out, id(r))
		}
		if len(rows) < 2 {
			return out
		}
		c := cursorOf(rows[len(rows)-1])
		cur = &c
	}
	t.Fatal("paging did not end")
	return nil
}

func TestListMembersPage(t *testing.T) {
	conn := openTestDB(t)
	ms := sqlitestore.NewMemberAccessStore(conn, newTestWriter(t, conn))
	ctx := context.Background()
	// Created in pairs within the same millisecond: the uuid breaks ties.
	for i, m := range []struct{ uuid, status, prov, label string }{
		{"m-a", "active", "active", "Ada 100%"},
		{"m-b", "active", "active", "Bob"},
		{"m-c", "archived", "active", "Cy_ril"},
		{"m-d", "active", "pending_authorization", ""},
		{"m-e", "suspended", "active", "Ada Two"},
	} {
		if _, err := conn.Exec(`INSERT INTO member_access(uuid, status, enabled, provisioning_status, label, created_at_ms) VALUES (?,?,1,?,NULLIF(?,''),?)`,
			m.uuid, m.status, m.prov, m.label, 1000+i/2); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(f store.MemberListFilter) []string {
		got, err := ms.ListMembersPage(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range got {
			out = append(out, r.UUID)
		}
		return out
	}
	for _, tt := range []struct {
		name string
		f    store.MemberListFilter
		want []string
	}{
		{"all, newest first", store.MemberListFilter{}, []string{"m-e", "m-d", "m-c", "m-b", "m-a"}},
		{"label search, case-insensitive", store.MemberListFilter{Search: "ada"}, []string{"m-e", "m-a"}},
		{"uuid prefix", store.MemberListFilter{Search: "m-c"}, []string{"m-c"}},
		{"% is literal", store.MemberListFilter{Search: "100%"}, []string{"m-a"}},
		{"_ is literal", store.MemberListFilter{Search: "y_r"}, []string{"m-c"}},
		{"_ does not match any character", store.MemberListFilter{Search: "B_b"}, nil},
		{"status", store.MemberListFilter{Status: store.MemberStatusArchived}, []string{"m-c"}},
		{"provisioning", store.MemberListFilter{Provisioning: store.ProvisioningStatusPendingAuthorization}, []string{"m-d"}},
	} {
		if got := ids(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	walked := walk(t, func(c *store.ListCursor) []store.MemberAccessRecord {
		got, err := ms.ListMembersPage(ctx, store.MemberListFilter{Before: c, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}, func(r store.MemberAccessRecord) store.ListCursor {
		return store.ListCursor{CreatedAtMS: r.CreatedAt.UnixMilli(), ID: r.UUID}
	}, func(r store.MemberAccessRecord) string { return r.UUID })
	if want := []string{"m-e", "m-d", "m-c", "m-b", "m-a"}; !slices.Equal(walked, want) {
		t.Errorf("walked %v, want %v", walked, want)
	}
}

func TestListModulesAndDoorsPage(t *testing.T) {
	conn := openTestDB(t)
	ma := sqlitestore.NewModuleAdminStore(conn, newTestWriter(t, conn))
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := conn.Exec(`INSERT INTO doors(door_id, name, location, created_at_ms, updated_at_ms, retired_at_ms) VALUES
		('front','Front Door','Lobby',1,0,NULL), ('back_door','Back','Yard',2,0,NULL), ('old','Old Door',NULL,3,0,5)`); err != nil {
		t.Fatal(err)
	}
	for i, m := range []struct {
		id, door, typ, name   string
		commissioned, revoked bool
		seenAgo               time.Duration // 0: never
	}{
		{"pm-0000000000a1", "front", "access_control_unit", "Front reader", true, false, time.Second},
		{"pm-0000000000a2", "front", "access_control_unit", "Spare", true, false, time.Hour},
		{"pm-0000000000a3", "", "provisioning_enrollment_unit", "Desk console", true, false, 0},
		{"pm-0000000000a4", "", "access_control_unit", "", false, false, time.Minute},
		{"pm-0000000000a5", "front", "access_control_unit", "Retired reader", true, true, time.Hour},
	} {
		var door, comm, rev, seen, loc any
		if m.door != "" {
			door = m.door
		}
		if m.typ == "provisioning_enrollment_unit" {
			loc = "Desk"
		}
		if m.commissioned {
			comm = 1
		}
		if m.revoked {
			rev = 2
		}
		if m.seenAgo > 0 {
			seen = now.Add(-m.seenAgo).UnixMilli()
		}
		if _, err := conn.Exec(`INSERT INTO modules(module_id, door_id, module_type, display_name, location, enabled, commissioned_at_ms, revoked_at_ms, last_seen_at_ms, created_at_ms, updated_at_ms)
			VALUES (?,?,?,?,?,?,?,?,?,?,0)`, m.id, door, m.typ, m.name, loc, map[bool]int{true: 1}[m.commissioned && !m.revoked], comm, rev, seen, 100+i); err != nil {
			t.Fatalf("seed %s: %v", m.id, err)
		}
	}
	mods := func(f store.ModuleListFilter) []string {
		got, err := ma.ListModulesPage(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range got {
			out = append(out, r.ModuleID[len(r.ModuleID)-2:])
		}
		return out
	}
	cutoff := now.Add(-2 * time.Minute)
	for _, tt := range []struct {
		name string
		f    store.ModuleListFilter
		want []string
	}{
		{"default hides revoked", store.ModuleListFilter{}, []string{"a4", "a3", "a2", "a1"}},
		{"all", store.ModuleListFilter{State: store.ModuleStateAll}, []string{"a5", "a4", "a3", "a2", "a1"}},
		{"discovered", store.ModuleListFilter{State: store.ModuleStateDiscovered}, []string{"a4"}},
		{"commissioned", store.ModuleListFilter{State: store.ModuleStateCommissioned}, []string{"a3", "a2", "a1"}},
		{"stale", store.ModuleListFilter{State: store.ModuleStateStale, StaleBefore: cutoff}, []string{"a2"}},
		{"never seen", store.ModuleListFilter{State: store.ModuleStateNeverSeen}, []string{"a3"}},
		{"revoked", store.ModuleListFilter{State: store.ModuleStateRevoked}, []string{"a5"}},
		{"type", store.ModuleListFilter{Type: store.ModuleTypePEU}, []string{"a3"}},
		{"search name", store.ModuleListFilter{Search: "READER"}, []string{"a1"}},
		{"search id", store.ModuleListFilter{Search: "0a2"}, []string{"a2"}},
		{"search location", store.ModuleListFilter{Search: "desk"}, []string{"a3"}},
	} {
		if got := mods(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("modules %s: %v, want %v", tt.name, got, tt.want)
		}
	}
	if _, err := ma.ListModulesPage(ctx, store.ModuleListFilter{State: "bogus"}); err == nil {
		t.Error("an unknown module state was accepted")
	}

	doors := func(f store.DoorListFilter) []string {
		got, err := ma.ListDoorsPage(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, d := range got {
			out = append(out, d.DoorID)
		}
		return out
	}
	for _, tt := range []struct {
		name string
		f    store.DoorListFilter
		want []string
	}{
		{"default hides retired", store.DoorListFilter{}, []string{"back_door", "front"}},
		{"all", store.DoorListFilter{State: store.DoorStateAll}, []string{"old", "back_door", "front"}},
		{"retired", store.DoorListFilter{State: store.DoorStateRetired}, []string{"old"}},
		{"search id with _ literal", store.DoorListFilter{Search: "k_d"}, []string{"back_door"}},
		{"search location", store.DoorListFilter{Search: "lobby"}, []string{"front"}},
	} {
		if got := doors(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("doors %s: %v, want %v", tt.name, got, tt.want)
		}
	}
	walked := walk(t, func(c *store.ListCursor) []store.DoorRecord {
		got, _ := ma.ListDoorsPage(ctx, store.DoorListFilter{State: store.DoorStateAll, Before: c, Limit: 2})
		return got
	}, func(d store.DoorRecord) store.ListCursor {
		return store.ListCursor{CreatedAtMS: d.CreatedAt.UnixMilli(), ID: d.DoorID}
	}, func(d store.DoorRecord) string { return d.DoorID })
	if want := []string{"old", "back_door", "front"}; !slices.Equal(walked, want) {
		t.Errorf("walked doors %v, want %v", walked, want)
	}
}

func TestListAdminUsersPage(t *testing.T) {
	conn := openTestDB(t)
	us := sqlitestore.NewAdminUserStore(conn, newTestWriter(t, conn))
	ctx := context.Background()
	for i, u := range []struct{ uuid, name, role string }{
		{"u1", "alice", "admin"}, {"u2", "olivia_ops", "operator"}, {"u3", "oscar", "operator"}, {"u4", "victor", "viewer"},
	} {
		if err := us.CreateAdminUser(ctx, u.uuid, u.name, "x", u.role); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`UPDATE admin_users SET created_at_ms = ? WHERE uuid = ?`, 100+i, u.uuid); err != nil {
			t.Fatal(err)
		}
	}
	if err := us.SetAdminUserEnabled(ctx, "u3", false); err != nil {
		t.Fatal(err)
	}
	names := func(f store.AdminUserListFilter) []string {
		got, err := us.ListAdminUsersPage(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, u := range got {
			out = append(out, u.Username)
		}
		return out
	}
	enabled, disabled := true, false
	for _, tt := range []struct {
		name string
		f    store.AdminUserListFilter
		want []string
	}{
		{"all, newest first", store.AdminUserListFilter{}, []string{"victor", "oscar", "olivia_ops", "alice"}},
		{"search", store.AdminUserListFilter{Search: "O"}, []string{"victor", "oscar", "olivia_ops"}},
		{"_ literal", store.AdminUserListFilter{Search: "a_o"}, []string{"olivia_ops"}},
		{"role", store.AdminUserListFilter{RoleID: "operator"}, []string{"oscar", "olivia_ops"}},
		{"enabled", store.AdminUserListFilter{RoleID: "operator", Enabled: &enabled}, []string{"olivia_ops"}},
		{"disabled", store.AdminUserListFilter{Enabled: &disabled}, []string{"oscar"}},
	} {
		if got := names(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
