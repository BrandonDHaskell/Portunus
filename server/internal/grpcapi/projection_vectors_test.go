package grpcapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/hmacvectors"
)

// PROTO-18: the request projections the interceptor verifies are
// byte-identical to the shared golden vectors the firmware test also reads.
func TestHMACProjection_SharedGoldenVectors(t *testing.T) {
	key, vectors, err := hmacvectors.Load()
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, v := range vectors {
		var req interface{}
		switch v.Kind {
		case "heartbeat":
			f := v.Fields
			num := func(i int) uint64 {
				n, err := strconv.ParseUint(f[i], 10, 64)
				if err != nil {
					t.Fatalf("%s: field %d: %v", v.Projection, i, err)
				}
				return n
			}
			challenge, err := hex.DecodeString(f[11])
			if err != nil {
				t.Fatalf("%s: %v", v.Projection, err)
			}
			hb := &pb.HeartbeatRequest{ModuleId: f[0], Sequence: uint32(num(1)), UptimeS: num(2),
				FirmwareVersion: f[3], Ip: f[4], DoorClosed: vecBool(t, f[5]), FreeHeapBytes: uint32(num(7)),
				ReaderOk: vecBool(t, f[8]), StrikeOk: vecBool(t, f[9]), DroppedEvents: uint32(num(10)), Challenge: challenge}
			if f[6] != "" {
				r, err := strconv.ParseInt(f[6], 10, 32)
				if err != nil {
					t.Fatalf("%s: %v", v.Projection, err)
				}
				r32 := int32(r)
				hb.RssiDbm = &r32
			}
			req = hb
		case "access":
			nonce, err := hex.DecodeString(v.Fields[2])
			if err != nil {
				t.Fatalf("%s: %v", v.Projection, err)
			}
			req = &pb.AccessRequest{ModuleId: v.Fields[0], CardUid: v.Fields[1],
				Nonce: nonce, RequestedAt: v.Fields[3], DoorClosed: vecBool(t, v.Fields[4])}
		case "provision":
			var raw [3][]byte
			for i, h := range v.Fields[1:4] {
				b, err := hex.DecodeString(h)
				if err != nil {
					t.Fatalf("%s: %v", v.Projection, err)
				}
				raw[i] = b
			}
			req = &pb.ProvisionCredentialRequest{ModuleId: v.Fields[0], SponsorCredentialUid: raw[0],
				CredentialUid: raw[1], Nonce: raw[2], RequestedAt: v.Fields[4]}
		case "provision_pick":
			var raw [3][]byte
			for i, h := range v.Fields[1:4] {
				b, err := hex.DecodeString(h)
				if err != nil {
					t.Fatalf("%s: %v", v.Projection, err)
				}
				raw[i] = b
			}
			mask, err := strconv.ParseUint(v.Fields[5], 10, 32)
			if err != nil {
				t.Fatalf("%s: %v", v.Projection, err)
			}
			digest, err := hex.DecodeString(v.Fields[6])
			if err != nil {
				t.Fatalf("%s: %v", v.Projection, err)
			}
			req = &pb.ProvisionCredentialRequest{ModuleId: v.Fields[0], SponsorCredentialUid: raw[0],
				CredentialUid: raw[1], Nonce: raw[2], RequestedAt: v.Fields[4], DoorMask: uint32(mask), DoorsDigest: digest}
		case "sponsor_doors":
			sponsor, err1 := hex.DecodeString(v.Fields[1])
			nonce, err2 := hex.DecodeString(v.Fields[2])
			if err1 != nil || err2 != nil {
				t.Fatalf("%s: %v %v", v.Projection, err1, err2)
			}
			req = &pb.SponsorDoorsRequest{ModuleId: v.Fields[0], SponsorCredentialUid: sponsor, Nonce: nonce, RequestedAt: v.Fields[3]}
		default:
			continue // access_resp, sponsor_doors_resp: devicesig's test
		}
		got, err := hmacProjection(req)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != v.Projection {
			t.Errorf("%s projection = %q, want %q", v.Kind, got, v.Projection)
		}
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write(got)
		if sig := hex.EncodeToString(mac.Sum(nil)); sig != v.HMAC {
			t.Errorf("%s HMAC = %s, want %s", v.Projection, sig, v.HMAC)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no request vectors checked")
	}
}

// vecBool reads an optional bool vector field: "" (written "-") is absent.
func vecBool(t *testing.T, f string) *bool {
	t.Helper()
	switch f {
	case "":
		return nil
	case "0", "1":
		b := f == "1"
		return &b
	}
	t.Fatalf("bool field %q", f)
	return nil
}

// A string field holding the separator is refused, so no two requests can
// sign the same projection by moving a "|" between fields.
func TestHMACProjection_RefusesSeparatorInFields(t *testing.T) {
	for _, req := range []interface{}{
		&pb.HeartbeatRequest{ModuleId: "ac-000000000001", FirmwareVersion: "1|2"},
		&pb.HeartbeatRequest{ModuleId: "ac-000000000001", Ip: "a|b"},
		&pb.AccessRequest{ModuleId: "ac-000000000001", CardUid: "04|A3"},
		&pb.ProvisionCredentialRequest{ModuleId: "pm-000000000001", RequestedAt: "x|y"},
	} {
		if _, err := hmacProjection(req); err == nil {
			t.Errorf("%T with a separator projected without error", req)
		}
	}
}
