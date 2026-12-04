package sqlite_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

func TestAuditStore_ListAudit(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	as := sqlitestore.NewAuditStore(conn, w)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rec := func(id string, at time.Duration, e store.AuditEntry) {
		t.Helper()
		e.ID, e.OccurredAt = id, base.Add(at)
		if e.Result == "" {
			e.Result = "success"
		}
		if err := as.RecordAuditEntry(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rec("e1", 0, store.AuditEntry{ActorUUID: "adm", Action: "credential.create", ResourceType: "credential", ResourceID: "alice"})
	rec("e2", time.Minute, store.AuditEntry{ActorUUID: "adm", Action: "door_grant.granted", ResourceType: "door_grant", ResourceID: "front", Details: `{"credential_id":"alice"}`})
	rec("e3", 2*time.Minute, store.AuditEntry{ActorType: store.ActorTypeSystem, Action: "credential.expire", ResourceType: "credentials", ResourceID: "alice"})
	rec("e4", 3*time.Minute, store.AuditEntry{ActorUUID: "ops", Action: "door.register", ResourceType: "door", ResourceID: "front"})
	// Older console-account entries hold plain text, not JSON, in details,
	// written before migration 0006 required an object.
	if _, err := conn.Exec(`DROP TRIGGER trg_audit_log_details_json`); err != nil {
		t.Fatal(err)
	}
	rec("e5", 4*time.Minute, store.AuditEntry{ActorUUID: "ops", Action: "admin_user.created", ResourceType: "admin_user", ResourceID: "u1", Details: "olivia:operator"})
	rec("e6", 5*time.Minute, store.AuditEntry{ActorUUID: "ops", Action: "door_grant.granted", ResourceType: "door_grant", ResourceID: "back", Details: `{"credential_id":"bob"}`, Result: "failure"})

	ids := func(f store.AuditFilter) []string {
		t.Helper()
		got, err := as.ListAudit(ctx, f)
		if err != nil {
			t.Fatalf("%+v: %v", f, err)
		}
		var out []string
		for _, e := range got {
			out = append(out, e.ID)
		}
		return out
	}
	for _, tt := range []struct {
		name string
		f    store.AuditFilter
		want []string
	}{
		{"all, newest first", store.AuditFilter{}, []string{"e6", "e5", "e4", "e3", "e2", "e1"}},
		{"actor", store.AuditFilter{ActorUUID: "ops"}, []string{"e6", "e5", "e4"}},
		{"action", store.AuditFilter{Action: "door_grant.granted"}, []string{"e6", "e2"}},
		{"result", store.AuditFilter{Result: "failure"}, []string{"e6"}},
		{"both credential resource types", store.AuditFilter{ResourceTypes: []string{"credential", "credentials"}, ResourceID: "alice"}, []string{"e3", "e1"}},
		{"one resource type", store.AuditFilter{ResourceTypes: []string{"door"}}, []string{"e4"}},
		{"credential subject includes grants naming them", store.AuditFilter{Subject: &store.AuditSubject{Kind: store.AuditSubjectCredential, ID: "alice"}}, []string{"e3", "e2", "e1"}},
		{"door subject includes grants on it", store.AuditFilter{Subject: &store.AuditSubject{Kind: store.AuditSubjectDoor, ID: "front"}}, []string{"e4", "e2"}},
		{"admin user subject", store.AuditFilter{Subject: &store.AuditSubject{Kind: store.AuditSubjectAdminUser, ID: "u1"}}, []string{"e5"}},
		{"since and until", store.AuditFilter{Since: base.Add(time.Minute), Until: base.Add(3 * time.Minute)}, []string{"e3", "e2"}},
		{"before cursor", store.AuditFilter{Before: &store.AuditCursor{OccurredAtMS: base.Add(2 * time.Minute).UnixMilli(), ID: "e3"}}, []string{"e2", "e1"}},
	} {
		if got := ids(tt.f); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
	if _, err := as.ListAudit(ctx, store.AuditFilter{Subject: &store.AuditSubject{Kind: "bogus", ID: "x"}}); err == nil {
		t.Error("an unknown subject kind was accepted")
	}
}

// Entries in the same millisecond page by ID, and the cursor visits each
// exactly once.
func TestAuditStore_CursorAcrossTies(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	as := sqlitestore.NewAuditStore(conn, w)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, id := range []string{"b", "d", "a", "c", "e"} {
		if err := as.RecordAuditEntry(ctx, store.AuditEntry{ID: id, OccurredAt: at, Action: "credential.create", Result: "success"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := as.RecordAuditEntry(ctx, store.AuditEntry{ID: "z", OccurredAt: at.Add(-time.Second), Action: "credential.create", Result: "success"}); err != nil {
		t.Fatal(err)
	}
	var walked []string
	f := store.AuditFilter{Limit: 2}
	for range 10 {
		page, err := as.ListAudit(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page {
			walked = append(walked, e.ID)
		}
		if len(page) < 2 {
			break
		}
		last := page[len(page)-1]
		f.Before = &store.AuditCursor{OccurredAtMS: last.OccurredAt.UnixMilli(), ID: last.ID}
	}
	if want := []string{"e", "d", "c", "b", "a", "z"}; !slices.Equal(walked, want) {
		t.Errorf("walked %v, want %v", walked, want)
	}
}

// Each filtered audit page is read from an index already in page order.
func TestAuditStore_QueryPlans(t *testing.T) {
	conn := openTestDB(t)
	for idx, q := range map[string]string{
		"idx_audit_log_time":          `EXPLAIN QUERY PLAN SELECT id FROM audit_log WHERE (occurred_at_ms, id) < (?, ?) ORDER BY occurred_at_ms DESC, id DESC LIMIT ?`,
		"idx_audit_log_actor_time":    `EXPLAIN QUERY PLAN SELECT id FROM audit_log WHERE actor_uuid = ? AND (occurred_at_ms, id) < (?, ?) ORDER BY occurred_at_ms DESC, id DESC LIMIT ?`,
		"idx_audit_log_action_time":   `EXPLAIN QUERY PLAN SELECT id FROM audit_log WHERE action = ? AND (occurred_at_ms, id) < (?, ?) ORDER BY occurred_at_ms DESC, id DESC LIMIT ?`,
		"idx_audit_log_resource_time": `EXPLAIN QUERY PLAN SELECT id FROM audit_log WHERE resource_type = ? AND resource_id = ? AND (occurred_at_ms, id) < (?, ?) ORDER BY occurred_at_ms DESC, id DESC LIMIT ?`,
	} {
		n := strings.Count(q, "?")
		args := make([]any, n)
		for i := range args {
			args[i] = "x"
		}
		rows, err := conn.Query(q, args...)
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

// Entries written in the same millisecond come back in the order they were
// written, newest first: their ids are time-ordered.
func TestAuditStore_SameMillisecondKeepsWriteOrder(t *testing.T) {
	conn := openTestDB(t)
	w := newTestWriter(t, conn)
	ctx := context.Background()
	as := sqlitestore.NewAuditStore(conn, w)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var written []string
	for i := range 5 {
		action := fmt.Sprintf("credential.step%d", i)
		if err := as.RecordAuditEntry(ctx, store.AuditEntry{OccurredAt: at, Action: action}); err != nil {
			t.Fatal(err)
		}
		written = append(written, action)
	}
	got, err := as.ListAudit(ctx, store.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, e := range got {
		order = append(order, e.Action)
	}
	slices.Reverse(written)
	if !slices.Equal(order, written) {
		t.Errorf("order %v, want %v", order, written)
	}
}
