package grpcapi_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"testing"
	"time"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/grpcapi"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/replay"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

const testHMACSecret = "test-hmac-secret"

// hmacSigHeader matches the unexported hmacHeaderKey in interceptors.go.
const hmacSigHeader = "x-portunus-sig"

// sign computes the HMAC signature for req using the same projection as the interceptor.
func sign(req interface{}, secret string) string {
	var proj string
	switch m := req.(type) {
	case *pb.HeartbeatRequest:
		rssi := "-"
		if m.RssiDbm != nil {
			rssi = fmt.Sprint(*m.RssiDbm)
		}
		proj = fmt.Sprintf("heartbeat|%s|%d|%d|%s|%s|%s|%s|%d|%s|%s|%d|%x",
			m.ModuleId, m.Sequence, m.UptimeS, m.FirmwareVersion, m.Ip, testOptBool(m.DoorClosed), rssi,
			m.FreeHeapBytes, testOptBool(m.ReaderOk), testOptBool(m.StrikeOk), m.DroppedEvents, m.Challenge)
	case *pb.AccessRequest:
		proj = fmt.Sprintf("access|%s|%s|%s|%s|%s",
			m.ModuleId,
			m.CardUid,
			hex.EncodeToString(m.Nonce),
			m.RequestedAt,
			testOptBool(m.DoorClosed),
		)
	case *pb.ProvisionCredentialRequest:
		proj = fmt.Sprintf("provision|%s|%x|%x|%s|%s",
			m.ModuleId, m.SponsorCredentialUid, m.CredentialUid, hex.EncodeToString(m.Nonce), m.RequestedAt)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(proj))
	return hex.EncodeToString(mac.Sum(nil))
}

// testOptBool is the projection's optional bool, written independently of
// the code under test.
func testOptBool(b *bool) string {
	if b == nil {
		return "-"
	}
	if *b {
		return "1"
	}
	return "0"
}

func invoke(interceptor grpc.UnaryServerInterceptor, ctx context.Context, req interface{}) (interface{}, error) {
	info := &grpc.UnaryServerInfo{FullMethod: "/portunus.v1.PornusService/Test"}
	handler := func(_ context.Context, r interface{}) (interface{}, error) { return r, nil }
	return interceptor(ctx, req, info, handler)
}

func assertCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s error, got nil", want)
	}
	st, ok := status.FromError(err)
	if !ok {
		t.Fatalf("expected gRPC status error, got %T: %v", err, err)
	}
	if st.Code() != want {
		t.Errorf("expected %s, got %s: %s", want, st.Code(), st.Message())
	}
}

// freshAccessRequest returns an AccessRequest with a unique nonce and a
// current timestamp — the minimum valid payload for replay-protected requests.
func freshAccessRequest(moduleID, cardUID string) *pb.AccessRequest {
	nonce := make([]byte, 16)
	for i := range nonce {
		nonce[i] = byte(i + 1) // deterministic but unique per test call if args differ
	}
	return &pb.AccessRequest{
		ModuleId:    moduleID,
		CardUid:     cardUID,
		Nonce:       nonce,
		RequestedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
}

// ── empty secret ─────────────────────────────────────────────────────────────

func TestHMACInterceptor_EmptySecret_Passthrough(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor("", nil, nil)
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1}

	_, err := invoke(interceptor, context.Background(), req)
	if err != nil {
		t.Fatalf("empty secret should be a no-op passthrough, got: %v", err)
	}
}

// ── valid signatures ──────────────────────────────────────────────────────────

func TestHMACInterceptor_ValidHeartbeat_Passes(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 42}

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))

	_, err := invoke(interceptor, ctx, req)
	if err != nil {
		t.Fatalf("valid heartbeat HMAC should pass, got: %v", err)
	}
}

func TestHMACInterceptor_ValidAccessRequest_Passes(t *testing.T) {
	store := replay.NewStore(60 * time.Second)
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, store, nil)
	req := freshAccessRequest("ac-000000000001", "AABBCCDD")

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))

	_, err := invoke(interceptor, ctx, req)
	if err != nil {
		t.Fatalf("valid access-request HMAC should pass, got: %v", err)
	}
}

// ── rejection cases ───────────────────────────────────────────────────────────

func TestHMACInterceptor_MissingMetadata_Unauthenticated(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1}

	_, err := invoke(interceptor, context.Background(), req)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_MissingSignatureHeader_Unauthenticated(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1}

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("some-other-header", "value"))
	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_WrongSecret_Unauthenticated(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1}

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, "wrong-secret")))
	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_TamperedField_Unauthenticated(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)

	// Signature computed for door-001, but request claims door-002.
	sigReq := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1}
	sendReq := &pb.HeartbeatRequest{ModuleId: "ac-000000000002", Sequence: 1}

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(sigReq, testHMACSecret)))
	_, err := invoke(interceptor, ctx, sendReq)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_BadHexSignature_Unauthenticated(t *testing.T) {
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1}

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, "not-valid-hex!!"))
	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)
}

