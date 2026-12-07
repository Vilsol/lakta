package grpcserver

import (
	"context"
	"log/slog"
	"time"

	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	"github.com/Vilsol/slox"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// accessLogInterceptors logs each finished call with its procedure, code and
// duration, in the fields and code names of the Connect transport so one log
// query covers both. It sits outside the error boundary, so it sees rendered
// codes.
//
// Calls to the module's own health service are not logged: probes arrive
// every few seconds and would bury the calls worth reading. Telemetry leaves
// them out too. A health service the application registers itself is logged
// like any other.
func accessLogInterceptors(c *Config) Interceptors {
	entry := Interceptors{
		Unary: func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			start := time.Now()
			resp, err := handler(ctx, req)
			logFinished(ctx, info.FullMethod, start, err)

			return resp, err
		},
		Stream: func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			start := time.Now()
			err := handler(srv, ss)
			logFinished(ss.Context(), info.FullMethod, start, err)

			return err
		},
	}

	if c.HealthCheck {
		return skipForHealth(entry)
	}

	return entry
}

func logFinished(ctx context.Context, procedure string, start time.Time, err error) {
	// InfoAttrs, not Info: attributes passed as ...any are each boxed, whether
	// or not the level is on.
	slox.InfoAttrs(ctx, "finished grpc call",
		slog.String("procedure", procedure),
		slog.String("code", errgrpc.CodeName(status.Code(err))),
		slog.Int64("duration_ms", time.Since(start).Milliseconds()))
}
