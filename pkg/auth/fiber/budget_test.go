package authfiber_test

import (
	"context"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/authz"
	authfiber "github.com/Vilsol/lakta/pkg/auth/fiber"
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

// contextual is the bench table as a ContextAuthorizer that hands the request's context on.
type contextual struct{ authz.Rules }

func (contextual) AuthorizeContext(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

// What AuthorizeContext adds to a request the table already allowed: nothing.
// c.SetContext reuses the slot the auth slot put the caller's context in.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget_ContextAuthorizer(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	const budget = 0

	authorizer := authfiber.WithAuthorizer(contextual{benchTable()}, authfiber.WithRegistry(benchRegistry(t)), authfiber.WithOptional())
	behind := benchHandler(t, authorizer, asCaller())

	for _, path := range []string{orderPath, reportsPath} {
		plain := testing.AllocsPerRun(budgetRuns, benchRequest(t, withRules(t), path, ""))
		added := testing.AllocsPerRun(budgetRuns, benchRequest(t, behind, path, "")) - plain
		testza.AssertTrue(t, added <= budget, "%s: AuthorizeContext adds %v allocations per request, budget %v", path, added, budget)
	}
}
