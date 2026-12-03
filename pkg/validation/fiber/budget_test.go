package valfiber_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	valfiber "github.com/Vilsol/lakta/pkg/validation/fiber"
	"github.com/go-playground/validator/v10"
)

const budgetRuns = 200

// What the adapter allocates on top of the validator it wraps, so a change in
// the validator does not move it. A body that passes costs one more, the json
// field names the validator is configured to report. A body that fails three
// rules costs six more today: the AppError, its violations in one slice, and
// the json paths of the three fields. It must not grow with the number of
// violations beyond their paths.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Validate(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	bare, adapted := validator.New(), valfiber.New()

	for _, body := range []struct {
		name   string
		value  *signup
		budget float64
	}{
		{"a valid body", benchValid(), 1},
		{"a body with three violations", benchInvalid(), 7},
	} {
		added := testing.AllocsPerRun(budgetRuns, func() { _ = adapted.Validate(body.value) }) -
			testing.AllocsPerRun(budgetRuns, func() { _ = bare.Struct(body.value) })
		testza.AssertTrue(t, added <= body.budget, "%s: the adapter adds %v allocations, budget %v", body.name, added, body.budget)
	}
}
