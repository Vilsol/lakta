package connectclient

import (
	"context"
	stderrors "errors"
	"io"
	"net/http"
	"time"

	"connectrpc.com/connect"
)

// clientOnly is embedded by the built-ins: none of them is ever given a handler.
type clientOnly struct{}

func (clientOnly) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return next
}

// headerInterceptor sets one request header from the call's context on unary
// and streaming calls; an empty value sets nothing.
type headerInterceptor struct {
	clientOnly

	name  string
	value func(ctx context.Context) string
}

func (h headerInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		if v := h.value(ctx); v != "" {
			req.Header().Set(h.name, v)
		}
		return next(ctx, req)
	}
}

func (h headerInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		conn := next(ctx, spec)
		if v := h.value(ctx); v != "" {
			conn.RequestHeader().Set(h.name, v)
		}
		return conn
	}
}

// errorMappingInterceptor maps downstream errors on unary and streaming calls.
type errorMappingInterceptor struct{ clientOnly }

func (errorMappingInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		resp, err := next(ctx, req)
		if err != nil {
			return nil, mapError(ctx, err)
		}
		return resp, nil
	}
}

func (errorMappingInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		// The caller's context, not the conn's: slots further in may have put
		// their own deadline on the latter.
		return &mappedConn{StreamingClientConn: next(ctx, spec), mapErr: func(err error) error { return mapStreamError(ctx, err) }}
	}
}

type mappedConn struct {
	connect.StreamingClientConn

	mapErr func(error) error
}

func (m *mappedConn) Send(msg any) error { return m.mapErr(m.StreamingClientConn.Send(msg)) }

func (m *mappedConn) Receive(msg any) error { return m.mapErr(m.StreamingClientConn.Receive(msg)) }

func (m *mappedConn) CloseResponse() error { return m.mapErr(m.StreamingClientConn.CloseResponse()) }

// mapStreamError keeps io.EOF intact: it is how streams signal their end.
func mapStreamError(ctx context.Context, err error) error {
	if err == nil || stderrors.Is(err, io.EOF) {
		return err
	}
	return mapError(ctx, err)
}

// deadlineInterceptor caps a call at maxDeadline: it runs under the shorter of
// the caller's deadline and the cap.
type deadlineInterceptor struct {
	clientOnly

	maxDeadline time.Duration
}

func (d deadlineInterceptor) capped(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= d.maxDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d.maxDeadline)
}

func (d deadlineInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		ctx, cancel := d.capped(ctx)
		defer cancel()

		return next(ctx, req)
	}
}

func (d deadlineInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		ctx, cancel := d.capped(ctx)
		return &deadlineConn{StreamingClientConn: next(ctx, spec), cancel: cancel}
	}
}

// deadlineConn releases the capped deadline once the stream is closed.
type deadlineConn struct {
	connect.StreamingClientConn

	cancel context.CancelFunc
}

func (d *deadlineConn) CloseResponse() error {
	defer d.cancel()
	return d.StreamingClientConn.CloseResponse() //nolint:wrapcheck // the conn's own error, mapped by the slot outside
}

// credentialsInterceptor attaches the bearer token the call chose with AsUser,
// AsService or WithToken; a call that chose none fails without dialing.
type credentialsInterceptor struct {
	clientOnly

	c *Client
}

const authorizationHeader = "Authorization"

func (a credentialsInterceptor) authorization(ctx context.Context) (string, error) {
	token, err := a.c.bearer(ctx)
	if err != nil {
		return "", err
	}
	return "Bearer " + token, nil
}

func (a credentialsInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		authorization, err := a.authorization(ctx)
		if err != nil {
			return nil, err
		}
		req.Header().Set(authorizationHeader, authorization)

		return next(ctx, req)
	}
}

func (a credentialsInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return func(ctx context.Context, spec connect.Spec) connect.StreamingClientConn {
		authorization, err := a.authorization(ctx)
		if err != nil {
			return &failedConn{spec: spec, err: err}
		}

		conn := next(ctx, spec)
		conn.RequestHeader().Set(authorizationHeader, authorization)

		return conn
	}
}

// failedConn fails every call without dialing, so a stream without
// credentials never reaches the downstream.
type failedConn struct {
	spec connect.Spec
	err  error
}

func (f *failedConn) Spec() connect.Spec           { return f.spec }
func (f *failedConn) Peer() connect.Peer           { return connect.Peer{} }
func (f *failedConn) Send(any) error               { return f.err }
func (f *failedConn) RequestHeader() http.Header   { return http.Header{} }
func (f *failedConn) CloseRequest() error          { return nil }
func (f *failedConn) Receive(any) error            { return f.err }
func (f *failedConn) ResponseHeader() http.Header  { return http.Header{} }
func (f *failedConn) ResponseTrailer() http.Header { return http.Header{} }
func (f *failedConn) CloseResponse() error         { return nil }
