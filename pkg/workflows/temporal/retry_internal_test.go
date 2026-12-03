package temporal

import (
	"context"
	"errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/samber/oops"
	sdktemporal "go.temporal.io/sdk/temporal"
)

const orderMissing = "order not found"

func missingOrderActivity(context.Context) error { return apperrors.NotFound(orderMissing) }

// throughRetryByCode is what the default error boundary lets out for an
// activity failing with err.
func throughRetryByCode(t *testing.T, err error) error {
	t.Helper()

	return retryByCode()(t.Context(), lakta.Task{Kind: lakta.TaskActivity}, func(context.Context) error { return err })
}

func TestRetryByCode_PermanentCodeIsNotRetried(t *testing.T) {
	t.Parallel()

	permanentCodes := []apperrors.Code{
		apperrors.CodeNotFound,
		apperrors.CodeInvalidArgument,
		apperrors.CodeValidation,
		apperrors.CodeAlreadyExists,
		apperrors.CodePermissionDenied,
		apperrors.CodeUnauthenticated,
		apperrors.CodeFailedPrecondition,
		apperrors.CodeUnimplemented,
	}

	for _, code := range permanentCodes {
		original := oops.Wrapf(apperrors.New(code, "nope"), "load order")
		out := throughRetryByCode(t, original)

		var appErr *sdktemporal.ApplicationError
		testza.AssertTrue(t, errors.As(out, &appErr), string(code))
		testza.AssertTrue(t, appErr.NonRetryable(), string(code))
		testza.AssertEqual(t, string(code), appErr.Type())
		testza.AssertEqual(t, original, errors.Unwrap(appErr), "the cause is the activity's own error")
		testza.AssertEqual(t, code, apperrors.CodeOf(out), "the AppError is still in the chain")
	}
}

func TestRetryByCode_TransientCodeIsRetriedUnderItsCode(t *testing.T) {
	t.Parallel()

	transientCodes := []apperrors.Code{
		apperrors.CodeUnavailable,
		apperrors.CodeInternal,
		apperrors.CodeDeadlineExceeded,
		apperrors.CodeResourceExhausted,
		apperrors.CodeAborted,
	}

	for _, code := range transientCodes {
		original := apperrors.New(code, "later")
		out := throughRetryByCode(t, original)

		var appErr *sdktemporal.ApplicationError
		testza.AssertTrue(t, errors.As(out, &appErr), string(code))
		testza.AssertFalse(t, appErr.NonRetryable(), string(code))
		testza.AssertEqual(t, string(code), appErr.Type())
		testza.AssertTrue(t, errors.Is(out, original))
	}
}

func TestRetryByCode_ErrorsThatAreNotAnAnswerAreLeftAlone(t *testing.T) {
	t.Parallel()

	callee := apperrors.Downstream(apperrors.CodeNotFound, errors.New("rpc error: code = NotFound"))
	untouched := map[string]error{
		"plain":      errors.New("disk full"),
		"oops":       oops.Errorf("disk full"),
		"downstream": callee,
		"temporal":   sdktemporal.NewNonRetryableApplicationError(orderMissing, "OrderNotFound", nil),
		"explicit":   sdktemporal.NewApplicationErrorWithCause("try again", "Busy", apperrors.NotFound(orderMissing)),
	}

	for name, err := range untouched {
		_, rewritten := throughRetryByCode(t, err).(*sdktemporal.ApplicationError) //nolint:errorlint // the outermost error is what Temporal reads
		_, wasOne := err.(*sdktemporal.ApplicationError)                           //nolint:errorlint // as above
		testza.AssertEqual(t, wasOne, rewritten, name)
		testza.AssertEqual(t, err, throughRetryByCode(t, err), name)
	}

	testza.AssertNil(t, throughRetryByCode(t, nil))

	var appErr *sdktemporal.ApplicationError
	testza.AssertTrue(t, errors.As(throughRetryByCode(t, apperrors.Forward(callee)), &appErr), "a forwarded downstream failure is this activity's answer")
	testza.AssertTrue(t, appErr.NonRetryable())
	testza.AssertEqual(t, string(apperrors.CodeNotFound), appErr.Type())
}

func TestActivityPipeline_AppErrorCodeReachesTemporalAsTheFailureType(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	env := activityEnv(t, h, initPipelineModule(t, h))
	env.RegisterActivity(missingOrderActivity)
	_, err := env.ExecuteActivity(missingOrderActivity)

	var appErr *sdktemporal.ApplicationError
	testza.AssertTrue(t, errors.As(err, &appErr))
	testza.AssertEqual(t, string(apperrors.CodeNotFound), appErr.Type())
	testza.AssertTrue(t, appErr.NonRetryable())
	testza.AssertEqual(t, orderMissing, appErr.Message())
}

func TestReplaceSlot_ErrorBoundaryLeavesRetriesToTheSDK(t *testing.T) {
	t.Parallel()

	h := testkit.NewHarness(t)
	env := activityEnv(t, h, initPipelineModule(t, h, ReplaceSlot(lakta.SlotErrorBoundary)))
	env.RegisterActivity(missingOrderActivity)
	_, err := env.ExecuteActivity(missingOrderActivity)

	var appErr *sdktemporal.ApplicationError
	testza.AssertTrue(t, errors.As(err, &appErr))
	testza.AssertEqual(t, "AppError", appErr.Type(), "the SDK names the failure after the Go type")
	testza.AssertFalse(t, appErr.NonRetryable())
}
