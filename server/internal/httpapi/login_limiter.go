package httpapi

import (
	"net"
	"sync"
	"time"
)

// loginLimiter enforces a sliding-window attempt limit on login routes: every
// attempt counts until it succeeds, which clears the source's count.
//
// It is keyed on the client host only, never on the submitted username: one
// source is locked out after threshold failures no matter how many usernames
// or passwords it cycles through, and the lockout response is identical for
// real and made-up usernames, so it reveals nothing about which accounts
// exist. The key is the TCP peer address (r.RemoteAddr); X-Forwarded-For is
// deliberately not trusted because a client can set it to dodge the limit.
//
// Expired entries for every host are purged whenever an attempt is counted,
// so memory stays bounded by the number of hosts that tried recently.
//
// Safe for concurrent use.
type loginLimiter struct {
	mu        sync.Mutex
	window    time.Duration
	threshold int
	entries   map[string][]time.Time // host → recent attempt timestamps, oldest first
	now       func() time.Time       // injectable so tests can move time
}

func newLoginLimiter(window time.Duration, threshold int) *loginLimiter {
	return &loginLimiter{
		window:    window,
		threshold: threshold,
		entries:   make(map[string][]time.Time),
		now:       time.Now,
	}
}

// loginKey returns the rate-limit key for a remote address: its host, with
// the port stripped so a client cannot reset its count by reconnecting.
func loginKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr // no port: use the raw string
	}
	return host
}

// Attempt counts an attempt from the source before its password is checked,
// and reports false, counting nothing, when the source already has threshold
// attempts in the window. Counting first is what makes the limit hold for
// requests sent in parallel: each takes a slot before its bcrypt compare, so
// no more than threshold of them are ever checked (SRV-AUTH-02). A failed
// sign-in leaves its slot counted; call Reset after a success, and Forget
// when the attempt ended in a server fault rather than a refusal. Expired
// entries for every source are dropped.
func (l *loginLimiter) Attempt(remoteAddr string) (at time.Time, ok bool) {
	now := l.now().UTC()
	key := loginKey(remoteAddr)

	l.mu.Lock()
	defer l.mu.Unlock()

	for k := range l.entries {
		l.purge(k, now)
	}
	if len(l.entries[key]) >= l.threshold {
		return time.Time{}, false
	}
	l.entries[key] = append(l.entries[key], now)
	return now, true
}

// Forget uncounts one attempt Attempt counted at at.
func (l *loginLimiter) Forget(remoteAddr string, at time.Time) {
	key := loginKey(remoteAddr)

	l.mu.Lock()
	defer l.mu.Unlock()

	times := l.entries[key]
	for i, t := range times {
		if t.Equal(at) {
			l.entries[key] = append(times[:i:i], times[i+1:]...)
			break
		}
	}
	if len(l.entries[key]) == 0 {
		delete(l.entries, key)
	}
}

// Reset clears the source's failure record after a successful login.
func (l *loginLimiter) Reset(remoteAddr string) {
	key := loginKey(remoteAddr)

	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.entries, key)
}

// purge removes timestamps older than the window from one entry.
// Must be called with l.mu held.
func (l *loginLimiter) purge(key string, now time.Time) {
	times := l.entries[key]
	cutoff := now.Add(-l.window)
	i := 0
	for i < len(times) && times[i].Before(cutoff) {
		i++
	}
	if i > 0 {
		l.entries[key] = times[i:]
	}
	if len(l.entries[key]) == 0 {
		delete(l.entries, key)
	}
}
