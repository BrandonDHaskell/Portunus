package service_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

type dashFixture struct {
	conn  *sql.DB
	svc   *service.DashboardService
	hb    *sqlitestore.HeartbeatStore
	ev    *sqlitestore.AccessEventStore
	mem   *sqlitestore.MemberAccessStore
	auths *service.DeviceAuthMonitor
}

func newDashFixture(t *testing.T) dashFixture {
	t.Helper()
	conn, w := openSvcTestDB(t)
	f := dashFixture{
		conn:  conn,
		hb:    sqlitestore.NewHeartbeatStore(conn, w),
		ev:    sqlitestore.NewAccessEventStore(conn, w),
		mem:   sqlitestore.NewMemberAccessStore(conn, w),
		auths: service.NewDeviceAuthMonitor(nil),
	}
	svc, err := service.NewDashboardService(service.DashboardDeps{
		Modules: sqlitestore.NewModuleAdminStore(conn, w), Health: f.hb, Events: f.ev, Members: f.mem, AuthFailures: f.auths,
	}, 120*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	if _, err := conn.Exec(`INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES ('front','Front',0,0)`); err != nil {
		t.Fatal(err)
	}
	return f
}

// module inserts a module row. lastSeen nil means never seen.
func (f dashFixture) module(t *testing.T, id, door, typ string, commissioned, revoked bool, lastSeen *time.Time) {
	t.Helper()
	var doorArg, locArg, commArg, revArg, seenArg any
	enabled := 0
	if door != "" {
		doorArg = door
	} else {
		locArg = "Desk"
	}
	if commissioned {
		commArg, enabled = 1, 1
	}
	if revoked {
		revArg, enabled = 2, 0
	}
	if lastSeen != nil {
		seenArg = lastSeen.UnixMilli()
	}
	if _, err := f.conn.Exec(`INSERT INTO modules(module_id, door_id, module_type, location, enabled, commissioned_at_ms, revoked_at_ms, last_seen_at_ms, created_at_ms, updated_at_ms)
		VALUES (?,?,?,?,?,?,?,?,0,0)`, id, doorArg, typ, locArg, enabled, commArg, revArg, seenArg); err != nil {
		t.Fatalf("seed module %s: %v", id, err)
	}
}

func (f dashFixture) heartbeat(t *testing.T, id string, at time.Time, req types.HeartbeatRequest) {
	t.Helper()
	req.ModuleID = id
	if err := f.hb.UpsertHeartbeat(context.Background(), id, store.HeartbeatRecord{ReceivedAt: at, Request: req}); err != nil {
		t.Fatal(err)
	}
}

func (f dashFixture) setLastSeen(t *testing.T, id string, at time.Time) {
	t.Helper()
	if _, err := f.conn.Exec(`UPDATE modules SET last_seen_at_ms = ? WHERE module_id = ?`, at.UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
}

func TestDashboard_ModuleHealth(t *testing.T) {
	f := newDashFixture(t)
	ctx := context.Background()
	yes, no := true, false
	acu, peu := "access_control_unit", "provisioning_enrollment_unit"

	// Signature failures are stamped with the real time, so the clock the
	// staleness check uses is the real time plus a little.
	f.auths.RecordFailure("pm-00000000005f", "10.0.0.9", "grpc", service.ReasonBadSignature)
	f.auths.RecordFailure("pm-00000000005f", "10.0.0.9", "grpc", service.ReasonBadSignature)
	f.auths.RecordFailure("pm-0000000000e0", "10.0.0.8", "grpc", service.ReasonBadSignature)
	// Truncated to the milliseconds the database stores.
	now := time.Now().UTC().Add(10 * time.Second).Truncate(time.Millisecond)
	f.svc.SetClock(func() time.Time { return now })
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }

	f.module(t, "pm-0000000000a0", "front", acu, true, false, nil)   // ok
	f.module(t, "pm-0000000000b0", "front", acu, true, false, nil)   // fault
	f.module(t, "pm-0000000000c0", "front", acu, true, false, nil)   // stale (fault hidden)
	f.module(t, "pm-0000000000d0", "front", acu, true, false, nil)   // exactly at the threshold: ok
	f.module(t, "pm-0000000000e0", "front", acu, true, false, nil)   // failed, then heard from: ok
	f.module(t, "pm-00000000005f", "front", acu, true, false, nil)   // signature failing
	f.module(t, "pm-0000000000f0", "", peu, true, false, nil)        // PEU, never seen
	f.module(t, "pm-0000000000aa", "", acu, false, false, ago(0))    // discovered: excluded
	f.module(t, "pm-0000000000bb", "front", acu, true, true, ago(0)) // revoked: excluded

	f.heartbeat(t, "pm-0000000000a0", now.Add(-10*time.Second), types.HeartbeatRequest{ReaderOK: &yes, StrikeOK: &yes, DoorClosed: &no, DroppedEvents: 0})
	f.heartbeat(t, "pm-0000000000b0", now.Add(-10*time.Second), types.HeartbeatRequest{ReaderOK: &yes, StrikeOK: &no, DroppedEvents: 4})
	f.heartbeat(t, "pm-0000000000c0", now.Add(-121*time.Second), types.HeartbeatRequest{StrikeOK: &no})
	f.heartbeat(t, "pm-0000000000d0", now.Add(-120*time.Second), types.HeartbeatRequest{})
	f.setLastSeen(t, "pm-0000000000e0", now)
	f.setLastSeen(t, "pm-00000000005f", now.Add(-time.Hour))

	got, err := f.svc.ModuleHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		id    string
		state types.ModuleState
	}{
		{"pm-00000000005f", types.ModuleStateSignatureFailing},
		{"pm-0000000000c0", types.ModuleStateStale},
		{"pm-0000000000b0", types.ModuleStateFault},
		{"pm-0000000000f0", types.ModuleStateNeverSeen},
		{"pm-0000000000a0", types.ModuleStateOK},
		{"pm-0000000000d0", types.ModuleStateOK},
		{"pm-0000000000e0", types.ModuleStateOK},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d modules, want %d (discovered and revoked excluded): %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].ModuleID != w.id || got[i].State != w.state {
			t.Errorf("row %d = %s %s, want %s %s", i, got[i].ModuleID, got[i].State, w.id, w.state)
		}
	}

	byID := map[string]types.ModuleHealth{}
	for _, m := range got {
		byID[m.ModuleID] = m
	}
	if m := byID["pm-00000000005f"]; m.SignatureFailures != 2 {
		t.Errorf("signature failures = %d, want 2", m.SignatureFailures)
	}
	if m := byID["pm-0000000000b0"]; m.StrikeOK == nil || *m.StrikeOK || m.DroppedEvents == nil || *m.DroppedEvents != 4 || m.HealthAt == nil {
		t.Errorf("fault row health = %+v", m)
	}
	if m := byID["pm-0000000000d0"]; m.ReaderOK != nil || m.StrikeOK != nil || m.DoorClosed != nil {
		t.Errorf("unreported flags should stay nil, got %+v", m)
	}
	if m := byID["pm-0000000000f0"]; m.LastSeenAt != nil || m.HealthAt != nil || m.Location != "Desk" || m.DoorID != "" {
		t.Errorf("never-seen PEU row = %+v", m)
	}
}

