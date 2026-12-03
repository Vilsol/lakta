package errgrpc

import (
	"strings"
	"unicode"

	"google.golang.org/grpc/codes"
)

// CodeName spells a code the way Connect does (ok, not_found,
// deadline_exceeded), where grpc-go would print OK, NotFound, DeadlineExceeded,
// so one log query on the code covers both transports.
func CodeName(code codes.Code) string {
	// A constant per code grpc-go defines: a failed call is logged twice, and
	// spelling the name out each time allocates.
	switch code {
	case codes.OK:
		return "ok"
	case codes.Canceled:
		return "canceled"
	case codes.Unknown:
		return "unknown"
	case codes.InvalidArgument:
		return "invalid_argument"
	case codes.DeadlineExceeded:
		return "deadline_exceeded"
	case codes.NotFound:
		return "not_found"
	case codes.AlreadyExists:
		return "already_exists"
	case codes.PermissionDenied:
		return "permission_denied"
	case codes.ResourceExhausted:
		return "resource_exhausted"
	case codes.FailedPrecondition:
		return "failed_precondition"
	case codes.Aborted:
		return "aborted"
	case codes.OutOfRange:
		return "out_of_range"
	case codes.Unimplemented:
		return "unimplemented"
	case codes.Internal:
		return "internal"
	case codes.Unavailable:
		return "unavailable"
	case codes.DataLoss:
		return "data_loss"
	case codes.Unauthenticated:
		return "unauthenticated"
	default:
		return spellCode(code)
	}
}

// spellCode derives the name from grpc-go's own, for a code outside the
// canonical set.
func spellCode(code codes.Code) string {
	var name strings.Builder
	for i, r := range code.String() {
		if unicode.IsUpper(r) && i > 0 {
			name.WriteByte('_')
		}
		name.WriteRune(unicode.ToLower(r))
	}

	return name.String()
}
