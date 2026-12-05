package grpcapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/grpcapi"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/memory"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

var testCredSecret = []byte("grpcapi-test-credential-secret")

// newSQLiteServer wires every gRPC dependency against in-memory SQLite with
// the real migrations, the way main.go does, and returns the server and DB.
func newSQLiteServer(t *testing.T) (*grpcapi.Server, *sql.DB) {
	t.Helper()
	safe := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	conn, err := sql.Open("sqlite", fmt.Sprintf("file:grpc_%s?mode=memory&cache=shared&_pragma=foreign_keys(1)", safe))
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := db.Migrate(context.Background(), conn); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	w := db.NewWorker(conn)
	t.Cleanup(func() { w.Close(); conn.Close() })

	registry := service.NewDeviceRegistry(sqlitestore.NewDeviceStore(conn, w))
	credentials := sqlitestore.NewCredentialStore(conn, w)
	events := sqlitestore.NewAccessEventStore(conn, w)
	access := service.NewAccessService(registry, service.AccessPolicy{}, events)
	access.SetCredentialHashSecret(testCredSecret)
	access.SetCredentialStore(credentials)
	access.SetDoorGrantStore(sqlitestore.NewDoorGrantStore(conn, w))
	access.SetTimeZone(time.UTC)

	srv := grpcapi.NewServer(grpcapi.Dependencies{
		Logger:           log.New(io.Discard, "", 0),
		HeartbeatService: service.NewHeartbeatService(sqlitestore.NewHeartbeatStore(conn, w), registry),
		AccessService:    access,
		ProvisionService: service.NewProvisionService(registry, credentials, events, testCredSecret, sqlitestore.NewAuditStore(conn, w)),
	})
	return srv, conn
}

// seedModuleRow commissions a module. An access control unit gets a door of
// its own (door "<id>-door"); a provisioning console has none.
func seedModuleRow(t *testing.T, conn *sql.DB, id, moduleType string) {
	t.Helper()
	var door any
	if moduleType == "access_control_unit" {
		door = id + "-door"
		if _, err := conn.Exec(`INSERT INTO doors(door_id, name, created_at_ms, updated_at_ms) VALUES (?,?,0,0)`, door, door); err != nil {
			t.Fatalf("seed door: %v", err)
		}
	}
	if _, err := conn.Exec(`INSERT INTO modules(module_id, door_id, enabled, commissioned_at_ms, module_type, created_at_ms, updated_at_ms) VALUES (?,?,1,1,?,0,0)`, id, door, moduleType); err != nil {
		t.Fatalf("seed module: %v", err)
	}
}

func TestSendHeartbeat(t *testing.T) {
	srv, conn := newSQLiteServer(t)
	seedModuleRow(t, conn, "ac-000000000001", "access_control_unit")

	resp, err := srv.SendHeartbeat(context.Background(), &pb.HeartbeatRequest{ModuleId: "ac-000000000001", Sequence: 1})
	if err != nil {
		t.Fatalf("SendHeartbeat: %v", err)
	}
	if !resp.GetOk() || !resp.GetKnown() || resp.GetModuleId() != "ac-000000000001" || resp.GetServerTime() == "" {
		t.Fatalf("unexpected %+v", resp)
	}

	_, err = srv.SendHeartbeat(context.Background(), &pb.HeartbeatRequest{ModuleId: "  "})
	assertCode(t, err, codes.InvalidArgument)
}

func TestProvisionCredential(t *testing.T) {
	srv, conn := newSQLiteServer(t)
	seedModuleRow(t, conn, "pm-000000000001", "provisioning_enrollment_unit")
	seedModuleRow(t, conn, "ac-000000000004", "access_control_unit")
	uid := []byte{0x04, 0xA3, 0x2B, 0x1C}
	sponsor := []byte{0x04, 0x5A, 0x5A, 0x01}
	seedActiveSponsor(t, conn, sponsor)
	ctx := context.Background()

	resp, err := srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{ModuleId: "pm-000000000001", SponsorCredentialUid: sponsor, CredentialUid: uid})
	if err != nil {
		t.Fatalf("ProvisionCredential: %v", err)
	}
	if resp.GetCredentialId() == "" || resp.GetStatus() != pb.ProvisionStatus_PROVISION_STATUS_ENROLLED {
		t.Fatalf("unexpected %+v", resp)
	}

	resp, err = srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{ModuleId: "pm-000000000001", SponsorCredentialUid: sponsor, CredentialUid: uid})
	if err != nil {
		t.Fatalf("duplicate scan: %v", err)
	}
	if resp.GetStatus() != pb.ProvisionStatus_PROVISION_STATUS_DUPLICATE_PENDING {
		t.Fatalf("duplicate scan status = %v, want DUPLICATE_PENDING", resp.GetStatus())
	}

	// Old firmware sends no sponsor: refused.
	resp, err = srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{ModuleId: "pm-000000000001", CredentialUid: []byte{0x04, 0x77}})
	if err != nil || resp.GetStatus() != pb.ProvisionStatus_PROVISION_STATUS_UNAUTHORIZED || resp.GetCredentialId() != "" {
		t.Fatalf("unsponsored capture = %+v, %v; want UNAUTHORIZED", resp, err)
	}

	resp, err = srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{ModuleId: "ac-000000000004", SponsorCredentialUid: sponsor, CredentialUid: uid})
	if err != nil {
		t.Fatalf("ACU provision: %v", err)
	}
	if resp.GetStatus() != pb.ProvisionStatus_PROVISION_STATUS_UNAUTHORIZED || resp.GetCredentialId() != "" {
		t.Fatalf("ACU must not provision: %+v", resp)
	}

	_, err = srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{ModuleId: "pm-000000000001"})
	assertCode(t, err, codes.InvalidArgument)
	_, err = srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{CredentialUid: uid})
	assertCode(t, err, codes.InvalidArgument)
	_, err = srv.ProvisionCredential(ctx, &pb.ProvisionCredentialRequest{ModuleId: "pm-00000000dead", CredentialUid: uid})
	assertCode(t, err, codes.NotFound)
}

