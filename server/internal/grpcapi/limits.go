package grpcapi

import (
	"context"
	"net"

	"golang.org/x/net/netutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
)

// Device messages are a few hundred bytes; the HTTP device path caps a body
// at 4 KiB. gRPC's defaults (4 MiB a message, unlimited streams) let an
// unauthenticated caller make the server buffer megabytes per call before the
// signature is even checked (GRPC-SEC-01).
const (
	MaxRecvMsgBytes      = 4096
	MaxConcurrentStreams = 4   // per connection; firmware opens at most 2
	MaxConnections       = 256 // per listener: every module on a site, with room
)

// LimitOptions bounds what one caller can make the server hold. With
// requireSig, a call carrying no signature header is refused before its
// message is read (it would be refused after, by HMACInterceptor, anyway).
func LimitOptions(requireSig bool) []grpc.ServerOption {
	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaxRecvMsgBytes),
		grpc.MaxConcurrentStreams(MaxConcurrentStreams),
	}
	if requireSig {
		opts = append(opts, grpc.InTapHandle(requireSignatureTap))
	}
	return opts
}

func requireSignatureTap(ctx context.Context, _ *tap.Info) (context.Context, error) {
	if md, ok := metadata.FromIncomingContext(ctx); ok && len(md.Get(hmacHeaderKey)) > 0 {
		return ctx, nil
	}
	return ctx, status.Error(codes.Unauthenticated, "missing "+hmacHeaderKey)
}

// LimitListener caps how many connections the gRPC listener holds open.
func LimitListener(l net.Listener) net.Listener {
	return netutil.LimitListener(l, MaxConnections)
}
