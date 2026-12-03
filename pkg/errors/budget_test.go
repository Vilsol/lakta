package errors_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/samber/oops"
)

const budgetRuns = 200

// The numbers are today's count. Every one is a copy the API promises (a
// builder returns a new error) or the error FromError has to make; a new
// allocation here is paid by every failed request on every transport.
//
//nolint:paralleltest // testing.AllocsPerRun must not run beside other tests
func TestAllocBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts differ under the race detector")
	}

	var mappers *errpkg.Mappers

	notFound := benchNotFound()
	wrapped := oops.With(benchMetaKey, "42").Wrapf(notFound, "load note")
	caused := notFound.WithCause(errBenchPlain)
	rich := benchRich()

	for _, piece := range []struct {
		name   string
		budget float64
		run    func()
	}{
		// Finding the AppError in the chain builds nothing.
		{"FromError of an AppError", 0, func() { _ = errpkg.FromError(notFound) }},
		{"FromError of a wrapped AppError", 0, func() { _ = errpkg.FromError(wrapped) }},
		{"Mappers.FromError of an AppError", 0, func() { _ = mappers.FromError(notFound) }},
		// The INTERNAL answer that carries the error as its cause.
		{"FromError of a plain error", 1, func() { _ = errpkg.FromError(errBenchPlain) }},
		// The copy.
		{"WithCause", 1, func() { _ = notFound.WithCause(errBenchPlain) }},
		{"WithReason", 1, func() { _ = notFound.WithReason(noteNotFoundReason) }},
		// The copy and its violations.
		{"WithField", 2, func() { _ = notFound.WithField(benchField, benchRule) }},
		// The attribute slice, sized once.
		{"LogValue with a reason and a cause", 1, func() { _ = caused.LogValue() }},
		// The same plus the boxed field violations.
		{"LogValue with everything", 2, func() { _ = rich.LogValue() }},
	} {
		allocs := testing.AllocsPerRun(budgetRuns, piece.run)
		testza.AssertTrue(t, allocs <= piece.budget, "%s allocates %v times per call, budget %v", piece.name, allocs, piece.budget)
	}
}
