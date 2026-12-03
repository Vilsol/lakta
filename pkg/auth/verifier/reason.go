package verifier

import (
	stderrors "errors"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/lestrrat-go/jwx/v3/jws"
	"github.com/lestrrat-go/jwx/v3/jwt"
)

// Reason classifies why a token was rejected. It is for logs and security
// events only; the wire error stays an opaque UNAUTHENTICATED.
type Reason string

// Rejection reasons.
const (
	ReasonMissing         Reason = "missing"
	ReasonMalformed       Reason = "malformed"
	ReasonAlgorithm       Reason = "algorithm"
	ReasonUnknownIssuer   Reason = "unknown_issuer"
	ReasonInvalid         Reason = "invalid"
	ReasonExpired         Reason = "expired"
	ReasonAudience        Reason = "audience"
	ReasonTokenType       Reason = "token_type"
	ReasonKeysUnavailable Reason = "keys_unavailable"
)

type rejection struct {
	reason Reason
	cause  error
}

func (r *rejection) Error() string {
	if r.cause == nil {
		return "token rejected: " + string(r.reason)
	}
	return "token rejected: " + string(r.reason) + ": " + r.cause.Error()
}

func (r *rejection) Unwrap() error { return r.cause }

// ReasonOf returns the rejection reason carried by err, or "".
func ReasonOf(err error) Reason {
	var r *rejection
	if stderrors.As(err, &r) {
		return r.reason
	}
	return ""
}

// Reject builds the opaque UNAUTHENTICATED error carrying reason; transport
// adapters use it for reasons they detect themselves (e.g. a missing token).
// The reason and cause are never sent to the caller, but the error boundary
// logs them, so cause must not hold the token or text taken from it.
func Reject(reason Reason, cause error) error {
	return apperrors.Unauthenticated(unauthenticatedMessage).WithCause(&rejection{reason: reason, cause: cause})
}

func keysUnavailable(cause error) error {
	return apperrors.Unavailable("authentication temporarily unavailable").
		WithCause(&rejection{reason: ReasonKeysUnavailable, cause: cause})
}

// What tokenDetail says about a token that failed verification.
var (
	errExpired     = stderrors.New("token is expired")
	errNotYetValid = stderrors.New("token is not yet valid")
	errIssuedAt    = stderrors.New("token issued in the future")
	errClaims      = stderrors.New("claims not valid")
	errSignature   = stderrors.New("signature not verified")
	errAudience    = stderrors.New("audience mismatch")
)

// tokenDetail stands in for the error of verifying a token as a rejection's
// cause. The jwx error itself must not be one: a rejection is logged, and the
// library's text quotes the token (a key ID from its header, a claim's value)
// before any of it has been verified. It returns nil for a failure it has no
// phrase for, leaving the reason to speak for itself.
func tokenDetail(err error) error {
	switch {
	case stderrors.Is(err, errAudience):
		return errAudience
	case stderrors.Is(err, jwt.TokenExpiredError()):
		return errExpired
	case stderrors.Is(err, jwt.TokenNotYetValidError()):
		return errNotYetValid
	case stderrors.Is(err, jwt.InvalidIssuedAtError()):
		return errIssuedAt
	case stderrors.Is(err, jwt.ValidateError()):
		return errClaims
	case stderrors.Is(err, jws.VerifyError()), stderrors.Is(err, jws.VerificationError()):
		return errSignature
	default:
		return nil
	}
}
