package authconnect

import (
	"context"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

// WithAuthorizer puts an authorizer on the server. v is an authz.Authorizer,
// such as authz.Rules, or a constructor returning one whose parameters are
// resolved from DI at Init; it is built once.
//
// It appends New(opts...) to SlotAuth, appends AuthzInterceptor to SlotAuthz
// and, when the authorizer is an authz.Coverage, fails Init unless it covers
// every RPC of every service mounted with WithService. When it is a
// MountedAuthorizer, Init hands it those services, descriptors included,
// before asking for coverage, and fails on its error. What the slots already
// hold stays and runs first. When the authorizer is an authz.PublicProcedures,
// those procedures accept calls without a token; a WithPublic in opts
// overrides it.
//
// A nil v adds nothing; combine with connectmod.WithRequiredSlots so a missing
// authorizer fails Init. A constructor that
// returns nil fails Init, as does replacing the authz slot afterwards:
// authentication without the authorization that was asked for is never
// what was meant.
func WithAuthorizer(v any, opts ...Option) connectmod.Option {
	source := lakta.ConstructorFor[authz.Authorizer]("authconnect.WithAuthorizer", v)
	if len(source.Provides()) == 0 {
		return func(*connectmod.Config) {}
	}

	return func(c *connectmod.Config) {
		a := &authorizer{}

		connectmod.WithSlot(connectmod.SlotAuth, New(append([]Option{WithPublic(a.isPublic)}, opts...)...))(c)
		c.Slots.Append(connectmod.SlotAuthz, lakta.MapConstructor(source, func(built authz.Authorizer) (connect.Interceptor, error) {
			a.built = built
			return AuthzInterceptor(built), nil
		}))
		connectmod.WithMountedHook(a.covers)(c)
	}
}

// AuthzInterceptor calls a.Authorize with the procedure ("/pkg.Service/Method")
// of unary and streaming calls before the handler and returns its error
// unchanged. It reads the caller Interceptor stashed, so it goes inside it.
//
// When a is an authz.ContextAuthorizer it calls AuthorizeContext instead and
// runs the handler with the context that returns. When a is an
// authz.MessageAuthorizer it also calls AuthorizeMessage with the request of a
// unary call before the handler, and with every message a streaming handler
// receives; its error is the call's (on a stream, Receive's).
//
// It is the plain form of WithAuthorizer, for one handler's own options.
func AuthzInterceptor(a authz.Authorizer) connect.Interceptor { //nolint:ireturn // connect.Interceptor is the library's composition unit
	i := authzInterceptor{authorize: func(ctx context.Context, procedure string) (context.Context, error) {
		return ctx, a.Authorize(ctx, procedure)
	}}
	if c, ok := a.(authz.ContextAuthorizer); ok {
		i.authorize = c.AuthorizeContext
	}
	i.message, _ = a.(authz.MessageAuthorizer)

	return i
}

// MountedAuthorizer is implemented by an authz.Authorizer that needs more than
// the procedure names authz.Coverage gets, such as rules read from method
// options. WithAuthorizer calls Mounted once at Init, before Covers, with the
// services whose RPCs run the slots (MountedService.Chained), and an error
// fails Init. It has the signature of a connectmod.MountedHook.
type MountedAuthorizer interface {
	Mounted(ctx context.Context, services []connectmod.MountedService) error
}

// authorizer is the one instance the auth slot, the authz slot and the mounted
// hook of a WithAuthorizer share. The authz slot's constructor builds it; the
// other two read it later, per request and at the end of Init.
type authorizer struct {
	built authz.Authorizer
}

func (a *authorizer) isPublic(procedure string) bool {
	p, ok := a.built.(authz.PublicProcedures)
	return ok && p.IsPublic(procedure)
}

// covers lists the RPCs that run the slots: a service mounted with WithHandler
// or WithUnprotectedHandler never reaches the authorizer, so it needs no rule.
func (a *authorizer) covers(ctx context.Context, services []connectmod.MountedService) error {
	// Authentication is in place by now; running on without the
	// authorization that was asked for would be the worst outcome.
	if a.built == nil {
		return oops.Errorf("%s: no authorizer was built: its constructor returned nil, or the authz slot was replaced after it", "authconnect.WithAuthorizer")
	}

	var chained []connectmod.MountedService
	for _, service := range services {
		if service.Chained {
			chained = append(chained, service)
		}
	}

	if mounted, ok := a.built.(MountedAuthorizer); ok {
		if err := mounted.Mounted(ctx, chained); err != nil {
			return err //nolint:wrapcheck // the authorizer's own words; the module says which hook failed
		}
	}

	coverage, ok := a.built.(authz.Coverage)
	if !ok {
		return nil
	}

	var procedures []string
	for _, service := range chained {
		methods := service.Descriptor.Methods()
		for i := range methods.Len() {
			procedures = append(procedures, "/"+string(service.Descriptor.FullName())+"/"+string(methods.Get(i).Name()))
		}
	}

	return coverage.Covers(ctx, procedures) //nolint:wrapcheck // names the procedures; the module says which hook failed
}

type authzInterceptor struct {
	authorize func(ctx context.Context, procedure string) (context.Context, error)
	// message is nil unless the authorizer is an authz.MessageAuthorizer.
	message authz.MessageAuthorizer
}

func (i authzInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		procedure := req.Spec().Procedure
		ctx, err := i.authorize(ctx, procedure)
		if err != nil {
			return nil, err
		}
		if i.message != nil {
			if err := i.message.AuthorizeMessage(ctx, procedure, req.Any()); err != nil {
				return nil, err //nolint:wrapcheck // the error boundary renders it
			}
		}
		return next(ctx, req)
	}
}

func (authzInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i authzInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		procedure := conn.Spec().Procedure
		ctx, err := i.authorize(ctx, procedure)
		if err != nil {
			return err
		}
		if i.message != nil {
			conn = &messageConn{StreamingHandlerConn: conn, ctx: ctx, procedure: procedure, message: i.message}
		}
		return next(ctx, conn)
	}
}

// messageConn asks the authorizer about every message the handler receives.
type messageConn struct {
	connect.StreamingHandlerConn

	ctx       context.Context //nolint:containedctx // the call's authorized context, for the per-message checks
	procedure string
	message   authz.MessageAuthorizer
}

func (c *messageConn) Receive(msg any) error {
	if err := c.StreamingHandlerConn.Receive(msg); err != nil {
		return err //nolint:wrapcheck // io.EOF must reach the handler unwrapped
	}
	return c.message.AuthorizeMessage(c.ctx, c.procedure, msg) //nolint:wrapcheck // the error boundary renders it
}