// ── replay protection ─────────────────────────────────────────────────────────

func TestHMACInterceptor_ReplayedNonce_Unauthenticated(t *testing.T) {
	store := replay.NewStore(60 * time.Second)
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, store, nil)
	req := freshAccessRequest("ac-000000000001", "AABBCCDD")

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))

	// First request succeeds.
	if _, err := invoke(interceptor, ctx, req); err != nil {
		t.Fatalf("first request should pass, got: %v", err)
	}

	// Identical request (same nonce) is a replay — must be rejected.
	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_FreshNonce_Accepted(t *testing.T) {
	store := replay.NewStore(60 * time.Second)
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, store, nil)

	// Two requests with different nonces from the same module should both pass.
	req1 := freshAccessRequest("ac-000000000001", "AABBCCDD")
	req2 := freshAccessRequest("ac-000000000001", "AABBCCDD")
	req2.Nonce = make([]byte, 16)
	for i := range req2.Nonce {
		req2.Nonce[i] = byte(i + 100)
	}

	ctx1 := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req1, testHMACSecret)))
	ctx2 := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req2, testHMACSecret)))

	if _, err := invoke(interceptor, ctx1, req1); err != nil {
		t.Fatalf("first request should pass, got: %v", err)
	}
	if _, err := invoke(interceptor, ctx2, req2); err != nil {
		t.Fatalf("second request with fresh nonce should pass, got: %v", err)
	}
}

func TestHMACInterceptor_StaleTimestamp_Unauthenticated(t *testing.T) {
	store := replay.NewStore(60 * time.Second)
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, store, nil)

	req := freshAccessRequest("ac-000000000001", "AABBCCDD")
	// Timestamp 90 seconds in the past — outside the 60s window.
	req.RequestedAt = time.Now().UTC().Add(-90 * time.Second).Format(time.RFC3339Nano)

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))

	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_EmptyTimestamp_Rejected(t *testing.T) {
	// When HMAC is enabled, a missing requested_at is always rejected (F-5).
	// Firmware must provide a synchronised clock timestamp.
	store := replay.NewStore(60 * time.Second)
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, store, nil)

	req := freshAccessRequest("ac-000000000001", "AABBCCDD")
	req.RequestedAt = "" // clock not synced

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))

	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)
}

func TestHMACInterceptor_NoStore_NoReplayCheck(t *testing.T) {
	// When store is nil, replay protection is disabled — same nonce can repeat.
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, nil, nil)
	req := freshAccessRequest("ac-000000000001", "AABBCCDD")

	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))

	if _, err := invoke(interceptor, ctx, req); err != nil {
		t.Fatalf("first request should pass, got: %v", err)
	}
	if _, err := invoke(interceptor, ctx, req); err != nil {
		t.Fatalf("repeated request with no store should pass, got: %v", err)
	}
}

// ── nonce required (parity with the HTTP path) ───────────────────────────────

// A correctly signed AccessRequest with no nonce must be rejected whether or
// not a replay store is wired: without a nonce the replay store has nothing
// to record, so the request could be replayed inside the timestamp window.
func TestHMACInterceptor_AccessRequestWithoutNonce_Unauthenticated(t *testing.T) {
	for name, rs := range map[string]*replay.Store{"with replay store": replay.NewStore(time.Minute), "without replay store": nil} {
		t.Run(name, func(t *testing.T) {
			req := freshAccessRequest("ac-000000000001", "04:A3:2B:1C")
			req.Nonce = nil
			ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))
			_, err := invoke(grpcapi.HMACInterceptor(testHMACSecret, rs, nil), ctx, req)
			assertCode(t, err, codes.Unauthenticated)
		})
	}
}

// Heartbeats carry no nonce and stay accepted.
func TestHMACInterceptor_HeartbeatNeedsNoNonce(t *testing.T) {
	req := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 9}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))
	if _, err := invoke(grpcapi.HMACInterceptor(testHMACSecret, replay.NewStore(time.Minute), nil), ctx, req); err != nil {
		t.Fatalf("signed heartbeat rejected: %v", err)
	}
}

// ── per-module signature failure reporting ───────────────────────────────────

