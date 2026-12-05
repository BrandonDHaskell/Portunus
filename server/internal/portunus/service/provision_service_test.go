package service_test

// Integration tests for ProvisionService: the PEU gate here, the sponsor flow
// in provision_branches_test.go.

import (
	"context"
	"testing"
	"time"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
)

var testSecret = []byte("test-secret-key-32-bytes-padding!!")

const testModuleID = "pm-000000000002"

// sponsorReq is a PEU request: the sponsor's card, then the credential's.
func sponsorReq(sponsorUID, credUID []byte) types.ProvisionCredentialRequest {
	return types.ProvisionCredentialRequest{
		ModuleID:      testModuleID,
		SponsorUID:    sponsorUID,
		CredentialUID: credUID,
	}
}

// ── PEU gate ──────────────────────────────────────────────────────────────────

// TestProvision_ACUModule_Blocked uses a real sqlite device store so that the
// module_type column is checked.  The module must be commissioned (enabled +
// commissioned_at_ms set) so that IsKnown returns true; only then does the PEU
// gate fire and return unauthorized.
func TestProvision_ACUModule_Blocked(t *testing.T) {
	conn, writer := openSvcTestDB(t)

	// Insert a commissioned ACU module (default module_type = 'access_control_unit').
	now := time.Now().UTC().UnixMilli()
	if _, err := conn.Exec(`
INSERT INTO modules(module_id, enabled, commissioned_at_ms, created_at_ms, updated_at_ms)
VALUES ('ac-000000000003', 1, ?, ?, ?)`, now, now, now); err != nil {
		t.Fatalf("insert acu-module: %v", err)
	}

	maStore := sqlitestore.NewCredentialStore(conn, writer)
	eventStore := memory.NewAccessEventStore()
	deviceStore := sqlitestore.NewDeviceStore(conn, writer)
	registry := service.NewDeviceRegistry(deviceStore)

	svc := service.NewProvisionService(
		registry, maStore, eventStore,
		testSecret, nil,
	)

	req := types.ProvisionCredentialRequest{
		ModuleID:      "ac-000000000003",
		SponsorUID:    []byte{0x04, 0x09, 0x09, 0x09},
		CredentialUID: []byte{0x04, 0x01, 0x02, 0x03},
	}
	resp, err := svc.Provision(context.Background(), req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if resp.Status != types.ProvisionStatusUnauthorized {
		t.Errorf("expected unauthorized for ACU module, got status=%q detail=%q", resp.Status, resp.Detail)
	}
}

// ── Capture path ──────────────────────────────────────────────────────────────
