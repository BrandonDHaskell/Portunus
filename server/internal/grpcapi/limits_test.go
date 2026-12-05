package grpcapi_test

import (
	"context"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/grpcapi"
)

// countingServer answers heartbeats and counts how many reached a handler.
type countingServer struct {
	pb.UnimplementedPortunusServiceServer
	calls int
}

func (c *countingServer) SendHeartbeat(context.Context, *pb.HeartbeatRequest) (*pb.HeartbeatResponse, error) {
	c.calls++
	return &pb.HeartbeatResponse{Ok: true}, nil
}

// An unsigned call is refused before its message is read, and a message far
// larger than any device sends is refused, whatever it claims (GRPC-SEC-01).
func TestLimitOptions_RefuseUnsignedAndOversized(t *testing.T) {
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(grpcapi.LimitOptions(true)...)
	handler := &countingServer{}
	pb.RegisterPortunusServiceServer(srv, handler)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := pb.NewPortunusServiceClient(conn)
	small := &pb.HeartbeatRequest{ModuleId: "ac-000000000001"}

	if _, err := client.SendHeartbeat(context.Background(), small); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("unsigned call = %v, want Unauthenticated", err)
	}
	signed := metadata.AppendToOutgoingContext(context.Background(), "x-portunus-sig", "00")
	big := &pb.HeartbeatRequest{ModuleId: "ac-000000000001", FirmwareVersion: strings.Repeat("x", grpcapi.MaxRecvMsgBytes)}
	if _, err := client.SendHeartbeat(signed, big); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("oversized call = %v, want ResourceExhausted", err)
	}
	if _, err := client.SendHeartbeat(signed, small); err != nil {
		t.Fatalf("signed small call: %v", err)
	}
	if handler.calls != 1 {
		t.Fatalf("%d calls reached the handler, want 1", handler.calls)
	}
}
