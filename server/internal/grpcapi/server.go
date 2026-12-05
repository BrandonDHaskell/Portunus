// Package grpcapi implements the PortunusService gRPC interface.
//
// This is the gRPC counterpart of the httpapi package.  Both delegate to
// the same service layer (heartbeat, access, admin) — the only difference
// is the transport protocol:
//
//	httpapi:  HTTP/1.1  + protobuf or JSON  (ESP32 legacy / admin API)
//	grpcapi:  HTTP/2    + gRPC              (ESP32 with gRPC firmware)
//
// The gRPC server runs on a separate port (PORTUNUS_GRPC_ADDR) and can
// co-exist with the HTTP server.  HMAC request authentication is handled
// by a gRPC unary interceptor (see interceptors.go), mirroring the HTTP
// middleware in httpapi.
package grpcapi

import (
	"context"
	"errors"
	"log"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/devicesig"
	"github.com/BrandonDHaskell/Portunus/server/internal/pbconvert"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Dependencies holds the services needed by the gRPC handler.
type Dependencies struct {
	Logger           *log.Logger
	HeartbeatService *service.HeartbeatService
	AccessService    *service.AccessService
	ProvisionService *service.ProvisionService
	// HMACSecret is the pre-shared key used to sign AccessResponse messages.
	// When non-empty the server attaches an x-portunus-sig trailing metadata
	// entry so the device can verify the response before acting on it.
	// Must match CONFIG_PORTUNUS_HMAC_SECRET in the firmware.
	HMACSecret string
}

// Server implements pb.PortunusServiceServer.
type Server struct {
	pb.UnimplementedPortunusServiceServer

	logger           *log.Logger
	heartbeatService *service.HeartbeatService
	accessService    *service.AccessService
	provisionService *service.ProvisionService
	hmacSecret       string
}

// NewServer creates a gRPC server handler that delegates to the service layer.
func NewServer(d Dependencies) *Server {
	return &Server{
		logger:           d.Logger,
		heartbeatService: d.HeartbeatService,
		accessService:    d.AccessService,
		provisionService: d.ProvisionService,
		hmacSecret:       d.HMACSecret,
	}
}

// ─── Heartbeat ──────────────────────────────────────────────────────────────

func (s *Server) SendHeartbeat(ctx context.Context, req *pb.HeartbeatRequest) (*pb.HeartbeatResponse, error) {
	// Convert protobuf request → domain type (shared with HTTP).
	domainReq := pbconvert.HeartbeatRequestFromProto(req)

	// Delegate to the service layer (same code path as HTTP).
	resp, err := s.heartbeatService.Record(ctx, domainReq)
	if err != nil {
		if errors.Is(err, service.ErrInvalidModuleID) {
			return nil, status.Errorf(codes.InvalidArgument, "invalid module_id: %v", err)
		}
		s.logger.Printf("heartbeat gRPC error: %v", err)
		return nil, status.Errorf(codes.Internal, "unexpected server error")
	}

	// Convert domain response → protobuf.
	return pbconvert.HeartbeatResponseToProto(resp), nil
}

// ─── Access ─────────────────────────────────────────────────────────────────

func (s *Server) RequestAccess(ctx context.Context, req *pb.AccessRequest) (*pb.AccessResponse, error) {
	// Convert protobuf request → domain type.
	domainReq := types.AccessRequest{
		ModuleID:    req.GetModuleId(),
		CardUID:     req.GetCardUid(),
		RequestedAt: req.GetRequestedAt(),
		Nonce:       req.GetNonce(),
	}
	if req.DoorClosed != nil {
		dc := req.GetDoorClosed()
		domainReq.DoorClosed = &dc
	}

	// Delegate to the service layer.
	resp, err := s.accessService.Decide(ctx, domainReq)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidModuleID):
			return nil, status.Errorf(codes.InvalidArgument, "invalid module_id: %v", err)
		case errors.Is(err, service.ErrInvalidCardUID):
			return nil, status.Errorf(codes.InvalidArgument, "invalid card_uid: %v", err)
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
			return nil, status.FromContextError(err).Err()
		default:
			s.logger.Printf("access_request gRPC error: %v", err)
			return nil, status.Errorf(codes.Internal, "unexpected server error")
		}
	}

	pbResp := &pb.AccessResponse{
		Ok:         resp.OK,
		Known:      resp.Known,
		Granted:    resp.Granted,
		Reason:     resp.Reason,
		ModuleId:   resp.ModuleID,
		ServerTime: resp.ServerTime,
	}

	if sig := devicesig.AccessResponseSig(s.hmacSecret, domainReq.ModuleID, domainReq.CardUID, domainReq.Nonce, resp.Granted); sig != "" {
		// An unsigned response is treated as a deny by the module, so a failure
		// here fails closed; log it so the cause is visible.
		if err := grpc.SetTrailer(ctx, metadata.Pairs(hmacHeaderKey, sig)); err != nil {
			s.logger.Printf("access_request: response signature trailer not set: %v", err)
		}
	}

	return pbResp, nil
}

