package lakta

import "context"

type outcomeKey struct{}

// Outcome is what a request was answered and why. The slots of one request
// share it: the error boundary, which decides the answer, reports it, and a
// slot further out (telemetry) reads it once the handler has returned. A
// rendered error no longer says either: an internal failure reaches the outer
// slots as an opaque answer.
type Outcome struct {
	// Code is the canonical code the caller was told, empty for a success.
	Code string
	// Err is the error the handler returned, before it was rendered.
	Err error
}

// WithOutcome gives the request an Outcome for slots further in to report to.
func WithOutcome(ctx context.Context) (context.Context, *Outcome) {
	outcome := &Outcome{}
	return context.WithValue(ctx, outcomeKey{}, outcome), outcome
}

// ReportOutcome records what the request is being answered. Error boundaries
// call it; it does nothing when no slot asked for the outcome.
func ReportOutcome(ctx context.Context, code string, err error) {
	if outcome, ok := ctx.Value(outcomeKey{}).(*Outcome); ok {
		outcome.Code, outcome.Err = code, err
	}
}
