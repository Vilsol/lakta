package errgrpc_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	errgrpc "github.com/Vilsol/lakta/pkg/errors/grpc"
	"google.golang.org/grpc/codes"
)

// The names are the ones connect.Code.String() prints, so a log query on
// code matches both transports.
func TestCodeName_MatchesConnectSpelling(t *testing.T) {
	t.Parallel()

	names := map[codes.Code]string{
		codes.OK:                 "ok",
		codes.Canceled:           "canceled",
		codes.Unknown:            "unknown",
		codes.InvalidArgument:    "invalid_argument",
		codes.DeadlineExceeded:   "deadline_exceeded",
		codes.NotFound:           "not_found",
		codes.AlreadyExists:      "already_exists",
		codes.PermissionDenied:   "permission_denied",
		codes.ResourceExhausted:  "resource_exhausted",
		codes.FailedPrecondition: "failed_precondition",
		codes.Aborted:            "aborted",
		codes.OutOfRange:         "out_of_range",
		codes.Unimplemented:      "unimplemented",
		codes.Internal:           "internal",
		codes.Unavailable:        "unavailable",
		codes.DataLoss:           "data_loss",
		codes.Unauthenticated:    "unauthenticated",
	}

	for code, name := range names {
		testza.AssertEqual(t, name, errgrpc.CodeName(code))
	}
}

func TestCodeName_UnknownCodeIsSpelledFromGRPC(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "code(99)", errgrpc.CodeName(codes.Code(99)))
}
