package service_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

type expiryFixture struct {
	worker *service.ExpiryWorker
	ms     store.MemberAccessStore
	as     store.DoorAuthorizationStore
	conn   *sql.DB
}

// newExpiryWorkerFixture wires a worker against a real in-memory SQLite DB,
// with the audit log in the same database and one door, "front".
func newExpiryWorkerFixture(t *testing.T, ttlDays, archiveAfterDays int) expiryFixture {
	t.Helper()
	conn, writer := openSvcTestDB(t)
	ms := sqlitestore.NewMemberAccessStore(conn, writer)
	seedDoor(t, conn, "front")
	worker := service.NewExpiryWorker(ms, sqlitestore.NewAuditStore(conn, writer), service.ExpiryWorkerConfig{
		IntervalMinutes:  9999, // large: each test runs the start-up sweep only
		PendingTTLDays:   ttlDays,
		ArchiveAfterDays: archiveAfterDays,
	}, silentLogger())
	return expiryFixture{worker: worker, ms: ms, as: sqlitestore.NewDoorAuthorizationStore(conn, writer), conn: conn}
}

// sweepOnce starts the worker (which runs an immediate sweep), then stops it.
// A brief sleep lets the initial sweep goroutine complete its DB writes before
// the context is cancelled, the same pattern as access_service_member_test.go.
func sweepOnce(t *testing.T, w *service.ExpiryWorker) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	cancel()
	w.Stop()
}

func (f expiryFixture) member(t *testing.T, id string, withDoor bool) {
	t.Helper()
	ctx := context.Background()
	if err := f.ms.CreateMember(ctx, id, "", testHash(id), nil, nil); err != nil {
		t.Fatal(err)
	}
	if withDoor {
		if _, err := f.as.GrantAuthorization(ctx, id, "front", "", nil); err != nil {
			t.Fatal(err)
		}
	}
}

// backdate moves when a member entered its current state into the past.
func (f expiryFixture) backdate(t *testing.T, id string, ago time.Duration) {
	t.Helper()
	if _, err := f.conn.Exec(`UPDATE member_access SET state_changed_at_ms = ? WHERE uuid = ?`,
		time.Now().Add(-ago).UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
}

func (f expiryFixture) state(t *testing.T, id string) store.MemberState {
	t.Helper()
	rec, err := f.ms.GetMember(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.State
}

func (f expiryFixture) auditCount(t *testing.T, action, member string) int {
	t.Helper()
	var n int
	if err := f.conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND resource_id = ? AND actor_type = 'system'`,
		action, member).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ── stale created sweep ──────────────────────────────────────────────────────

// A member still waiting for a door after the TTL is archived; one waiting
// for less time, or one that has a door, is left alone.
func TestExpiryWorker_ArchivesStaleCreated(t *testing.T) {
	f := newExpiryWorkerFixture(t, 7, 0)
	f.member(t, "stale", false)
	f.member(t, "fresh", false)
	f.member(t, "has-door", true)
	f.backdate(t, "stale", 8*24*time.Hour)
	f.backdate(t, "has-door", 30*24*time.Hour)

	sweepOnce(t, f.worker)

	for id, want := range map[string]store.MemberState{
		"stale":    store.MemberStateArchived,
		"fresh":    store.MemberStateCreated,
		"has-door": store.MemberStatePendingPermission,
	} {
		if got := f.state(t, id); got != want {
			t.Errorf("%s = %s, want %s", id, got, want)
		}
	}
}

func TestExpiryWorker_ZeroTTLDisablesStaleCreatedSweep(t *testing.T) {
	f := newExpiryWorkerFixture(t, 0, 0)
	f.member(t, "old", false)
	f.backdate(t, "old", 365*24*time.Hour)

	sweepOnce(t, f.worker)

	if got := f.state(t, "old"); got != store.MemberStateCreated {
		t.Errorf("worker with TTL=0 archived a member: %s", got)
	}
}

// ── inactivity and the archive threshold ─────────────────────────────────────

// A hard expiry makes a member inactive, audited per member as a system
// action; once inactive past the threshold it is archived and audited again.
func TestExpiryWorker_InactiveThenArchived(t *testing.T) {
	f := newExpiryWorkerFixture(t, 0, 7)
	ctx := context.Background()
	f.member(t, "lapsing", true)
	f.member(t, "long-gone", true)
	past := time.Now().Add(-time.Hour)
	for _, id := range []string{"lapsing", "long-gone"} {
		if err := f.ms.UpdateMemberPolicy(ctx, id, &past, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.ms.InactivateByHardDeadline(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.backdate(t, "long-gone", 8*24*time.Hour)
	// A member that only now passes its hard expiry is made inactive by the sweep.
	f.member(t, "now-due", true)
	if err := f.ms.UpdateMemberPolicy(ctx, "now-due", &past, nil); err != nil {
		t.Fatal(err)
	}

	sweepOnce(t, f.worker)

	for id, want := range map[string]store.MemberState{
		"lapsing":   store.MemberStateInactive,
		"long-gone": store.MemberStateArchived,
		"now-due":   store.MemberStateInactive,
	} {
		if got := f.state(t, id); got != want {
			t.Errorf("%s = %s, want %s", id, got, want)
		}
	}
	if n := f.auditCount(t, service.ActionMemberExpire, "now-due"); n != 1 {
		t.Errorf("now-due: %d member.expire entries, want 1", n)
	}
	if n := f.auditCount(t, service.ActionMemberArchive, "long-gone"); n != 1 {
		t.Errorf("long-gone: %d system member.archive entries, want 1", n)
	}
	if grants, _ := f.as.ListByMember(ctx, "long-gone"); len(grants) != 1 || grants[0].RevokedReason != store.RevokedReasonMemberArchived {
		t.Errorf("long-gone grants = %+v, want one revoked by archiving", grants)
	}
}

func TestExpiryWorker_ZeroArchiveThresholdKeepsInactiveMembers(t *testing.T) {
	f := newExpiryWorkerFixture(t, 0, 0)
	ctx := context.Background()
	f.member(t, "gone", true)
	past := time.Now().Add(-time.Hour)
	if err := f.ms.UpdateMemberPolicy(ctx, "gone", &past, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ms.InactivateByHardDeadline(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.backdate(t, "gone", 365*24*time.Hour)

	sweepOnce(t, f.worker)

	if got := f.state(t, "gone"); got != store.MemberStateInactive {
		t.Errorf("worker with archive threshold 0 archived a member: %s", got)
	}
}
