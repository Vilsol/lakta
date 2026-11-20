// Package errfiber renders handler errors as RFC 9457 application/problem+json.
//
// The fiber server module installs it by default in its error boundary slot;
// New builds the same handler with options for
// fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary, ...). ErrorHandler is
// the plain fiber.ErrorHandler for apps that build their own fiber.Config.
package errfiber

import (
	"context"
	stderrors "errors"
	"net/http"

	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
)

const (
	// problemContentType is the RFC 9457 media type; always emitted, never text/html.
	problemContentType = "application/problem+json"
	// typeURNPrefix builds the problem `type` URI: urn:lakta:error:{code}.
	typeURNPrefix = "urn:lakta:error:"
	// internalDetail is the opaque detail rendered for every INTERNAL error.
	internalDetail = "internal error"
	// deadlineDetail is the detail rendered when the request's deadline passed.
	deadlineDetail = "deadline exceeded"
)

// problemDetail is the RFC 9457 application/problem+json body. `type` is the URN
// urn:lakta:error:{code}; invalid_params is derived from AppError.Fields.
type problemDetail struct {
	Type          string         `json:"type"`
	Title         string         `json:"title"`
	Status        int            `json:"status"`
	Detail        string         `json:"detail"`
	Code          errpkg.Code    `json:"code"`
	InvalidParams []invalidParam `json:"invalid_params,omitempty"`
}

type invalidParam struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// config holds ErrorHandler options; titleFunc maps an HTTP status to its title.
type config struct {
	titleFunc func(int) string
	mappers   *errpkg.Mappers
}

// Option configures the ErrorHandler.
type Option func(*config)

// WithMappers sets the mappers that translate foreign errors (a driver
// sentinel, a library error) into AppErrors before the Internal fallback. With
// it, the constructor New returns takes nothing from DI.
func WithMappers(mappers *errpkg.Mappers) Option {
	return func(c *config) { c.mappers = mappers }
}

// New returns a constructor of the error handler for the fiber server module's
// error boundary slot. It takes the app's *errors.Mappers from DI when one is
// provided; with WithMappers the constructor takes no parameters.
func New(opts ...Option) any {
	cfg := newConfig(opts)

	if cfg.mappers != nil {
		return func() fiber.ErrorHandler { return cfg.handle }
	}

	return func(mappers lakta.Optional[*errpkg.Mappers]) fiber.ErrorHandler {
		resolved := cfg
		resolved.mappers, _ = mappers.Get()

		return resolved.handle
	}
}

// ErrorHandler returns a fiber.ErrorHandler that renders every handler error as
// application/problem+json:
//
//   - an *errors.AppError renders with its own code, status and message;
//   - a *fiber.Error (a framework 404 or 405, a limiter's 429, anything from
//     fiber.NewError) keeps its status and message;
//   - the context's deadline error (context.DeadlineExceeded, wrapped or not)
//     renders as DEADLINE_EXCEEDED, a 504;
//   - anything else goes through the mappers (WithMappers), then becomes an
//     opaque INTERNAL error.
//
// Content-Type is always application/problem+json and the request body is
// never reflected into detail.
func ErrorHandler(opts ...Option) fiber.ErrorHandler {
	return newConfig(opts).handle
}

func newConfig(opts []Option) config {
	cfg := config{titleFunc: http.StatusText}
	for _, opt := range opts {
		opt(&cfg)
	}

	return cfg
}

func (cfg config) handle(c fiber.Ctx, err error) error {
	body := cfg.problem(err)
	body.Type = typeURNPrefix + string(body.Code)
	body.Title = cfg.titleFunc(body.Status)

	return c.Status(body.Status).JSON(body, problemContentType) //nolint:wrapcheck // fiber's own write error; fiber answers 500 on any error from here
}

func (cfg config) problem(err error) problemDetail {
	var appErr *errpkg.AppError
	if !stderrors.As(err, &appErr) {
		// A fiber.Error already says how it wants to be answered, so it is not
		// subject to the opaque INTERNAL rule below.
		var fe *fiber.Error
		if stderrors.As(err, &fe) {
			return problemDetail{Status: fe.Code, Detail: fe.Message, Code: codeForStatus(fe.Code)}
		}

		// A handler that ran out of its request deadline timed out; it did not break.
		if stderrors.Is(err, context.DeadlineExceeded) {
			appErr = errpkg.New(errpkg.CodeDeadlineExceeded, deadlineDetail).WithCause(err)
		} else {
			appErr = cfg.mappers.FromError(err)
		}
	}

	body := problemDetail{Status: appErr.HTTP, Detail: appErr.Message, Code: appErr.Code}
	if appErr.Code == errpkg.CodeInternal {
		body.Detail = internalDetail
	}
	for _, f := range appErr.Fields {
		body.InvalidParams = append(body.InvalidParams, invalidParam{Name: f.Field, Reason: f.Description})
	}

	return body
}

// codeForStatus picks the canonical code for a native HTTP status. Statuses
// without one of their own fall back by class, so the rendered status stays
// the authoritative part.
func codeForStatus(status int) errpkg.Code {
	switch status {
	case http.StatusUnauthorized:
		return errpkg.CodeUnauthenticated
	case http.StatusForbidden:
		return errpkg.CodePermissionDenied
	case http.StatusNotFound:
		return errpkg.CodeNotFound
	case http.StatusMethodNotAllowed:
		return errpkg.CodeFailedPrecondition
	case http.StatusConflict:
		return errpkg.CodeAborted
	case http.StatusTooManyRequests:
		return errpkg.CodeResourceExhausted
	case http.StatusNotImplemented:
		return errpkg.CodeUnimplemented
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return errpkg.CodeUnavailable
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return errpkg.CodeDeadlineExceeded
	}

	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		return errpkg.CodeInvalidArgument
	}

	return errpkg.CodeInternal
}