func TestHMACInterceptor_ReportsFailuresPerModule(t *testing.T) {
	mon := service.NewDeviceAuthMonitor(log.New(io.Discard, "", 0))
	ic := grpcapi.HMACInterceptor(testHMACSecret, replay.NewStore(time.Minute), mon)
	peerCtx := func(md metadata.MD) context.Context {
		ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 42), Port: 7000}})
		if md != nil {
			ctx = metadata.NewIncomingContext(ctx, md)
		}
		return ctx
	}

	// A module flashed with a different secret.
	hb := &pb.HeartbeatRequest{ModuleId: "ac-0000000005a1", Sequence: 1}
	_, err := invoke(ic, peerCtx(metadata.Pairs(hmacSigHeader, sign(hb, "old-secret"))), hb)
	assertCode(t, err, codes.Unauthenticated)
	f, ok := mon.ForModule("ac-0000000005a1")
	if !ok || f.Count != 1 || f.LastReason != service.ReasonBadSignature || f.LastTransport != "grpc" || f.LastPeer != "10.0.0.42:7000" {
		t.Fatalf("bad signature not reported: %+v %v", f, ok)
	}

	// No signature at all.
	ar := freshAccessRequest("ac-0000000000ee", "04:A3:2B:1C")
	_, err = invoke(ic, peerCtx(metadata.MD{}), ar)
	assertCode(t, err, codes.Unauthenticated)
	if f, ok := mon.ForModule("ac-0000000000ee"); !ok || f.LastReason != service.ReasonMissingSignature {
		t.Fatalf("missing signature not reported: %+v %v", f, ok)
	}

	// A correctly signed request is not a failure.
	good := &pb.HeartbeatRequest{ModuleId: "ac-0000000005a4", Sequence: 2}
	if _, err := invoke(ic, peerCtx(metadata.Pairs(hmacSigHeader, sign(good, testHMACSecret))), good); err != nil {
		t.Fatalf("signed request rejected: %v", err)
	}
	if _, ok := mon.ForModule("ac-0000000005a4"); ok {
		t.Fatal("a valid request was reported as a failure")
	}
}

// Provision requests carry replay protection like access requests: a nonce is
// required, and a replayed one is refused. A replay could otherwise enroll a
// card again or bring back a credential who has lapsed again.
func TestHMACInterceptor_ProvisionReplayProtection(t *testing.T) {
	store := replay.NewStore(time.Minute)
	interceptor := grpcapi.HMACInterceptor(testHMACSecret, store, nil)
	req := &pb.ProvisionCredentialRequest{
		ModuleId: "pm-0000000000c1", SponsorCredentialUid: []byte{0x04, 0x5A}, CredentialUid: []byte{0x04, 0xA3},
		Nonce: bytes.Repeat([]byte{0x3C}, 16), RequestedAt: time.Now().UTC().Format(time.RFC3339),
	}
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(hmacSigHeader, sign(req, testHMACSecret)))
	if _, err := invoke(interceptor, ctx, req); err != nil {
		t.Fatalf("first provision request: %v", err)
	}
	_, err := invoke(interceptor, ctx, req)
	assertCode(t, err, codes.Unauthenticated)

	noNonce := &pb.ProvisionCredentialRequest{ModuleId: req.ModuleId, SponsorCredentialUid: req.SponsorCredentialUid,
		CredentialUid: req.CredentialUid, RequestedAt: req.RequestedAt}
	ctx = metadata.NewIncomingContext(context.Background(), metadata.Pairs(hmacSigHeader, sign(noNonce, testHMACSecret)))
	_, err = invoke(grpcapi.HMACInterceptor(testHMACSecret, nil, nil), ctx, noNonce)
	assertCode(t, err, codes.Unauthenticated)

	// The sponsor's card is signed: swapping it breaks the signature.
	swapped := &pb.ProvisionCredentialRequest{ModuleId: req.ModuleId, SponsorCredentialUid: []byte{0x04, 0x99},
		CredentialUid: req.CredentialUid, Nonce: bytes.Repeat([]byte{0x3D}, 16), RequestedAt: req.RequestedAt}
	signedFor := &pb.ProvisionCredentialRequest{ModuleId: req.ModuleId, SponsorCredentialUid: req.SponsorCredentialUid,
		CredentialUid: req.CredentialUid, Nonce: swapped.Nonce, RequestedAt: req.RequestedAt}
	ctx = metadata.NewIncomingContext(context.Background(), metadata.Pairs(hmacSigHeader, sign(signedFor, testHMACSecret)))
	_, err = invoke(grpcapi.HMACInterceptor(testHMACSecret, nil, nil), ctx, swapped)
	assertCode(t, err, codes.Unauthenticated)
}
