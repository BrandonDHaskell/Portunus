package httpapi_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/BrandonDHaskell/Portunus/server/internal/devicesig"
	"github.com/BrandonDHaskell/Portunus/server/internal/httpapi"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

// newTestServer wires up the full dependency graph using in-memory stores
// and returns an httptest.Server whose URL can be hit with a plain http.Client.
func newTestServer(t *testing.T, knownModules []string, policy service.AccessPolicy) *httptest.Server {
	t.Helper()

	deviceStore := memory.NewDeviceStore(knownModules)
	heartbeatStore := memory.New()
	accessEventStore := memory.NewAccessEventStore()
	registry := service.NewDeviceRegistry(deviceStore)
	heartbeatSvc := service.NewHeartbeatService(heartbeatStore, registry)
	accessSvc := service.NewAccessService(registry, policy, accessEventStore)

	srv := httpapi.NewServer(httpapi.Dependencies{
		Logger:           log.New(io.Discard, "", 0),
		Addr:             ":0",
		HeartbeatService: heartbeatSvc,
		AccessService:    accessSvc,
	})

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// ── Heartbeat ────────────────────────────────────────────────────────────────

func TestHeartbeat_KnownModule_OK(t *testing.T) {
	ts := newTestServer(t, []string{"ac-000000000001"}, service.AccessPolicy{})

	body := []byte(`{"module_id":"ac-000000000001","uptime_s":42}`)
	resp, err := http.Post(ts.URL+"/v1/heartbeat", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var hbResp types.HeartbeatResponse
	if err := json.NewDecoder(resp.Body).Decode(&hbResp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if !hbResp.OK {
		t.Error("expected ok=true")
	}
	if !hbResp.Known {
		t.Error("expected known=true for a configured module")
	}
	if hbResp.ModuleID != "ac-000000000001" {
		t.Errorf("expected module_id=door-001, got %q", hbResp.ModuleID)
	}
}

func TestHeartbeat_UnknownModule_StillAccepted(t *testing.T) {
	ts := newTestServer(t, []string{"ac-000000000001"}, service.AccessPolicy{})

	body := []byte(`{"module_id":"ac-00000000dead","uptime_s":1}`)
	resp, err := http.Post(ts.URL+"/v1/heartbeat", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var hbResp types.HeartbeatResponse
	if err := json.NewDecoder(resp.Body).Decode(&hbResp); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !hbResp.OK {
		t.Error("expected ok=true (heartbeats are accepted from unknown modules)")
	}
	if hbResp.Known {
		t.Error("expected known=false for an unknown module")
	}
}

func TestHeartbeat_MissingModuleID_400(t *testing.T) {
	ts := newTestServer(t, nil, service.AccessPolicy{})

	body := []byte(`{"uptime_s":42}`)
	resp, err := http.Post(ts.URL+"/v1/heartbeat", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
}

func TestHeartbeat_InvalidJSON_400(t *testing.T) {
	ts := newTestServer(t, nil, service.AccessPolicy{})

	body := []byte(`not json at all`)
	resp, err := http.Post(ts.URL+"/v1/heartbeat", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
}

// ── Access Request ───────────────────────────────────────────────────────────

func TestAccessRequest_AllowAll_Granted(t *testing.T) {
	ts := newTestServer(t, []string{"ac-000000000001"}, service.AccessPolicy{AllowAll: true})

	body := []byte(`{"module_id":"ac-000000000001","card_uid":"AABBCCDD"}`)
	resp, err := http.Post(ts.URL+"/v1/access_request", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var ar types.AccessResponse
	if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !ar.Granted {
		t.Error("expected granted=true with AllowAll policy")
	}
	if ar.Reason != "allow_all" {
		t.Errorf("expected reason=allow_all, got %q", ar.Reason)
	}
}

// TestAccessRequest_MisconfiguredService_Returns500 verifies that the HTTP
// handler returns 500 (not a silent grant) when the access service is not
// fully wired — both credential-access and module-auth stores must be set.
func TestAccessRequest_MisconfiguredService_Returns500(t *testing.T) {
	ts := newTestServer(t, []string{"ac-000000000001"}, service.AccessPolicy{})
	// newTestServer does not wire credentialStore or doorGrantStore,
	// so Decide will return an internal error.

	body := []byte(`{"module_id":"ac-000000000001","card_uid":"04:AA:BB:CC"}`)
	resp, err := http.Post(ts.URL+"/v1/access_request", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("expected 500 for misconfigured service, got %d", resp.StatusCode)
	}
}

func TestAccessRequest_UnknownModule_403(t *testing.T) {
	ts := newTestServer(t, []string{"ac-000000000001"}, service.AccessPolicy{AllowAll: true})

	body := []byte(`{"module_id":"ac-000000000008","card_uid":"AABBCCDD"}`)
	resp, err := http.Post(ts.URL+"/v1/access_request", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", resp.StatusCode)
	}
}

func TestAccessRequest_MissingCredentialID_400(t *testing.T) {
	ts := newTestServer(t, []string{"ac-000000000001"}, service.AccessPolicy{})

	body := []byte(`{"module_id":"ac-000000000001"}`)
	resp, err := http.Post(ts.URL+"/v1/access_request", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
}

// D1: the HTTP path signs the access decision over the request's nonce with
// the same projection as the gRPC trailer (internal/devicesig).
func TestAccessRequest_ResponseSigSignsRequestNonce(t *testing.T) {
	const secret = "test-secret-not-a-deployment-value"
	registry := service.NewDeviceRegistry(memory.NewDeviceStore([]string{"ac-000000000001"}))
	srv := httpapi.NewServer(httpapi.Dependencies{
		Logger: log.New(io.Discard, "", 0),
		Addr:   ":0",
		AccessService: service.NewAccessService(registry,
			service.AccessPolicy{AllowAll: true}, memory.NewAccessEventStore()),
		HMACSecret: secret,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	sigFor := func(nonce []byte) string {
		body, err := json.Marshal(types.AccessRequest{
			ModuleID: "ac-000000000001", CardUID: "04:A3:2B:1C", Nonce: nonce,
		})
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/access_request", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Portunus-Sig", hex.EncodeToString(mac.Sum(nil)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		return resp.Header.Get("X-Portunus-Sig")
	}

	n1 := bytes.Repeat([]byte{0x11}, 16)
	n2 := bytes.Repeat([]byte{0x22}, 16)
	s1, s2 := sigFor(n1), sigFor(n2)
	if want := devicesig.AccessResponseSig(secret, "ac-000000000001", "04:A3:2B:1C", n1, true); s1 != want {
		t.Errorf("response sig for n1 = %q, want %q", s1, want)
	}
	if s1 == s2 {
		t.Error("requests with different nonces got the same signature")
	}
}
