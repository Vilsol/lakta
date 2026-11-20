package lakta

import "context"

type joinedContext struct {
	context.Context //nolint:containedctx // the request context, extended with base's values

	base context.Context //nolint:containedctx
}

func (c joinedContext) Value(key any) any {
	if v := c.Context.Value(key); v != nil {
		return v
	}
	return c.base.Value(key)
}

// JoinContext returns request extended with base: request keeps its own values,
// deadline and cancellation, gains base's values where it has none (injector,
// logger), and is also cancelled when base is. Transports use it to hand
// handlers the real request context instead of replacing it with the runtime
// one. The returned function releases resources; call it when the request ends.
func JoinContext(base, request context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(joinedContext{Context: request, base: base})
	stop := context.AfterFunc(base, cancel)

	return ctx, func() {
		stop()
		cancel()
	}
}
