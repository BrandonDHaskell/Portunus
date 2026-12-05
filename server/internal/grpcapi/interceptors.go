package grpcapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/replay"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// hmacHeaderKey is the gRPC metadata key for the HMAC-SHA256 signature.
// This matches the PORTUNUS_HMAC_HEADER_NAME on the ESP32 side.
// gRPC metadata keys are lowercase by convention.
const hmacHeaderKey = "x-portunus-sig"

// hmacProjection builds the canonical byte string that the firmware signs.
//
// Projection formats (must match proto_*_projection() in the firmware's
// services/server_comm/src/access_protocol.cpp; both sides test
// proto/testdata/hmac_vectors.txt):
//
//	Heartbeat:  "heartbeat|{module_id}|{sequence}|{uptime_s}|{firmware_version}|{ip}|{door_closed}|{rssi_dbm}|{free_heap_bytes}|{reader_ok}|{strike_ok}|{dropped_events}|{hex(challenge)}"
//	Access:     "access|{module_id}|{card_uid}|{nonce_hex}|{requested_at}|{door_closed}"
//	Provision:  "provision|{module_id}|{hex(sponsor_credential_uid)}|{hex(credential_uid)}|{nonce_hex}|{requested_at}"
//	            then "|{door_mask}|{hex(doors_digest)}" when doors_digest is set
//	Sponsor doors: "sponsor_doors|{module_id}|{hex(sponsor_credential_uid)}|{nonce_hex}|{requested_at}"
//
// The access and provision projections include the nonce (hex-encoded) and
// requested_at so that every request has a unique signed payload: a captured
// request cannot be replayed because the nonce is single-use. requested_at
// must be present when HMAC is enabled; the server rejects requests with
// empty timestamps. A replayed provision request could otherwise enroll a
// card again or bring back a credential who has since lapsed again.
//
// Every field a device sends is in its projection, so nothing it reports can
// be changed under a valid signature (SRV-DEV-04, GRPC-INT-01). An optional
// bool is "1", "0" or "-" when absent; an optional number is "-" when absent.
// A heartbeat has no clock to send (the module sets its clock from the
// reply), so its freshness comes from the server's challenge instead.
func hmacProjection(req interface{}) ([]byte, error) {
	switch m := req.(type) {
	case *pb.HeartbeatRequest:
		if err := noSeparator(m.ModuleId, m.FirmwareVersion, m.Ip); err != nil {
			return nil, err
		}
		return []byte(fmt.Sprintf("heartbeat|%s|%d|%d|%s|%s|%s|%s|%d|%s|%s|%d|%s",
			m.ModuleId, m.Sequence, m.UptimeS, m.FirmwareVersion, m.Ip,
			optBool(m.DoorClosed), optInt(m.RssiDbm), m.FreeHeapBytes,
			optBool(m.ReaderOk), optBool(m.StrikeOk), m.DroppedEvents,
			hex.EncodeToString(m.Challenge),
		)), nil
	case *pb.AccessRequest:
		if err := noSeparator(m.ModuleId, m.CardUid, m.RequestedAt); err != nil {
			return nil, err
		}
		return []byte(fmt.Sprintf("access|%s|%s|%s|%s|%s",
			m.ModuleId,
			m.CardUid,
			hex.EncodeToString(m.Nonce),
			m.RequestedAt,
			optBool(m.DoorClosed),
		)), nil
	case *pb.ProvisionCredentialRequest:
		if err := noSeparator(m.ModuleId, m.RequestedAt); err != nil {
			return nil, err
		}
		// Both raw UIDs: the sponsor's and the credential's. Matches the
		// firmware projection. A door pick (doors_digest set) is appended,
		// so a PEU without a picker signs exactly what it always has.
		p := fmt.Sprintf("provision|%s|%x|%x|%s|%s",
			m.ModuleId, m.SponsorCredentialUid, m.CredentialUid,
			hex.EncodeToString(m.Nonce), m.RequestedAt)
		if len(m.DoorsDigest) > 0 {
			p += fmt.Sprintf("|%d|%x", m.DoorMask, m.DoorsDigest)
		}
		return []byte(p), nil
	case *pb.SponsorDoorsRequest:
		if err := noSeparator(m.ModuleId, m.RequestedAt); err != nil {
			return nil, err
		}
		return []byte(fmt.Sprintf("sponsor_doors|%s|%x|%s|%s",
			m.ModuleId, m.SponsorCredentialUid, hex.EncodeToString(m.Nonce), m.RequestedAt)), nil
	default:
		return nil, fmt.Errorf("unsupported request type %T", req)
	}
}

// noSeparator refuses a string field holding the projection's separator:
// two requests that differ only in where a "|" falls would otherwise sign
// the same. Firmware never sends one.
func noSeparator(fields ...string) error {
	for _, f := range fields {
		if strings.Contains(f, "|") {
			return fmt.Errorf("field contains the projection separator")
		}
	}
	return nil
}

// optBool renders an optional bool in a projection: "-" when absent.
func optBool(b *bool) string {
	switch {
	case b == nil:
		return "-"
	case *b:
		return "1"
	}
	return "0"
}

// optInt renders an optional int32 in a projection: "-" when absent.
func optInt(v *int32) string {
	if v == nil {
		return "-"
	}
	return strconv.Itoa(int(*v))
}