func TestDashboard_DenialsAndPending(t *testing.T) {
	f := newDashFixture(t)
	ctx := context.Background()
	f.module(t, "pm-0000000000a0", "front", "access_control_unit", true, false, nil)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i, e := range []struct {
		ago     time.Duration
		granted bool
		reason  string
	}{
		{30 * time.Hour, false, "credential_not_found"},
		{2 * time.Hour, true, "credential_allowed"},
		{time.Hour, false, "member_suspended"},
		{time.Minute, false, "credential_not_authorized"},
	} {
		at := now.Add(-e.ago)
		if err := f.ev.RecordEvent(ctx, store.AccessEventRecord{ModuleID: "pm-0000000000a0", ReceivedAt: at, DecidedAt: at, Granted: e.granted, Reason: e.reason}); err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
	}

	f.svc.SetClock(func() time.Time { return now })
	if n, err := f.svc.DenialsWithin(ctx, 24*time.Hour); err != nil || n != 2 {
		t.Errorf("DenialsWithin(24h) = %d, %v; want 2", n, err)
	}
	got, err := f.svc.RecentDenials(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Reason != "credential_not_authorized" || got[1].Reason != "member_suspended" || got[0].DoorID != "front" || got[0].Granted {
		t.Errorf("RecentDenials(2) = %+v", got)
	}

	if n, _ := f.svc.PendingCount(ctx); n != 0 {
		t.Errorf("PendingCount with none = %d", n)
	}
	for _, id := range []string{"eeeeeeee-0000-4000-8000-000000000001", "eeeeeeee-0000-4000-8000-000000000002"} {
		if err := f.mem.CreateMember(ctx, id, "", store.ProvisioningStatusPendingAuthorization, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.mem.CreateMember(ctx, "eeeeeeee-0000-4000-8000-000000000003", "", store.ProvisioningStatusActive, nil, nil); err != nil {
		t.Fatal(err)
	}
	if n, err := f.svc.PendingCount(ctx); err != nil || n != 2 {
		t.Errorf("PendingCount = %d, %v; want 2", n, err)
	}
}

func TestNewDashboardService_Validates(t *testing.T) {
	conn, w := openSvcTestDB(t)
	full := service.DashboardDeps{
		Modules: sqlitestore.NewModuleAdminStore(conn, w), Health: sqlitestore.NewHeartbeatStore(conn, w),
		Events: sqlitestore.NewAccessEventStore(conn, w), Members: sqlitestore.NewMemberAccessStore(conn, w),
	}
	if _, err := service.NewDashboardService(full, time.Minute); err != nil {
		t.Errorf("full deps without an auth monitor: %v", err)
	}
	if _, err := service.NewDashboardService(full, 0); err == nil {
		t.Error("zero stale threshold accepted")
	}
	missing := full
	missing.Health = nil
	if _, err := service.NewDashboardService(missing, time.Minute); err == nil {
		t.Error("missing health reader accepted")
	}
}
