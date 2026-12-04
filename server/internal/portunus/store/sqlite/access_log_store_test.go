package sqlite_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

func TestAccessEventStore_LogFilters(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	seedDoor(t, conn, "front")
	seedDoor(t, conn, "back")
	if _, err := conn.Exec(`INSERT INTO modules(module_id, door_id, enabled, commissioned_at_ms, created_at_ms, updated_at_ms) VALUES
		('pm-0000000000a1','front',1,1,0,0), ('pm-0000000000b1','back',1,1,0,0)`); err != nil {
		t.Fatal(err)
	}
	seedCredential(t, conn, "alice")
	seedCredential(t, conn, "bob")
	as := sqlitestore.NewAccessEventStore(conn, w)

	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	type ev struct {
		module, credential, reason string
		granted                    bool
	}
	evs := []ev{
		{"pm-0000000000a1", "alice", "credential_allowed", true},
		{"pm-0000000000a1", "bob", "credential_not_authorized", false},
		{"pm-0000000000b1", "alice", "credential_allowed", true},
		{"pm-0000000000b1", "", "credential_not_found", false},
		{"pm-0000000000a1", "alice", "authorization_revoked", false},
	}
	for i, e := range evs {
		at := base.Add(time.Duration(i) * time.Hour)
		if err := as.RecordEvent(ctx, store.AccessEventRecord{ModuleID: e.module, CredentialID: e.credential, ReceivedAt: at, DecidedAt: at, Granted: e.granted, Reason: e.reason}); err != nil {
			t.Fatal(err)
		}
	}

	ids := func(f store.AccessEventFilter) []int64 {
		t.Helper()
		got, err := as.ListEvents(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, e := range got {
			out = append(out, e.ID)
		}
		return out
	}
	all := ids(store.AccessEventFilter{})
	if len(all) != 5 {
		t.Fatalf("all events = %v", all)
	}
	// all[0] is the newest (event index 4) ... all[4] the oldest (index 0).
	pick := func(idx ...int) []int64 {
		var out []int64
		for _, i := range idx {
			out = append(out, all[4-i])
		}
		return out
	}
	for _, tt := range []struct {
		name string
		f    store.AccessEventFilter
		want []int64
	}{
		{"door", store.AccessEventFilter{DoorID: "front"}, pick(4, 1, 0)},
		{"module", store.AccessEventFilter{ModuleID: "pm-0000000000b1"}, pick(3, 2)},
		{"credential", store.AccessEventFilter{CredentialID: "alice"}, pick(4, 2, 0)},
		{"reason", store.AccessEventFilter{Reason: "credential_allowed"}, pick(2, 0)},
		{"credential and door", store.AccessEventFilter{CredentialID: "alice", DoorID: "front"}, pick(4, 0)},
		{"until is exclusive", store.AccessEventFilter{Until: base.Add(2 * time.Hour)}, pick(1, 0)},
		{"since and until", store.AccessEventFilter{Since: base.Add(time.Hour), Until: base.Add(3 * time.Hour)}, pick(2, 1)},
		{"before cursor", store.AccessEventFilter{Before: all[1]}, pick(2, 1, 0)},
		{"before cursor with filter", store.AccessEventFilter{CredentialID: "alice", Before: all[0]}, pick(2, 0)},
	} {
		if got := ids(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("%s: ids %v, want %v", tt.name, got, tt.want)
		}
	}

	// Paging with the cursor visits every event exactly once, newest first.
	var paged []int64
	f := store.AccessEventFilter{Limit: 2}
	for {
		page := ids(f)
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		f.Before = page[len(page)-1]
	}
	if !slices.Equal(paged, all) {
		t.Errorf("paged %v, want %v", paged, all)
	}

	got, _ := as.ListEvents(ctx, store.AccessEventFilter{CredentialID: "bob"})
	if len(got) != 1 || got[0].CredentialID != "bob" || got[0].DoorID != "front" {
		t.Errorf("bob's event = %+v", got)
	}
	got, _ = as.ListEvents(ctx, store.AccessEventFilter{Reason: "credential_not_found"})
	if len(got) != 1 || got[0].CredentialID != "" {
		t.Errorf("an unknown card's event should have no credential: %+v", got)
	}
}

// Each filtered access log page is read from its index already in page
// order: no table scan and no sort of the matching rows.
func TestAccessEventStore_LogQueryPlans(t *testing.T) {
	conn := openTestDB(t)
	for idx, q := range map[string]string{
		"idx_access_events_door":       `EXPLAIN QUERY PLAN SELECT access_event_id FROM access_events WHERE door_id = ? AND access_event_id < ? ORDER BY access_event_id DESC LIMIT ?`,
		"idx_access_events_credential": `EXPLAIN QUERY PLAN SELECT access_event_id FROM access_events WHERE credential_id = ? AND access_event_id < ? ORDER BY access_event_id DESC LIMIT ?`,
		"idx_access_events_module":     `EXPLAIN QUERY PLAN SELECT access_event_id FROM access_events WHERE module_id = ? AND access_event_id < ? ORDER BY access_event_id DESC LIMIT ?`,
	} {
		rows, err := conn.Query(q, "x", 100, 50)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		p := strings.Join(plan, "; ")
		if !strings.Contains(p, idx) || strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("plan %q, want %s with no sort", p, idx)
		}
	}
}
