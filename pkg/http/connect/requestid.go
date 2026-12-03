package connect

import (
	"context"
	stderrors "errors"

	"connectrpc.com/connect"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/google/uuid"
	"github.com/oklog/ulid/v2"
)

// RequestIDHeader carries the request ID in requests and responses.
const RequestIDHeader = "X-Request-Id"

// requestIDInterceptor accepts an inbound X-Request-Id only when it is a UUID
// or ULID (anything else could smuggle log-injection payloads), otherwise
// generates a ULID. The ID goes into ctx (read it with lakta.RequestID), the
// ctx logger and the response.
type requestIDInterceptor struct{}

func (requestIDInterceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		id := resolveRequestID(req.Header().Get(RequestIDHeader))
		resp, err := next(lakta.WithRequestID(ctx, id), req)
		if resp != nil {
			resp.Header().Set(RequestIDHeader, id)
		}
		// AsType, not As: the target As is given is allocated on every call,
		// whether or not it failed.
		if cerr, ok := stderrors.AsType[*connect.Error](err); ok {
			cerr.Meta().Set(RequestIDHeader, id)
		}
		return resp, err
	}
}

func (requestIDInterceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (requestIDInterceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		id := resolveRequestID(conn.RequestHeader().Get(RequestIDHeader))
		conn.ResponseHeader().Set(RequestIDHeader, id)
		return next(lakta.WithRequestID(ctx, id), conn)
	}
}

func resolveRequestID(inbound string) string {
	if validRequestID(inbound) {
		return inbound
	}
	return ulid.Make().String()
}

func validRequestID(s string) bool {
	if len(s) == 36 { //nolint:mnd // canonical UUID text length
		_, err := uuid.Parse(s)
		return err == nil
	}
	_, err := ulid.ParseStrict(s)
	return err == nil
}
