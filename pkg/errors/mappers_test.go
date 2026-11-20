package errors_test

import (
	stderrors "errors"
	"testing"

	"github.com/MarvinJWendt/testza"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
)

var errNoRows = stderrors.New("no rows in result set")

func TestMappers_TranslateForeignErrors(t *testing.T) {
	t.Parallel()

	mappers := apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
		if stderrors.Is(err, errNoRows) {
			return apperrors.NotFound("not found"), true
		}
		return nil, false
	})

	mapped := mappers.FromError(errNoRows)
	testza.AssertEqual(t, apperrors.CodeNotFound, mapped.Code)
	testza.AssertTrue(t, stderrors.Is(mapped, errNoRows))

	// Unknown errors fall through to the package rules.
	testza.AssertEqual(t, apperrors.CodeInternal, mappers.FromError(stderrors.New("boom")).Code)

	// An error that already is an AppError is never remapped.
	own := apperrors.PermissionDenied("no")
	testza.AssertTrue(t, mappers.FromError(own) == own)
}

func TestMappers_NilListBehavesLikeFromError(t *testing.T) {
	t.Parallel()

	var mappers *apperrors.Mappers
	testza.AssertNil(t, mappers.FromError(nil))
	testza.AssertEqual(t, apperrors.CodeInternal, mappers.FromError(errNoRows).Code)
}
