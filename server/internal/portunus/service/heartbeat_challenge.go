package service

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"sync"
)

const challengeLen = 16

// challengeBook holds the one challenge each module may answer next. Entries
// are made only for chip-form ids on signed requests, so the fleet bounds it.
type challengeBook struct {
	mu      sync.Mutex
	current map[string][challengeLen]byte
}

// take reports whether got is moduleID's current challenge, and spends it
// either way: a challenge answers one heartbeat at most.
func (b *challengeBook) take(moduleID string, got []byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	want, ok := b.current[moduleID]
	delete(b.current, moduleID)
	return ok && len(got) == challengeLen && subtle.ConstantTimeCompare(got, want[:]) == 1
}

// issue makes moduleID's next challenge.
func (b *challengeBook) issue(moduleID string) ([]byte, error) {
	var c [challengeLen]byte
	if _, err := rand.Read(c[:]); err != nil {
		return nil, fmt.Errorf("heartbeat challenge: %w", err)
	}
	b.mu.Lock()
	b.current[moduleID] = c
	b.mu.Unlock()
	return c[:], nil
}
