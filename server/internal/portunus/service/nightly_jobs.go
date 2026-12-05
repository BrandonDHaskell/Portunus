package service

import (
	"context"
	"log"
	"sync"
	"time"
)

// NightlyRunLimit is the longest one night's run may take; work it does not
// reach waits for the next night (log archive plan S15).
const NightlyRunLimit = 3 * time.Hour

// NightlyJob is one piece of overnight work. Run gets a context that ends at
// the run's time limit or at shutdown, and should stop between batches.
type NightlyJob struct {
	Name string
	Run  func(ctx context.Context) error
}

// NightlyRun is what the last run did.
type NightlyRun struct {
	Started, Finished time.Time
	// Results maps each job to "" on success, or its error.
	Results map[string]string
	// Incomplete is true when the run hit its time limit.
	Incomplete bool
}

// NightlyJobs runs its jobs once a night at the start time set in the
// console, in UTC so there are no daylight-saving gaps or repeats. A night
// the server is down is skipped: the work waits for the next one. Runs never
// overlap, and a new start time takes effect at once.
type NightlyJobs struct {
	startTime  func(ctx context.Context) (string, error)
	jobs       []NightlyJob
	logger     *log.Logger
	limit      time.Duration
	now        func() time.Time
	after      func(time.Duration) <-chan time.Time
	reschedule chan struct{}
	bg         bgLoop

	mu   sync.Mutex
	last *NightlyRun
}

// NewNightlyJobs makes a runner that reads its start time (HH:MM, UTC) from
// startTime before every wait.
func NewNightlyJobs(startTime func(ctx context.Context) (string, error), logger *log.Logger) *NightlyJobs {
	return &NightlyJobs{
		startTime:  startTime,
		logger:     logger,
		limit:      NightlyRunLimit,
		now:        time.Now,
		after:      time.After,
		reschedule: make(chan struct{}, 1),
	}
}

// Add registers a job; call it before Start. Jobs run in the order added.
func (n *NightlyJobs) Add(job NightlyJob) { n.jobs = append(n.jobs, job) }

// Start begins waiting for the first start time.
func (n *NightlyJobs) Start(ctx context.Context) {
	if n.bg.start(ctx, n.loop) {
		n.logger.Printf("nightly jobs: %d job(s), runner started", len(n.jobs))
	}
}

// Stop cancels a run between batches and waits for the runner to exit.
func (n *NightlyJobs) Stop() { n.bg.stop() }

// Reschedule makes the runner read the start time again now. Called after
// the console changes it; a run in progress finishes first.
func (n *NightlyJobs) Reschedule() {
	select {
	case n.reschedule <- struct{}{}:
	default: // one pending is enough
	}
}

// LastRun returns the last run since the server started, or nil.
func (n *NightlyJobs) LastRun() *NightlyRun {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.last == nil {
		return nil
	}
	r := *n.last
	return &r
}

// NextRun is the first time at or after now with the given hour and minute,
// in UTC. A start time equal to now is not run again: the next one is a day
// later.
func NextRun(now time.Time, hour, minute int) time.Time {
	now = now.UTC()
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.UTC)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

func (n *NightlyJobs) loop(ctx context.Context) {
	for {
		start, err := n.startTime(ctx)
		h, m, ok := ParseStartTime(start)
		if err != nil || !ok {
			if err != nil && ctx.Err() == nil {
				n.logger.Printf("nightly jobs: read start time: %v; using %s", err, DefaultNightlyStartTime)
			}
			h, m, _ = ParseStartTime(DefaultNightlyStartTime)
		}
		now := n.now()
		next := NextRun(now, h, m)
		select {
		case <-ctx.Done():
			return
		case <-n.reschedule:
			continue
		case <-n.after(next.Sub(now)):
			n.run(ctx)
		}
	}
}

func (n *NightlyJobs) run(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, n.limit)
	defer cancel()
	r := &NightlyRun{Started: n.now().UTC(), Results: map[string]string{}}
	for _, j := range n.jobs {
		if ctx.Err() != nil {
			r.Results[j.Name] = "not started: " + ctx.Err().Error()
			continue
		}
		if err := j.Run(ctx); err != nil {
			r.Results[j.Name] = err.Error()
			n.logger.Printf("nightly jobs: %s: %v", j.Name, err)
		} else {
			r.Results[j.Name] = ""
		}
	}
	r.Finished = n.now().UTC()
	r.Incomplete = ctx.Err() == context.DeadlineExceeded
	n.mu.Lock()
	n.last = r
	n.mu.Unlock()
}
