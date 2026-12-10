package authgrpc

import (
	"context"
	"sync/atomic"

	"github.com/Vilsol/lakta/pkg/auth/authz"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"google.golang.org/grpc"
)

const withAuthorizer = "authgrpc.WithAuthorizer"

// WithAuthorizer makes v decide who may call what on the server. v is an
// authz.Authorizer, such as an authz.Rules table, or a constructor returning
// one whose parameters are resolved from DI at Init; it is built once.
//
//	grpcserver.NewModule(
//		grpcserver.WithService(&notesv1.NoteService_ServiceDesc, NewNoteServer),
//		authgrpc.WithAuthorizer(authz.Rules{
//			"/notes.v1.NoteService/Get":    authz.AnyScope("notes:read"),
//			"/notes.v1.NoteService/Delete": authz.Role("admin"),
//			"/notes.v1.NoteService/Ping":   authz.Public(),
//		}),
//	)
//
// It appends New(opts...) to SlotAuth, with WithPublic set first from the
// authorizer's IsPublic when it is an authz.PublicProcedures, so opts can
// override it. It appends to SlotAuthz an entry that asks the authorizer
// before every unary and streaming call. What those slots already hold stays
// and runs first. When the authorizer is an authz.Coverage, Init fails unless
// it covers every procedure the server serves; the module's own health
// service bypasses both slots and is not asked about. When it is a
// MountedAuthorizer, Init hands it the same services, descriptors included,
// before asking for coverage, and fails on its error.
//
// A nil v adds nothing; combine with grpcserver.WithRequiredSlots so a
// missing authorizer fails Init. A constructor that
// returns nil fails Init, as does replacing the authz slot afterwards:
// authentication without the authorization that was asked for is never
// what was meant.
func WithAuthorizer(v any, opts ...Option) grpcserver.Option {
	// Panics on a v of the wrong shape here, at the call site.
	source := lakta.ConstructorFor[authz.Authorizer](withAuthorizer, v)
	if len(source.Provides()) == 0 {
		return func(*grpcserver.Config) {}
	}

	return func(c *grpcserver.Config) {
		// One per server: the authz entry builds it at Init, the public check
		// and the coverage hook read it afterwards.
		built := new(authz.Authorizer)

		public := WithPublic(func(procedure string) bool {
			p, ok := (*built).(authz.PublicProcedures)
			return ok && p.IsPublic(procedure)
		})

		grpcserver.WithSlot(grpcserver.SlotAuth, New(append([]Option{public}, opts...)...))(c)
		c.Slots.Append(grpcserver.SlotAuthz, lakta.MapConstructor(source, func(a authz.Authorizer) (Interceptors, error) {
			*built = a
			return Interceptors{Unary: AuthzUnaryServerInterceptor(a), Stream: AuthzStreamServerInterceptor(a)}, nil
		}))
		grpcserver.WithMountedHook(func(ctx context.Context, services []grpcserver.MountedService) error {
			// Authentication is in place by now; running on without the
			// authorization that was asked for would be the worst outcome.
			if *built == nil {
				return oops.Errorf("%s: no authorizer was built: its constructor returned nil, or the authz slot was replaced after it", withAuthorizer)
			}

			var guarded []grpcserver.MountedService
			for _, service := range services {
				if !service.Exempt {
					guarded = append(guarded, service)
				}
			}

			if mounted, ok := (*built).(MountedAuthorizer); ok {
				if err := mounted.MountedGRPC(ctx, guarded); err != nil {
					return err //nolint:wrapcheck // the authorizer's own words; the module says which hook failed
				}
			}

			coverage, ok := (*built).(authz.Coverage)
			if !ok {
				return nil
			}

			var procedures []string
			for _, service := range guarded {
				procedures = append(procedures, service.Procedures()...)
			}

			return oops.Wrapf(coverage.Covers(ctx, procedures), "the authorizer does not cover the grpc server")
		})(c)
	}
}

// MountedAuthorizer is implemented by an authz.Authorizer that needs more than
// the procedure names authz.Coverage gets, such as the service descriptors.
// WithAuthorizer calls MountedGRPC once at Init, before Covers, with the
// services whose calls pass the slots (not MountedService.Exempt), and an
// error fails Init. authconnect.MountedAuthorizer has MountedConnect, so one
// authorizer can serve both servers.
type MountedAuthorizer interface {
	MountedGRPC(ctx context.Context, services []grpcserver.MountedService) error
}

