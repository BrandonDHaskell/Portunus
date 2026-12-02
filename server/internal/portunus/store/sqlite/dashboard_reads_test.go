package sqlite_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

func TestAccessEventStore_ListAndCountEvents(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	seedDoor(t, conn, "front")
	if _, err := conn.Exec(`INSERT INTO modules(module_id, door_id, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES ('pm-0000000000a1','front',1,1,0,0)`); err != nil {
		t.Fatal(err)
	}
	seedModule(t, conn, "pm-0000000000ae") // discovered: no door
	as := sqlitestore.NewAccessEventStore(conn, w)

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	record := func(module string, at time.Time, granted bool, reason string) {
		t.Helper()
		if err := as.RecordEvent(ctx, store.AccessEventRecord{ModuleID: module, ReceivedAt: at, DecidedAt: at, Granted: granted, Reason: reason}); err != nil {
			t.Fatal(err)
		}
	}
	// Recorded in time order, as Decide records them.
	record("pm-0000000000ae", now.Add(-48*time.Hour), false, "unknown_module")
	record("pm-0000000000a1", now.Add(-2*time.Hour), true, "credential_allowed")
	record("pm-0000000000a1", now.Add(-time.Hour), false, "credential_not_found")
	record("pm-0000000000a1", now.Add(-time.Minute), false, "credential_not_authorized")

	denied, granted := false, true
	got, err := as.ListEvents(ctx, store.AccessEventFilter{Granted: &denied})
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, e := range got {
		reasons = append(reasons, e.Reason)
	}
	if want := []string{"credential_not_authorized", "credential_not_found", "unknown_module"}; !slices.Equal(reasons, want) {
		t.Errorf("denials newest first = %v, want %v", reasons, want)
	}
	if got[0].DoorID != "front" || got[0].ID == 0 || !got[0].ReceivedAt.Equal(now.Add(-time.Minute)) {
		t.Errorf("newest denial = %+v, want door front, an id and its time", got[0])
	}
	if got[2].DoorID != "" {
		t.Errorf("event from a module with no door has DoorID %q", got[2].DoorID)
	}
	if got[0].ID <= got[1].ID {
		t.Errorf("ids not descending: %d then %d", got[0].ID, got[1].ID)
	}

	if got, _ := as.ListEvents(ctx, store.AccessEventFilter{Granted: &denied, Limit: 1}); len(got) != 1 || got[0].Reason != "credential_not_authorized" {
		t.Errorf("limit 1 = %+v", got)
	}
	if got, _ := as.ListEvents(ctx, store.AccessEventFilter{Granted: &granted}); len(got) != 1 || !got[0].Granted {
		t.Errorf("granted only = %+v", got)
	}

	day := now.Add(-24 * time.Hour)
	for _, tt := range []struct {
		name string
		f    store.AccessEventFilter
		want int
	}{
		{"all", store.AccessEventFilter{}, 4},
		{"denied", store.AccessEventFilter{Granted: &denied}, 3},
		{"denied in the last day", store.AccessEventFilter{Granted: &denied, Since: day}, 2},
		{"since is inclusive", store.AccessEventFilter{Since: now.Add(-time.Hour)}, 2},
		{"granted in the last day", store.AccessEventFilter{Granted: &granted, Since: day}, 1},
	} {
		n, err := as.CountEvents(ctx, tt.f)
		if err != nil || n != tt.want {
			t.Errorf("%s: CountEvents = %d, %v; want %d", tt.name, n, err, tt.want)
		}
	}
}

// Counting the last day's events must use the time index, not scan the
// table, which only grows.
func TestAccessEventStore_CountSinceUsesTimeIndex(t *testing.T) {
	conn := openTestDB(t)
	rows, err := conn.Query(`EXPLAIN QUERY PLAN SELECT COUNT(*) FROM access_events WHERE decision_granted = ? AND received_at_ms >= ?`, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "; "
	}
	if !strings.Contains(plan, "idx_access_events_received") {
		t.Errorf("query plan does not use idx_access_events_received: %s", plan)
	}
}

func TestHeartbeatStore_LatestHealth(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	hs := sqlitestore.NewHeartbeatStore(conn, w)
	for _, id := range []string{"pm-0000000000a1", "pm-0000000000b1", "pm-0000000000c1"} {
		seedModule(t, conn, id)
	}
	yes, no := true, false
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	beat := func(id string, at time.Time, req types.HeartbeatRequest) {
		t.Helper()
		req.ModuleID = id
		if err := hs.UpsertHeartbeat(ctx, id, store.HeartbeatRecord{ReceivedAt: at, Request: req}); err != nil {
			t.Fatal(err)
		}
	}
	// a1 had a strike fault that has since cleared: only the latest counts.
	beat("pm-0000000000a1", now.Add(-time.Hour), types.HeartbeatRequest{ReaderOK: &yes, StrikeOK: &no, DroppedEvents: 2})
	beat("pm-0000000000a1", now, types.HeartbeatRequest{ReaderOK: &yes, StrikeOK: &yes, DoorClosed: &yes, DroppedEvents: 5})
	// b1 runs firmware that reports no health flags.
	beat("pm-0000000000b1", now.Add(-time.Minute), types.HeartbeatRequest{})
	// c1 has never sent a heartbeat.

	got, err := hs.LatestHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("LatestHealth has %d modules, want 2 (a never-seen module is absent): %+v", len(got), got)
	}
	a := got["pm-0000000000a1"]
	if !a.ReceivedAt.Equal(now) || a.StrikeOK == nil || !*a.StrikeOK || a.ReaderOK == nil || !*a.ReaderOK ||
		a.DoorClosed == nil || !*a.DoorClosed || a.DroppedEvents == nil || *a.DroppedEvents != 5 {
		t.Errorf("a1 latest health = %+v, want the newer heartbeat", a)
	}
	b := got["pm-0000000000b1"]
	if b.ReaderOK != nil || b.StrikeOK != nil || b.DoorClosed != nil {
		t.Errorf("b1 unreported flags should be nil, got reader=%v strike=%v door=%v", b.ReaderOK, b.StrikeOK, b.DoorClosed)
	}
	if _, ok := got["pm-0000000000c1"]; ok {
		t.Error("never-seen module c1 is present")
	}

	// Past heartbeat retention a module has no stored health at all.
	if _, err := hs.PruneOlderThan(ctx, now.Add(-30*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = hs.LatestHealth(ctx)
	if _, ok := got["pm-0000000000b1"]; ok || len(got) != 1 {
		t.Errorf("after pruning, LatestHealth = %+v, want only a1", got)
	}
}
