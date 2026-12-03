package errors

import stderrors "errors"

// Mapper recognises an error that did not originate in the app (a driver's
// sentinel, a library's error type) and says which AppError it stands for.
// It returns false for errors it does not know.
type Mapper func(err error) (*AppError, bool)

// Mappers is the list of Mappers every transport's error boundary consults
// before falling back to Internal. Provide one through DI to teach all
// transports at once:
//
//	lakta.Provide(func() *apperrors.Mappers {
//		return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
//			if errors.Is(err, pgx.ErrNoRows) {
//				return apperrors.NotFound("not found"), true
//			}
//			return nil, false
//		})
//	})
type Mappers struct {
	fns []Mapper
}

// NewMappers returns a list consulted in the order given.
func NewMappers(fns ...Mapper) *Mappers {
	return &Mappers{fns: fns}
}

// FromError is FromError with the mappers applied first: an error that is
// already an *AppError is returned unchanged, then each mapper is asked, then
// the package-level rules apply. A mapped error keeps err as its cause when
// the mapper did not set one. It is safe to call on a nil *Mappers.
func (m *Mappers) FromError(err error) *AppError {
	if err == nil {
		return nil
	}

	if appErr, ok := stderrors.AsType[*AppError](err); ok {
		return appErr
	}

	if m != nil {
		for _, fn := range m.fns {
			if mapped, ok := fn(err); ok && mapped != nil {
				if mapped.Unwrap() == nil {
					mapped = mapped.WithCause(err)
				}
				return mapped
			}
		}
	}

	return FromError(err)
}
