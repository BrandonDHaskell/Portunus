package grpcapi

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
)

// FuzzHMACProjection checks that the signed request projections never panic,
// refuse a string field holding the '|' separator, and otherwise encode every
// field so it can be recovered: two different requests then never share a
// signed payload.
func FuzzHMACProjection(f *testing.F) {
	f.Add("ac-000000000001", "04:A3:2B:1C", []byte("0123456789abcdef"), "2026-11-27T12:00:00Z", uint32(7), []byte{0x04, 0xA3})
	f.Add("", "", []byte{}, "", uint32(0), []byte{})
	f.Add("a|b", "c|d", []byte{0xff}, "|", uint32(4294967295), []byte{0x00})
	f.Add("ac-000000000001", "04|A3", []byte{0x01}, "2026-11-27T12:00:00Z", uint32(1), []byte{0x04})
	f.Fuzz(func(t *testing.T, moduleID, cardUID string, nonce []byte, requestedAt string, seq uint32, uid []byte) {
		hasSep := strings.ContainsRune(moduleID, '|') || strings.ContainsRune(cardUID, '|') ||
			strings.ContainsRune(requestedAt, '|')
		access, accessErr := hmacProjection(&pb.AccessRequest{
			ModuleId: moduleID, CardUid: cardUID, Nonce: nonce, RequestedAt: requestedAt,
		})
		heartbeat, hbErr := hmacProjection(&pb.HeartbeatRequest{ModuleId: moduleID, Sequence: seq})
		// The sponsor's UID is the credential's reversed: a second, independent
		// byte string without changing the fuzz signature (and its corpus).
		sponsor := slices.Clone(uid)
		slices.Reverse(sponsor)
		provision, provErr := hmacProjection(&pb.ProvisionCredentialRequest{
			ModuleId: moduleID, SponsorCredentialUid: sponsor, CredentialUid: uid, Nonce: nonce, RequestedAt: requestedAt,
		})
		modSep, reqSep := strings.ContainsRune(moduleID, '|'), strings.ContainsRune(requestedAt, '|')
		if (accessErr == nil) == hasSep || (hbErr == nil) == modSep || (provErr == nil) == (modSep || reqSep) {
			t.Fatalf("separator check wrong: access %v, heartbeat %v, provision %v", accessErr, hbErr, provErr)
		}
		if hasSep {
			return
		}
		want := []string{"access", moduleID, cardUID, hex.EncodeToString(nonce), requestedAt, "-"}
		if got := strings.Split(string(access), "|"); !slices.Equal(got, want) {
			t.Fatalf("access projection %q splits to %q, want %q", access, got, want)
		}
		want = []string{"heartbeat", moduleID, fmt.Sprint(seq), "0", "", "", "-", "-", "0", "-", "-", "0", ""}
		if got := strings.Split(string(heartbeat), "|"); !slices.Equal(got, want) {
			t.Fatalf("heartbeat projection %q splits to %q, want %q", heartbeat, got, want)
		}
		want = []string{"provision", moduleID, hex.EncodeToString(sponsor), hex.EncodeToString(uid), hex.EncodeToString(nonce), requestedAt}
		if got := strings.Split(string(provision), "|"); !slices.Equal(got, want) {
			t.Fatalf("provision projection %q splits to %q, want %q", provision, got, want)
		}
	})
}
