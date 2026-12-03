package authfiber_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
)

const budgetRuns = 200

// What asking the authorizer adds to a request that already has its caller.
// Today it is 6 for a rule found by its key and 5 for one found by a prefix:
// naming the procedure (fiber.RoutePatternMatch parses the route's pattern, 3,
// and the answer is kept in c.Locals, 1) and the table's own check (2, 1).
// Raise it only for something the authorizer does on every request.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_Authorizer(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const budget = 8

	without := testing.AllocsPerRun(budgetRuns, benchRequest(t, benchHandler(t, asCaller()), orderPath, ""))

	for _, path := range []string{orderPath, reportsPath} {
		added := testing.AllocsPerRun(budgetRuns, benchRequest(t, withRules(t), path, "")) - without
		testza.AssertTrue(t, added <= budget, "%s: authorization adds %v allocations per request, budget %v", path, added, budget)
	}
}
