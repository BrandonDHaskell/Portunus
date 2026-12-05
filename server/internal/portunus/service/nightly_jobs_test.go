package service

import (
	"context"
	"errors"
	"io"
	"log"
	"sync/atomic"
	"testing"
	"time"
)

// The next run is the first start time after now, in UTC: whatever the
// host's zone, so a daylight-saving change never skips or repeats a night.
func TestNextRun(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	for _, tc := range []struct {
		name string
		now  time.Time
		h, m int
		want time.Time
	}{
		{"later today", time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC), 2, 0, time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)},
		{"already passed", time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC), 2, 0, time.Date(2026, 3, 2, 2, 0, 0, 0, time.UTC)},
		{"exactly now runs tomorrow", time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC), 2, 0, time.Date(2026, 3, 2, 2, 0, 0, 0, time.UTC)},
		{"year end", time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC), 2, 0, time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)},
		// 2026-03-08 is the US spring-forward day: in UTC nothing moves.
		{"local zone ignored", time.Date(2026, 3, 8, 1, 30, 0, 0, ny), 7, 0, time.Date(2026, 3, 8, 7, 0, 0, 0, time.UTC)},
	} {
		if got := NextRun(tc.now, tc.h, tc.m); !got.Equal(tc.want) {
			t.Errorf("%s: NextRun = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The runner waits until the start time, runs every job once, waits again,
// and rereads the start time when told it changed, without a restart.
func TestNightlyJobs_RunsAndReschedules(t *testing.T) {
	clock := time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC)
	start := atomic.Value{}
	start.Store("02:00")
	waits := make(chan time.Duration, 10)
	fire := make(chan time.Time)
	n := NewNightlyJobs(func(context.Context) (string, error) { return start.Load().(string), nil }, log.New(io.Discard, "", 0))
	n.now = func() time.Time { return clock }
	n.after = func(d time.Duration) <-chan time.Time { waits <- d; return fire }
	var runs atomic.Int32
	n.Add(NightlyJob{Name: "count", Run: func(context.Context) error { runs.Add(1); return nil }})
	n.Add(NightlyJob{Name: "fail", Run: func(context.Context) error { return errors.New("boom") }})
	n.Start(context.Background())
	defer n.Stop()

	if d := <-waits; d != time.Hour {
		t.Fatalf("first wait %s, want 1h (to 02:00)", d)
	}
	start.Store("05:30")
	n.Reschedule()
	if d := <-waits; d != 4*time.Hour+30*time.Minute {
		t.Fatalf("wait after reschedule %s, want 4h30m (to 05:30)", d)
	}
	fire <- clock
	<-waits // waiting for the next night
	if runs.Load() != 1 {
		t.Fatalf("job ran %d times, want 1", runs.Load())
	}
	last := n.LastRun()
	if last == nil || last.Results["count"] != "" || last.Results["fail"] != "boom" || last.Incomplete {
		t.Fatalf("last run = %+v", last)
	}
}

// A run that reaches its time limit stops the jobs left and says so.
func TestNightlyJobs_TimeLimit(t *testing.T) {
	n := NewNightlyJobs(func(context.Context) (string, error) { return "02:00", nil }, log.New(io.Discard, "", 0))
	n.limit = 10 * time.Millisecond
	n.Add(NightlyJob{Name: "slow", Run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
	n.Add(NightlyJob{Name: "after", Run: func(context.Context) error { t.Error("job after the limit ran"); return nil }})
	n.run(context.Background())
	last := n.LastRun()
	if last == nil || !last.Incomplete || last.Results["after"] == "" {
		t.Fatalf("last run = %+v, want incomplete with the second job not started", last)
	}
}
