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
// every RPC of every service mounted with WithService. What the slots already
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
// It is the plain form of WithAuthorizer, for one handler's own options.
func AuthzInterceptor(a authz.Authorizer) connect.Interceptor { //nolint:ireturn // connect.Interceptor is the library's composition unit
	return authzInterceptor{authorizer: a}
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

	coverage, ok := a.built.(authz.Coverage)
	if !ok {
		return nil
	}

	var procedures []string
	for _, service := range services {
		if !service.Chained {
			continue
		}
		methods := service.Descriptor.Methods()
		for i := range methods.Len() {
			procedures = append(procedures, "/"+string(service.Descriptor.FullName())+"/"+string(methods.Get(i).Name()))
		}
	}

	return coverage.Covers(ctx, procedures) //nolint:wrapcheck // names the procedures; the module says which hook failed
}

type authzInterceptor struct {
	authorizer authz.Authorizer
}

func (i authzInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if err := i.authorizer.Authorize(ctx, req.Spec().Procedure); err != nil {
			return nil, err //nolint:wrapcheck // the error boundary renders it
		}
		return next(ctx, req)
	}
}

func (authzInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i authzInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		if err := i.authorizer.Authorize(ctx, conn.Spec().Procedure); err != nil {
			return err //nolint:wrapcheck // the error boundary renders it
		}
		return next(ctx, conn)
	}
}
