// Package errfiber renders handler errors as RFC 9457 application/problem+json.
//
// The fiber server module installs it by default in its error boundary slot;
// New builds the same handler with options for
// fiberserver.ReplaceSlot(fiberserver.SlotErrorBoundary, ...). ErrorHandler is
// the plain fiber.ErrorHandler for apps that build their own fiber.Config.
package errfiber

import (
	stderrors "errors"
	"net/http"

	apperrors "github.com/Vilsol/lakta/pkg/errors"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/gofiber/fiber/v3"
)

const (
	// problemContentType is the RFC 9457 media type; always emitted, never text/html.
	problemContentType = "application/problem+json"
	// typeURNPrefix builds the problem `type` URI: urn:lakta:error:{code}.
	typeURNPrefix = "urn:lakta:error:"
	// statusClientClosedRequest is what CANCELED renders as; net/http has no name for it.
	statusClientClosedRequest = 499
)

// problemDetail is the RFC 9457 application/problem+json body. `type` is the URN
// urn:lakta:error:{code}; invalid_params is derived from AppError.Fields.
// reason, domain and metadata are extension members carrying what ErrorInfo
// carries on gRPC and Connect.
type problemDetail struct {
	Type          string            `json:"type"`
	Title         string            `json:"title"`
	Status        int               `json:"status"`
	Detail        string            `json:"detail"`
	Code          apperrors.Code    `json:"code"`
	Reason        string            `json:"reason,omitempty"`
	Domain        string            `json:"domain,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	InvalidParams []invalidParam    `json:"invalid_params,omitempty"`
}

type invalidParam struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// renderedCode keys the code of the rendered answer in c.Locals.
type renderedCode struct{}

// config holds ErrorHandler options; titleFunc maps an HTTP status to its title.
type config struct {
	titleFunc func(int) string
	mappers   *apperrors.Mappers
}

// Option configures the ErrorHandler.
type Option func(*config)

// WithMappers sets the mappers that translate foreign errors (a driver
// sentinel, a library error) into AppErrors before the Internal fallback. With
// it, the constructor New returns takes nothing from DI.
func WithMappers(mappers *apperrors.Mappers) Option {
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

	return func(mappers lakta.Optional[*apperrors.Mappers]) fiber.ErrorHandler {
		resolved := cfg
		resolved.mappers, _ = mappers.Get()

		return resolved.handle
	}
}

// ErrorHandler returns a fiber.ErrorHandler that renders every handler error as
// application/problem+json. The rules are those of every lakta transport,
// first match wins:
//
//   - an *errors.AppError anywhere in the chain is the answer: its code,
//     status, message, reason, domain, metadata and field violations are
//     rendered;
//   - a *fiber.Error that is the returned error itself (a framework 404 or
//     405, a limiter's 429, anything from fiber.NewError) keeps its status and
//     message. One wrapped by anything is not this service's answer;
//   - a *fiber.BindError, a request that c.Bind() could not parse, is
//     INVALID_ARGUMENT;
//   - anything else goes through the mappers (WithMappers) and then
//     errors.FromError: a downstream failure is UNAVAILABLE or INTERNAL, a
//     context deadline or cancellation is DEADLINE_EXCEEDED (504) or CANCELED
//     (499), the rest is INTERNAL.
//
// An INTERNAL answer carries "internal error" and nothing else. Content-Type
// is always application/problem+json and the request body is never reflected
// into detail.
func ErrorHandler(opts ...Option) fiber.ErrorHandler {
	return newConfig(opts).handle
}

func newConfig(opts []Option) config {
	cfg := config{titleFunc: statusTitle}
	for _, opt := range opts {
		opt(&cfg)
	}

	return cfg
}

func statusTitle(status int) string {
	if status == statusClientClosedRequest {
		return "Client Closed Request"
	}

	return http.StatusText(status)
}

func (cfg config) handle(c fiber.Ctx, err error) error {
	body := cfg.problem(err)
	body.Type = typeURNPrefix + string(body.Code)
	body.Title = cfg.titleFunc(body.Status)

	c.Locals(renderedCode{}, body.Code)

	return c.Status(body.Status).JSON(body, problemContentType) //nolint:wrapcheck // fiber's own write error; fiber answers 500 on any error from here
}

// Code returns the canonical code of the response to a failed request, for
// logging next to its status: the code the handler rendered, or, when another
// error handler wrote the response, the one that fits its status.
func Code(c fiber.Ctx) apperrors.Code {
	if code, ok := c.Locals(renderedCode{}).(apperrors.Code); ok {
		return code
	}

	return codeForStatus(c.Response().StatusCode())
}

func (cfg config) problem(err error) problemDetail {
	appErr, ok := stderrors.AsType[*apperrors.AppError](err)
	if !ok {
		// Only the returned error itself: a fiber.Error already says how it
		// wants to be answered, but one under a wrap is another call's failure.
		if fe, ok := err.(*fiber.Error); ok { //nolint:errorlint // a wrapped *fiber.Error must not match
			return problemDetail{Status: fe.Code, Detail: fe.Message, Code: codeForStatus(fe.Code)}
		}

		// The parser's text names Go types and fields, so it stays in the log.
		if bindErr, ok := stderrors.AsType[*fiber.BindError](err); ok {
			appErr = apperrors.InvalidArgument("malformed request " + bindErr.Source).WithCause(err)
		} else {
			appErr = cfg.mappers.FromError(err)
		}
	}

	wire := appErr.Wire()

	body := problemDetail{Status: wire.HTTP, Detail: wire.Message, Code: wire.Code, Domain: wire.Domain, Metadata: wire.Meta}
	if wire.Reason != string(wire.Code) {
		body.Reason = wire.Reason
	}
	for _, f := range wire.Fields {
		body.InvalidParams = append(body.InvalidParams, invalidParam{Name: f.Field, Reason: f.Description})
	}

	return body
}

// codeForStatus picks the canonical code for a native HTTP status. Statuses
// without one of their own fall back by class, so the rendered status stays
// the authoritative part.
func codeForStatus(status int) apperrors.Code {
	switch status {
	case http.StatusUnauthorized:
		return apperrors.CodeUnauthenticated
	case http.StatusForbidden:
		return apperrors.CodePermissionDenied
	case http.StatusNotFound:
		return apperrors.CodeNotFound
	case http.StatusMethodNotAllowed:
		return apperrors.CodeFailedPrecondition
	case http.StatusConflict:
		return apperrors.CodeAborted
	case http.StatusTooManyRequests:
		return apperrors.CodeResourceExhausted
	case http.StatusNotImplemented:
		return apperrors.CodeUnimplemented
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return apperrors.CodeUnavailable
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return apperrors.CodeDeadlineExceeded
	}

	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		return apperrors.CodeInvalidArgument
	}

	return apperrors.CodeInternal
}
