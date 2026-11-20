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
	if code == codes.OK {
		return "ok"
	}

	var name strings.Builder
	for i, r := range code.String() {
		if unicode.IsUpper(r) && i > 0 {
			name.WriteByte('_')
		}
		name.WriteRune(unicode.ToLower(r))
	}

	return name.String()
}
