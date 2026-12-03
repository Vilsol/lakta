package lakta

import (
	"context"
	"log/slog"

	"github.com/Vilsol/slox"
)

type requestIDKey struct{}

// RequestID returns the ID of the request being served, or "" outside one.
// Every server transport sets it the same way, so code shared between
// transports reads it from here.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// WithRequestID records id as the current request's ID and adds it to the
// context logger as request_id. Transports call it from their request-ID slot.
func WithRequestID(ctx context.Context, id string) context.Context {
	ctx = context.WithValue(ctx, requestIDKey{}, id)

	// Not slox.With: its variadic any boxes the attribute for slog to unbox
	// again, on every request.
	logger := slog.New(slox.From(ctx).Handler().WithAttrs([]slog.Attr{slog.String("request_id", id)}))

	return slox.Into(ctx, logger)
}