// ─── Provision ──────────────────────────────────────────────────────────────

func (s *Server) ProvisionCredential(ctx context.Context, req *pb.ProvisionCredentialRequest) (*pb.ProvisionCredentialResponse, error) {
	domainReq := pbconvert.ProvisionRequestFromProto(req)

	resp, err := s.provisionService.Provision(ctx, domainReq)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidModuleID):
			return nil, status.Errorf(codes.InvalidArgument, "invalid module_id: %v", err)
		case errors.Is(err, service.ErrProvisionCredentialUIDRequired):
			return nil, status.Errorf(codes.InvalidArgument, "invalid credential_uid: %v", err)
		default:
			s.logger.Printf("provision_credential gRPC error: %v", err)
			return nil, status.Errorf(codes.Internal, "unexpected server error")
		}
	}

	if !resp.Known {
		return nil, status.Errorf(codes.NotFound, "unknown module")
	}

	return &pb.ProvisionCredentialResponse{
		CredentialId: resp.CredentialID,
		Status:       pbconvert.DomainProvisionStatusToProto(resp.Status),
		Detail:       resp.Detail,
	}, nil
}

// ─── Sponsor door picker ────────────────────────────────────────────────────

// ListSponsorDoors returns the doors a sponsor can hand on, for a PEU's door
// picker. The reply is signed in the x-portunus-sig trailer.
func (s *Server) ListSponsorDoors(ctx context.Context, req *pb.SponsorDoorsRequest) (*pb.SponsorDoorsResponse, error) {
	domainReq := pbconvert.SponsorDoorsRequestFromProto(req)
	resp, err := s.provisionService.SponsorDoors(ctx, domainReq)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrInvalidModuleID):
			return nil, status.Errorf(codes.InvalidArgument, "invalid module_id: %v", err)
		case errors.Is(err, service.ErrProvisionCredentialUIDRequired):
			return nil, status.Errorf(codes.InvalidArgument, "invalid sponsor_credential_uid: %v", err)
		default:
			s.logger.Printf("list_sponsor_doors gRPC error: %v", err)
			return nil, status.Errorf(codes.Internal, "unexpected server error")
		}
	}
	if !resp.Known {
		return nil, status.Errorf(codes.NotFound, "unknown module")
	}
	pbResp := pbconvert.SponsorDoorsResponseToProto(resp)
	if sig := devicesig.SponsorDoorsResponseSig(s.hmacSecret, domainReq.ModuleID, domainReq.Nonce, int32(pbResp.GetStatus()),
		resp.DoorsDigest, resp.Truncated, resp.DoorNames); sig != "" {
		if err := grpc.SetTrailer(ctx, metadata.Pairs(hmacHeaderKey, sig)); err != nil {
			s.logger.Printf("list_sponsor_doors: set signature trailer: %v", err)
			return nil, status.Errorf(codes.Internal, "could not sign the reply")
		}
	}
	return pbResp, nil
}
