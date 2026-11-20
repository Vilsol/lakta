package errgrpc_test

import (
	"context"
	stderrors "errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	errpkg "github.com/Vilsol/lakta/pkg/errors"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var errDriverNoRows = stderrors.New("driver: no rows")

func noRowsMappers() *errpkg.Mappers {
	return errpkg.NewMappers(func(err error) (*errpkg.AppError, bool) {
		if stderrors.Is(err, errDriverNoRows) {
			return errpkg.NotFound("no such row"), true
		}
		return nil, false
	})
}

func renderUnary(t *testing.T, handlerErr error, opts ...errgrpc.Option) error {
	t.Helper()
	interceptor := errgrpc.UnaryServerInterceptor(opts...)
	_, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{},
		func(_ context.Context, _ any) (any, error) { return nil, handlerErr })
	return err
}

func invokeUnary(t *testing.T, handlerErr error, opts ...errgrpc.Option) *status.Status {
	t.Helper()
	st, ok := status.FromError(renderUnary(t, handlerErr, opts...))
	testza.AssertTrue(t, ok)
	return st
}

func findErrorInfo(st *status.Status) *errdetails.ErrorInfo {
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok {
			return info
		}
	}
	return nil
}

func findBadRequest(st *status.Status) *errdetails.BadRequest {
	for _, d := range st.Details() {
		if br, ok := d.(*errdetails.BadRequest); ok {
			return br
		}
	}
	return nil
}

type contextStream struct {
	grpc.ServerStream
}

func (contextStream) Context() context.Context { return context.Background() }

func TestUnaryInterceptorPassesThroughNil(t *testing.T) {
	t.Parallel()
	interceptor := errgrpc.UnaryServerInterceptor()
	resp, err := interceptor(context.Background(), "req", &grpc.UnaryServerInfo{},
		func(_ context.Context, _ any) (any, error) { return "ok", nil })
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, "ok", resp)
}

func TestUnaryInterceptorRendersAppError(t *testing.T) {
	t.Parallel()
	st := invokeUnary(t, errpkg.NotFound("gone").WithMeta("resource", "user"))

	testza.AssertEqual(t, codes.NotFound, st.Code())
	testza.AssertEqual(t, "gone", st.Message())

	info := findErrorInfo(st)
	testza.AssertNotNil(t, info)
	testza.AssertEqual(t, "NOT_FOUND", info.GetReason())
	testza.AssertEqual(t, "user", info.GetMetadata()["resource"])

	testza.AssertNil(t, findBadRequest(st))
}

func TestUnaryInterceptorRendersBadRequest(t *testing.T) {
	t.Parallel()
	st := invokeUnary(t, errpkg.Validation("invalid").
		WithField("user.email", "required").
		WithField("user.age", "min"))

	testza.AssertEqual(t, codes.InvalidArgument, st.Code())

	br := findBadRequest(st)
	testza.AssertNotNil(t, br)
	testza.AssertEqual(t, 2, len(br.GetFieldViolations()))
	testza.AssertEqual(t, "user.email", br.GetFieldViolations()[0].GetField())
	testza.AssertEqual(t, "required", br.GetFieldViolations()[0].GetDescription())
}

func TestUnaryInterceptorPlainErrorIsInternal(t *testing.T) {
	t.Parallel()
	st := invokeUnary(t, stderrors.New("boom secret"))

	testza.AssertEqual(t, codes.Internal, st.Code())
	testza.AssertEqual(t, "internal error", st.Message())
	testza.AssertNotContains(t, st.Message(), "boom secret")

	info := findErrorInfo(st)
	testza.AssertNotNil(t, info)
	testza.AssertEqual(t, "INTERNAL", info.GetReason())
}

func TestUnaryInterceptorReturnsStatusErrorUnchanged(t *testing.T) {
	t.Parallel()

	for _, native := range []error{
		status.Error(codes.NotFound, "no such user"),
		status.Error(codes.ResourceExhausted, "rate limit exceeded"),
		status.Error(codes.Unavailable, "overloaded"),
	} {
		testza.AssertEqual(t, native, renderUnary(t, native))
	}
}

