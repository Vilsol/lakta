package grpcserver

import (
	"context"
	"time"

	"google.golang.org/grpc"
)

// deadlineInterceptors gives unary calls without a client deadline a default
// one and caps client deadlines. Streams are left alone: they are long-lived
// by design and bounded by the client.
func deadlineInterceptors(c *Config) Interceptors {
	defaultDeadline, maxDeadline := c.DefaultDeadline, c.MaxDeadline

	return Interceptors{
		Unary: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			ctx, cancel := applyDeadline(ctx, defaultDeadline, maxDeadline)
			defer cancel()

			return handler(ctx, req)
		},
	}
}

func applyDeadline(ctx context.Context, defaultDeadline, maxDeadline time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		if maxDeadline > 0 && time.Until(deadline) > maxDeadline {
			return context.WithTimeout(ctx, maxDeadline)
		}
		return ctx, func() {}
	}
	if defaultDeadline > 0 {
		return context.WithTimeout(ctx, defaultDeadline)
	}
	return ctx, func() {}
}
