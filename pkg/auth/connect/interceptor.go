// Package authconnect verifies bearer JWTs on Connect calls. New returns a
// constructor for the connect module's SlotAuth:
//
//	connect.WithSlot(connect.SlotAuth, authconnect.New(authconnect.WithPublic(isPublic)))
//
// or, with an authz.Authorizer that fills the authz slot too, WithAuthorizer.
// An authorizer that also implements authz.ContextAuthorizer sets the
// handler's context, an authz.MessageAuthorizer sees the request messages, and
// a MountedAuthorizer gets the mounted services with their descriptors at Init.
// Interceptor and AuthzInterceptor are the same checks as plain
// connect.Interceptors, for a handler that is not mounted on a lakta module.
//
// A missing token passes only for public procedures; an invalid token is
// always rejected. Rejections are opaque UNAUTHENTICATED errors and emit a
// security event with the internal reason. Streams are cancelled when the
// token expires.
package authconnect

import (
	"context"
	"net/http"
	"strings"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/auth/verifier"
	"github.com/Vilsol/lakta/pkg/security"
)

type options struct {
	public   func(procedure string) bool
	registry *verifier.Registry
}

// Option configures the interceptor.
type Option func(*options)

// WithPublic lets calls without a token through for the procedures fn accepts.
// procedure is the full RPC procedure, "/pkg.Service/Method".
func WithPublic(fn func(procedure string) bool) Option {
	return func(o *options) { o.public = fn }
}

// WithRegistry uses r instead of the *verifier.Registry from DI. It is for
// New: Interceptor is given its registry directly.
func WithRegistry(r *verifier.Registry) Option {
	return func(o *options) { o.registry = r }
}

// New returns a constructor for connect.WithSlot of the interceptor
// Interceptor builds. Its *verifier.Registry parameter makes the connect
// module depend on the verifier, wherever the two are listed; with
// WithRegistry the constructor takes no parameters.
func New(opts ...Option) any {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.registry != nil {
		return func() connect.Interceptor { return Interceptor(o.registry, opts...) }
	}

	return func(reg *verifier.Registry) connect.Interceptor { return Interceptor(reg, opts...) }
}

// Interceptor verifies the bearer token of unary and streaming calls against
// reg and stashes the *verifier.Principal in the handler's context. It takes
// the options New takes.
//
// It is the plain form of New, for one handler's own options. The connect
// module's error boundary renders the AppError it returns; a handler mounted
// elsewhere needs the module's NewErrorBoundary outside this interceptor for
// that.
func Interceptor(reg *verifier.Registry, opts ...Option) connect.Interceptor { //nolint:ireturn // connect.Interceptor is the library's composition unit
	o := options{public: func(string) bool { return false }}
	for _, opt := range opts {
		opt(&o)
	}

	return &interceptor{registry: reg, public: o.public}
}

// RawToken returns the verified bearer token of the current call.
func RawToken(ctx context.Context) (verifier.RawToken, bool) {
	p, ok := verifier.PrincipalFrom(ctx)
	if !ok {
		return "", false
	}
	return p.Raw, true
}

// Session returns the verified token's sid claim, or "".
func Session(ctx context.Context) string {
	p, ok := verifier.PrincipalFrom(ctx)
	if !ok {
		return ""
	}
	return p.Session
}

type interceptor struct {
	registry *verifier.Registry
	public   func(string) bool
}

func (i *interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		ctx, _, err := i.authenticate(ctx, req.Spec().Procedure, req.Header())
		if err != nil {
			return nil, err
		}
		return next(ctx, req)
	}
}

func (i *interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i *interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		ctx, p, err := i.authenticate(ctx, conn.Spec().Procedure, conn.RequestHeader())
		if err != nil {
			return err
		}
		if p != nil && p.Token != nil {
			if exp, ok := p.Token.Expiration(); ok {
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, exp)
				defer cancel()
			}
		}
		return next(ctx, conn)
	}
}

func (i *interceptor) authenticate(ctx context.Context, procedure string, header http.Header) (context.Context, *verifier.Principal, error) {
	token, ok := bearer(header.Get("Authorization"))
	if !ok {
		if i.public(procedure) {
			return ctx, nil, nil
		}
		security.Emit(ctx, security.Event{Reason: string(verifier.ReasonMissing), Procedure: procedure})
		return ctx, nil, verifier.Reject(verifier.ReasonMissing, nil) //nolint:wrapcheck // the error boundary renders it
	}

	p, err := i.registry.Verify(ctx, token)
	if err != nil {
		if reason := verifier.ReasonOf(err); reason != verifier.ReasonKeysUnavailable {
			security.Emit(ctx, security.Event{Reason: string(reason), Procedure: procedure})
		}
		return ctx, nil, err //nolint:wrapcheck // opaque AppError for the error boundary
	}

	return verifier.ContextWithPrincipal(ctx, p), p, nil
}

func bearer(header string) (string, bool) {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}