func TestUnaryInterceptorKeepsStatusDetails(t *testing.T) {
	t.Parallel()

	withDetails, err := status.New(codes.FailedPrecondition, "locked").WithDetails(&errdetails.ErrorInfo{Reason: "LOCKED"})
	testza.AssertNoError(t, err)

	st := invokeUnary(t, withDetails.Err())
	testza.AssertEqual(t, codes.FailedPrecondition, st.Code())
	testza.AssertEqual(t, "locked", st.Message())
	testza.AssertEqual(t, "LOCKED", findErrorInfo(st).GetReason())
}

func TestUnaryInterceptorOopsWrappedStatusIsInternal(t *testing.T) {
	t.Parallel()

	downstream := status.Error(codes.PermissionDenied, "downstream says no")
	st := invokeUnary(t, oops.Wrapf(downstream, "failed to call downstream"))

	testza.AssertEqual(t, codes.Internal, st.Code())
	testza.AssertEqual(t, "internal error", st.Message())
}

func TestUnaryInterceptorContextErrors(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, codes.DeadlineExceeded, invokeUnary(t, context.DeadlineExceeded).Code())
	testza.AssertEqual(t, codes.DeadlineExceeded, invokeUnary(t, oops.Wrapf(context.DeadlineExceeded, "query")).Code())
	testza.AssertEqual(t, codes.Canceled, invokeUnary(t, context.Canceled).Code())
}

func TestUnaryInterceptorUsesMappers(t *testing.T) {
	t.Parallel()

	foreign := oops.Wrapf(errDriverNoRows, "failed to load user")

	testza.AssertEqual(t, codes.Internal, invokeUnary(t, foreign).Code())

	st := invokeUnary(t, foreign, errgrpc.WithMappers(noRowsMappers()))
	testza.AssertEqual(t, codes.NotFound, st.Code())
	testza.AssertEqual(t, "no such row", st.Message())
}

func TestStreamInterceptorRendersAppError(t *testing.T) {
	t.Parallel()
	interceptor := errgrpc.StreamServerInterceptor()
	err := interceptor(nil, contextStream{}, &grpc.StreamServerInfo{},
		func(_ any, _ grpc.ServerStream) error { return errpkg.PermissionDenied("nope") })
	st, ok := status.FromError(err)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, codes.PermissionDenied, st.Code())

	info := findErrorInfo(st)
	testza.AssertNotNil(t, info)
	testza.AssertEqual(t, "PERMISSION_DENIED", info.GetReason())
}

func TestStreamInterceptorReturnsStatusErrorUnchanged(t *testing.T) {
	t.Parallel()

	native := status.Error(codes.ResourceExhausted, "rate limit exceeded")
	err := errgrpc.StreamServerInterceptor()(nil, contextStream{}, &grpc.StreamServerInfo{},
		func(_ any, _ grpc.ServerStream) error { return native }) //nolint:wrapcheck // raw gRPC status is the test fixture
	testza.AssertEqual(t, native, err)
}

// build calls New's constructor against a container holding mappers, if any.
func build(t *testing.T, mappers *errpkg.Mappers) errgrpc.Interceptors {
	t.Helper()

	ctx := lakta.NewContext(t.Context())
	if mappers != nil {
		lakta.ProvideValue(ctx, mappers)
	}

	values, err := lakta.ConstructorFor[errgrpc.Interceptors]("test", errgrpc.New()).Call(ctx)
	testza.AssertNoError(t, err)

	pair, ok := lakta.As[errgrpc.Interceptors](values[0])
	testza.AssertTrue(t, ok)

	return pair
}

func TestNewTakesMappersFromDI(t *testing.T) {
	t.Parallel()

	handler := func(_ context.Context, _ any) (any, error) { return nil, errDriverNoRows }

	// Nothing provides mappers: the constructor still builds.
	_, err := build(t, nil).Unary(t.Context(), nil, &grpc.UnaryServerInfo{}, handler)
	testza.AssertEqual(t, codes.Internal, status.Code(err))

	_, err = build(t, noRowsMappers()).Unary(t.Context(), nil, &grpc.UnaryServerInfo{}, handler)
	testza.AssertEqual(t, codes.NotFound, status.Code(err))
}

func TestNewWithMappersTakesNoParameters(t *testing.T) {
	t.Parallel()

	constructor := lakta.ConstructorFor[errgrpc.Interceptors]("test", errgrpc.New(errgrpc.WithMappers(noRowsMappers())))
	testza.AssertLen(t, constructor.Dependencies(), 0)
	testza.AssertLen(t, constructor.OptionalDependencies(), 0)
}