// AuthzUnaryServerInterceptor asks a whether the caller may make the call
// before the handler runs, and returns its refusal unchanged. The procedure
// it asks about is the full RPC method, "/pkg.Service/Method".
//
// When a is an authz.ContextAuthorizer and Authorize allowed the call, it
// calls AuthorizeContext, which may still refuse, and runs the handler with
// the context that returns. When a is an authz.MessageAuthorizer it then calls
// AuthorizeMessage with the request.
//
// It is the plain form of what WithAuthorizer puts in SlotAuthz, for a
// grpc.Server built by hand. It belongs inside UnaryServerInterceptor, which
// sets the caller the authorizer reads, and like it needs
// errgrpc.UnaryServerInterceptor outside to render the refusal.
func AuthzUnaryServerInterceptor(a authz.Authorizer) grpc.UnaryServerInterceptor {
	az := newAuthorization(a)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := az.authorize(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		if az.message != nil {
			if err := az.message.AuthorizeMessage(ctx, info.FullMethod, req); err != nil {
				return nil, err //nolint:wrapcheck // the authorizer returns a renderable AppError; must pass through unwrapped
			}
		}
		return handler(ctx, req)
	}
}

// AuthzStreamServerInterceptor is AuthzUnaryServerInterceptor for streaming
// RPCs: it asks once, before the handler runs. An authz.MessageAuthorizer is
// asked about every message the handler receives. Its refusal is that
// RecvMsg's error and every later one's, and the call's whatever the handler
// returns.
func AuthzStreamServerInterceptor(a authz.Authorizer) grpc.StreamServerInterceptor {
	az := newAuthorization(a)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := az.authorize(ss.Context(), info.FullMethod)
		if err != nil {
			return err
		}
		if az.contextual == nil && az.message == nil {
			return handler(srv, ss)
		}

		authorized := &authorizedStream{ServerStream: ss, ctx: ctx, procedure: info.FullMethod, message: az.message}
		err = handler(srv, authorized)
		if refusal := authorized.refusal.Load(); refusal != nil {
			return *refusal
		}
		return err
	}
}

// authorization is an authorizer with its optional interfaces looked up once.
type authorization struct {
	authorizer authz.Authorizer
	// Nil unless the authorizer implements them.
	contextual authz.ContextAuthorizer
	message    authz.MessageAuthorizer
}

func newAuthorization(a authz.Authorizer) authorization {
	az := authorization{authorizer: a}
	az.contextual, _ = a.(authz.ContextAuthorizer)
	az.message, _ = a.(authz.MessageAuthorizer)

	return az
}

// authorize returns the context the rest of the call runs with.
func (az authorization) authorize(ctx context.Context, procedure string) (context.Context, error) {
	if err := az.authorizer.Authorize(ctx, procedure); err != nil {
		return ctx, err //nolint:wrapcheck // the authorizer returns a renderable AppError; must pass through unwrapped
	}
	if az.contextual == nil {
		return ctx, nil
	}

	authorized, err := az.contextual.AuthorizeContext(ctx, procedure)
	if err != nil {
		return ctx, err //nolint:wrapcheck // the authorizer returns a renderable AppError; must pass through unwrapped
	}
	if authorized == nil {
		return ctx, nil
	}

	return authorized, nil
}

// authorizedStream carries the authorized context and checks every received
// message.
type authorizedStream struct {
	grpc.ServerStream

	ctx       context.Context //nolint:containedctx // a ServerStream carries its call's context
	procedure string
	message   authz.MessageAuthorizer
	// refusal is the first message check that failed. Atomic: the handler may
	// still be receiving on another goroutine when it has returned.
	refusal atomic.Pointer[error]
}

func (s *authorizedStream) Context() context.Context { return s.ctx }

func (s *authorizedStream) RecvMsg(m any) error {
	if refusal := s.refusal.Load(); refusal != nil {
		return *refusal
	}
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return err //nolint:wrapcheck // io.EOF must reach the handler unwrapped
	}
	if s.message == nil {
		return nil
	}
	if err := s.message.AuthorizeMessage(s.ctx, s.procedure, m); err != nil {
		// A copy: taking err's address would allocate on every receive.
		refusal := err
		s.refusal.Store(&refusal)

		return err //nolint:wrapcheck // the authorizer returns a renderable AppError; must pass through unwrapped
	}

	return nil
}
