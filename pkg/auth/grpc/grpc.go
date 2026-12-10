// Package authgrpc verifies bearer JWTs on gRPC calls. New returns a
// constructor for the gRPC server module's SlotAuth, covering unary and
// streaming RPCs alike:
//
//	grpcserver.WithSlot(grpcserver.SlotAuth, authgrpc.New(authgrpc.WithPublic(isPublic)))
//
// UnaryServerInterceptor and StreamServerInterceptor are the same check for a
// plain grpc.Server, given the registry directly.
//
// A missing token passes only for public procedures; an invalid token is
// always rejected. Every failure is an AppError that the error boundary
// renders as an opaque Unauthenticated/PermissionDenied status.
//
// WithAuthorizer adds authorization on top: one authz.Authorizer, such as an
// authz.Rules table, decides who may call which procedure, and tells the
// check above which procedures are public. AuthzUnaryServerInterceptor and
// AuthzStreamServerInterceptor are its plain forms. An authorizer that also
// implements authz.ContextAuthorizer sets the handler's context, an
// authz.MessageAuthorizer sees the request messages, and a MountedAuthorizer
// gets the served services with their descriptors at Init.
package authgrpc

import (
	"context"

	"github.com/Vilsol/lakta/pkg/auth/verifier"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	middleware "github.com/grpc-ecosystem/go-grpc-middleware/v2"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/auth"
	"github.com/samber/oops"
	"google.golang.org/grpc"
)

const (
	// bearerScheme is the Authorization metadata scheme AuthFromMD strips.
	bearerScheme = "bearer"
	// unauthenticatedMessage matches the verifier's opaque 401 detail so every
	// authentication failure renders an identical status message.
	unauthenticatedMessage = "authentication required"
	// forbiddenMessage is the opaque 403 detail for every authorization failure.
	forbiddenMessage = "permission denied"
)

// Interceptors is the unary and stream halves of the check. It has the shape
// of grpcserver.Interceptors and converts to it.
type Interceptors = struct {
	Unary  grpc.UnaryServerInterceptor
	Stream grpc.StreamServerInterceptor
}

type options struct {
	public      func(procedure string) bool
	registry    *verifier.Registry
	registrySet bool
}

// Option configures the interceptors.
type Option func(*options)

// WithRegistry uses r instead of the *verifier.Registry from DI. It is for
// New: the plain interceptors are given their registry directly.
func WithRegistry(r *verifier.Registry) Option {
	return func(o *options) {
		o.registry = r
		o.registrySet = true
	}
}

// WithPublic lets calls without a token through for the procedures fn
// accepts. procedure is the full RPC method, "/pkg.Service/Method". A call
// that does carry a token is verified even there.
func WithPublic(fn func(procedure string) bool) Option {
	return func(o *options) { o.public = fn }
}

// New returns a constructor for grpcserver.WithSlot: UnaryServerInterceptor
// and StreamServerInterceptor as one slot entry. Its *verifier.Registry
// parameter makes the server module depend on the verifier, wherever the two
// are listed; with WithRegistry the constructor takes no parameters.
func New(opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	build := func(reg *verifier.Registry) (Interceptors, error) {
		if reg == nil {
			return Interceptors{}, oops.Errorf("auth: registry must not be nil")
		}

		return Interceptors{Unary: UnaryServerInterceptor(reg, opts...), Stream: StreamServerInterceptor(reg, opts...)}, nil
	}

	if o.registrySet {
		return func() (Interceptors, error) { return build(o.registry) }
	}

	return build
}

// UnaryServerInterceptor verifies the bearer token of unary calls against reg
// and stashes the *verifier.Principal in the handler's context. It takes the
// options New takes.
//
// It is the plain form of New, for a grpc.Server built by hand. The gRPC
// server module's error boundary renders the AppError it returns; a plain
// server needs errgrpc.UnaryServerInterceptor outside this one for that.
func UnaryServerInterceptor(reg *verifier.Registry, opts ...Option) grpc.UnaryServerInterceptor {
	authenticate := authenticator(reg, opts)

	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, err := authenticate(ctx, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// StreamServerInterceptor is UnaryServerInterceptor for streaming RPCs.
func StreamServerInterceptor(reg *verifier.Registry, opts ...Option) grpc.StreamServerInterceptor {
	authenticate := authenticator(reg, opts)

	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, err := authenticate(ss.Context(), info.FullMethod)
		if err != nil {
			return err
		}

		wrapped := middleware.WrapServerStream(ss)
		wrapped.WrappedContext = ctx

		return handler(srv, wrapped)
	}
}

func authenticator(reg *verifier.Registry, opts []Option) func(ctx context.Context, procedure string) (context.Context, error) {
	o := options{public: func(string) bool { return false }}
	for _, opt := range opts {
		opt(&o)
	}

	return func(ctx context.Context, procedure string) (context.Context, error) {
		token, err := auth.AuthFromMD(ctx, bearerScheme)
		if err != nil {
			if o.public(procedure) {
				return ctx, nil
			}
			return ctx, verifier.Reject(verifier.ReasonMissing, nil)
		}

		p, err := reg.Verify(ctx, token)
		if err != nil {
			return ctx, err //nolint:wrapcheck // verifier returns a renderable AppError; must pass through unwrapped
		}

		return verifier.ContextWithPrincipal(ctx, p), nil
	}
}

// RequireScope is an in-handler guard: PermissionDenied when the ctx Principal
// lacks scope, Unauthenticated when there is no Principal.
func RequireScope(ctx context.Context, scope string) error {
	p, ok := verifier.PrincipalFrom(ctx)
	if !ok {
		return apperrors.Unauthenticated(unauthenticatedMessage)
	}
	if !p.HasScope(scope) {
		return apperrors.PermissionDenied(forbiddenMessage)
	}
	return nil
}

// RequireRole is the role equivalent of RequireScope.
func RequireRole(ctx context.Context, role string) error {
	p, ok := verifier.PrincipalFrom(ctx)
	if !ok {
		return apperrors.Unauthenticated(unauthenticatedMessage)
	}
	if !p.HasRole(role) {
		return apperrors.PermissionDenied(forbiddenMessage)
	}
	return nil
}

// mTLS Subject-from-SAN interceptor: a future addition that derives
// Principal.Subject from the verified client certificate's SAN. Not built this
// phase -- documented only.