// HMACInterceptor returns a gRPC unary server interceptor that verifies
// the HMAC-SHA256 signature attached as custom metadata by the ESP32, then
// — for AccessRequests — checks the request against store to reject replays.
//
// The signature is computed over a canonical projection of key request fields
// (see hmacProjection), not the raw protobuf bytes. This avoids spurious
// mismatches caused by wire-format differences between Nanopb and the Go
// protobuf library. The HTTP path signs the raw body; the gRPC path signs
// the projection — both use the same pre-shared secret.
//
// When secret is empty, the interceptor is a no-op pass-through.
// replayStore may be nil to disable replay protection (not recommended for production).
// monitor, when non-nil, is told about every missing or invalid signature with
// the module id the request claimed, so a module whose NVS secret no longer
// matches the server can be identified.
func HMACInterceptor(secret string, replayStore *replay.Store, monitor *service.DeviceAuthMonitor) grpc.UnaryServerInterceptor {
	if secret == "" {
		// No secret configured — pass everything through.
		return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
			return handler(ctx, req)
		}
	}

	secretBytes := []byte(secret)

	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		report := func(reason string) {
			monitor.RecordFailure(claimedModuleID(req), peerAddr(ctx), "grpc", reason)
		}

		// Extract the signature from metadata.
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			report(service.ReasonMissingSignature)
			return nil, status.Errorf(codes.Unauthenticated, "missing metadata")
		}

		sigs := md.Get(hmacHeaderKey)
		if len(sigs) == 0 {
			report(service.ReasonMissingSignature)
			return nil, status.Errorf(codes.Unauthenticated, "missing %s header", hmacHeaderKey)
		}
		receivedHex := sigs[0]

		// Decode the hex-encoded signature.
		receivedSig, err := hex.DecodeString(receivedHex)
		if err != nil {
			report(service.ReasonBadSignature)
			return nil, status.Errorf(codes.Unauthenticated, "invalid %s: bad hex", hmacHeaderKey)
		}

		// Build the canonical projection the firmware signed.
		projection, projErr := hmacProjection(req)
		if projErr != nil {
			return nil, status.Errorf(codes.Internal, "HMAC projection: %v", projErr)
		}

		// Compute expected HMAC-SHA256.
		mac := hmac.New(sha256.New, secretBytes)
		mac.Write(projection)
		expectedSig := mac.Sum(nil)

		if !hmac.Equal(receivedSig, expectedSig) {
			report(service.ReasonBadSignature)
			return nil, status.Errorf(codes.Unauthenticated, "invalid %s signature", hmacHeaderKey)
		}

		if rr, ok := req.(replayable); ok {
			// A nonce is mandatory, as on the HTTP path: without one the
			// replay store has nothing to record and the signed request
			// could be replayed inside the timestamp window.
			if len(rr.GetNonce()) == 0 {
				return nil, status.Errorf(codes.Unauthenticated, "nonce is required for this request")
			}
			// Replay protection, when a store is wired.
			if replayStore != nil {
				if err := replayStore.Check(rr.GetModuleId(), hex.EncodeToString(rr.GetNonce()), rr.GetRequestedAt()); err != nil {
					return nil, replayErrToStatus(err)
				}
			}
		}

		return handler(ctx, req)
	}
}

// replayable is a request that carries replay protection: access and
// provision requests.
type replayable interface {
	GetModuleId() string
	GetNonce() []byte
	GetRequestedAt() string
}

// replayErrToStatus converts a replay sentinel error into a gRPC status error.
func replayErrToStatus(err error) error {
	switch {
	case errors.Is(err, replay.ErrNonceSeen):
		return status.Errorf(codes.Unauthenticated, "replay: nonce already seen")
	case errors.Is(err, replay.ErrTimestampWindow):
		return status.Errorf(codes.Unauthenticated, "replay: request timestamp out of window")
	case errors.Is(err, replay.ErrTimestampRequired):
		return status.Errorf(codes.Unauthenticated, "replay: requested_at is required")
	case errors.Is(err, replay.ErrTimestampInvalid):
		return status.Errorf(codes.InvalidArgument, "replay: invalid requested_at timestamp")
	default:
		return status.Errorf(codes.Unauthenticated, "replay: %v", err)
	}
}

// LoggingInterceptor returns a gRPC unary server interceptor that logs
// each RPC call with its method, duration, peer address, and status.
func LoggingInterceptor(logger *log.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		start := time.Now()

		// Extract peer address for logging.
		peerAddr := "unknown"
		if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
			peerAddr = p.Addr.String()
		}

		resp, err := handler(ctx, req)

		duration := time.Since(start)
		st, _ := status.FromError(err)

		logger.Printf("grpc %s from=%s status=%s dur=%s",
			info.FullMethod, peerAddr, st.Code(), duration.Round(time.Microsecond))

		return resp, err
	}
}

// claimedModuleID returns the module id a device request names. It is not
// authenticated; it only labels a signature failure for diagnosis.
func claimedModuleID(req interface{}) string {
	if m, ok := req.(interface{ GetModuleId() string }); ok {
		return m.GetModuleId()
	}
	return ""
}

func peerAddr(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		return p.Addr.String()
	}
	return "unknown"
}