func TestRequestAccess_ErrorMapping(t *testing.T) {
	srv, conn := newSQLiteServer(t)
	seedModuleRow(t, conn, "ac-000000000001", "access_control_unit")
	ctx := context.Background()

	_, err := srv.RequestAccess(ctx, &pb.AccessRequest{CardUid: "04:A3:2B:1C"})
	assertCode(t, err, codes.InvalidArgument)
	_, err = srv.RequestAccess(ctx, &pb.AccessRequest{ModuleId: "ac-000000000001"})
	assertCode(t, err, codes.InvalidArgument)

	resp, err := srv.RequestAccess(ctx, &pb.AccessRequest{ModuleId: "ac-000000000001", CardUid: "04:A3:2B:1C"})
	if err != nil {
		t.Fatalf("RequestAccess: %v", err)
	}
	if resp.GetGranted() || resp.GetReason() != "credential_not_found" {
		t.Fatalf("unenrolled card: granted=%v reason=%q", resp.GetGranted(), resp.GetReason())
	}
}

// A service that skipped Validate() must surface as Internal, never a grant.
func TestRequestAccess_MisconfiguredServiceIsInternal(t *testing.T) {
	registry := service.NewDeviceRegistry(memory.NewDeviceStore([]string{"ac-000000000001"}))
	srv := grpcapi.NewServer(grpcapi.Dependencies{
		Logger:        log.New(io.Discard, "", 0),
		AccessService: service.NewAccessService(registry, service.AccessPolicy{}, memory.NewAccessEventStore()),
	})
	resp, err := srv.RequestAccess(context.Background(), &pb.AccessRequest{ModuleId: "ac-000000000001", CardUid: "04:A3:2B:1C"})
	assertCode(t, err, codes.Internal)
	if resp != nil {
		t.Fatalf("got a response alongside the error: %+v", resp)
	}
}

func TestLoggingInterceptor(t *testing.T) {
	var buf bytes.Buffer
	ic := grpcapi.LoggingInterceptor(log.New(&buf, "", 0))
	ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 9), Port: 5555}})
	info := &grpc.UnaryServerInfo{FullMethod: "/portunus.v1.PortunusService/RequestAccess"}

	_, err := ic(ctx, nil, info, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.PermissionDenied, "nope")
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("interceptor altered the handler error: %v", err)
	}
	line := buf.String()
	for _, want := range []string{info.FullMethod, "from=10.0.0.9:5555", "status=PermissionDenied"} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q missing %q", line, want)
		}
	}

	buf.Reset()
	_, _ = ic(context.Background(), nil, info, func(context.Context, any) (any, error) { return "ok", nil })
	if !strings.Contains(buf.String(), "from=unknown") || !strings.Contains(buf.String(), "status=OK") {
		t.Errorf("no-peer log line = %q", buf.String())
	}
}

// seedActiveSponsor inserts an active credential whose card is uid, able to
// sponsor at a PEU.
func seedActiveSponsor(t *testing.T, conn *sql.DB, uid []byte) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO credentials(credential_id, credential_hash, created_at_ms, lifecycle_state)
		VALUES ('sponsor-1', ?, 0, 'active')`, service.HashCardUID(uid, testCredSecret)); err != nil {
		t.Fatalf("seed sponsor: %v", err)
	}
}

// ListSponsorDoors over gRPC: the same service as HTTP, with gRPC status
// codes for a malformed request and an unknown module.
func TestListSponsorDoors(t *testing.T) {
	srv, conn := newSQLiteServer(t)
	seedModuleRow(t, conn, "pm-000000000001", "provisioning_enrollment_unit")
	ctx := context.Background()

	_, err := srv.ListSponsorDoors(ctx, &pb.SponsorDoorsRequest{ModuleId: "door-001", SponsorCredentialUid: []byte{4}})
	assertCode(t, err, codes.InvalidArgument)
	_, err = srv.ListSponsorDoors(ctx, &pb.SponsorDoorsRequest{ModuleId: "pm-0000000000ff", SponsorCredentialUid: []byte{4}})
	assertCode(t, err, codes.NotFound)
	resp, err := srv.ListSponsorDoors(ctx, &pb.SponsorDoorsRequest{ModuleId: "pm-000000000001", SponsorCredentialUid: []byte{4, 1, 2, 3}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetStatus() != pb.SponsorDoorsStatus_SPONSOR_DOORS_STATUS_SPONSOR_NOT_ACTIVE || len(resp.GetDoors()) != 0 {
		t.Fatalf("unknown sponsor: %+v", resp)
	}
}
