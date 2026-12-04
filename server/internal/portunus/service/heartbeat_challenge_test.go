package service_test

import (
	"context"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// countingHeartbeats counts heartbeats written, over the memory store.
type countingHeartbeats struct {
	*memory.Store
	n int
}

func (c *countingHeartbeats) UpsertHeartbeat(ctx context.Context, id string, rec store.HeartbeatRecord) error {
	c.n++
	return c.Store.UpsertHeartbeat(ctx, id, rec)
}

// With challenges required, a heartbeat counts only when it echoes the
// current one: the first after a boot is not recorded, and a replay of a
// recorded heartbeat carries a spent challenge (SRV-DEV-03).
func TestHeartbeat_ChallengeRequired(t *testing.T) {
	const id = "ac-000000000001"
	hs := &countingHeartbeats{Store: memory.New()}
	svc := service.NewHeartbeatService(hs, service.NewDeviceRegistry(memory.NewDeviceStore([]string{id})))
	svc.RequireChallenge()
	ctx := context.Background()
	beat := func(challenge []byte) types.HeartbeatResponse {
		t.Helper()
		resp, err := svc.Record(ctx, types.HeartbeatRequest{ModuleID: id, Challenge: challenge})
		if err != nil {
			t.Fatal(err)
		}
		if !resp.OK || len(resp.Challenge) != 16 || resp.ServerTime == "" {
			t.Fatalf("reply = %+v, want ok with a 16-byte challenge and the time", resp)
		}
		return resp
	}

	first := beat(nil)
	if first.Recorded || hs.n != 0 {
		t.Fatalf("first heartbeat after boot recorded (%v, %d writes)", first.Recorded, hs.n)
	}
	second := beat(first.Challenge)
	if !second.Recorded || hs.n != 1 {
		t.Fatalf("heartbeat with the current challenge not recorded (%v, %d writes)", second.Recorded, hs.n)
	}
	if replay := beat(first.Challenge); replay.Recorded || hs.n != 1 {
		t.Fatalf("replayed heartbeat recorded (%d writes)", hs.n)
	}
	// The replay spent the challenge the real module held: its next heartbeat
	// only gets a new one, and the one after that counts again.
	if missed := beat(second.Challenge); missed.Recorded {
		t.Fatal("a spent challenge was accepted")
	} else if again := beat(missed.Challenge); !again.Recorded || hs.n != 2 {
		t.Fatalf("module did not recover after one interval (%d writes)", hs.n)
	}
	if short := beat([]byte{1, 2, 3}); short.Recorded {
		t.Fatal("a short challenge was accepted")
	}
}

// Without RequireChallenge (no HMAC), every heartbeat is recorded and no
// challenge is sent.
func TestHeartbeat_NoChallengeWithoutHMAC(t *testing.T) {
	const id = "ac-000000000001"
	hs := &countingHeartbeats{Store: memory.New()}
	svc := service.NewHeartbeatService(hs, service.NewDeviceRegistry(memory.NewDeviceStore([]string{id})))
	resp, err := svc.Record(context.Background(), types.HeartbeatRequest{ModuleID: id})
	if err != nil || !resp.Recorded || resp.Challenge != nil || hs.n != 1 {
		t.Fatalf("resp %+v, err %v, writes %d", resp, err, hs.n)
	}
}
