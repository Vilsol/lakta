package errors_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	errpkg "github.com/Vilsol/lakta/pkg/errors"
	"github.com/samber/oops"
)

const (
	benchMetaKey = "note_id"
	benchField   = "user.email"
	benchRule    = "required"
)

var errBenchPlain = stderrors.New("connection reset by peer")

func benchNotFound() *errpkg.AppError {
	return errpkg.NotFound("note not found").WithReason(noteNotFoundReason)
}

// benchRich carries everything an AppError can: the worst case for a copy and for LogValue.
func benchRich() *errpkg.AppError {
	return errpkg.Validation("validation failed").
		WithReason(noteNotFoundReason).
		WithDomain("notes.example.com").
		WithMeta(benchMetaKey, "42").
		WithMeta("tenant", "acme").
		WithField(benchField, benchRule).
		WithField("user.name", "min").
		WithCause(errBenchPlain)
}

// BenchmarkFromError is the decision every error boundary makes once per
// failed request: what the caller is told.
func BenchmarkFromError(b *testing.B) {
	mapped := errpkg.NewMappers(func(err error) (*errpkg.AppError, bool) {
		if stderrors.Is(err, errNoRows) {
			return errpkg.NotFound("not found"), true
		}
		return nil, false
	})

	for _, c := range []struct {
		name string
		err  error
	}{
		{"app-error", benchNotFound()},
		{"oops-wrapped-app-error", oops.With(benchMetaKey, "42").Wrapf(benchNotFound(), "load note")},
		{"plain-error", errBenchPlain},
		{"downstream-error", errpkg.Downstream(errpkg.CodeUnavailable, errBenchPlain)},
		{"context-deadline", fmt.Errorf("query notes: %w", context.DeadlineExceeded)},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = errpkg.FromError(c.err)
			}
		})

		// The same decision behind a server's mapper list, none of which matches.
		b.Run(c.name+"/mappers", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = mapped.FromError(c.err)
			}
		})
	}
}

// BenchmarkBuilders measures the With* builders, each of which copies the error.
func BenchmarkBuilders(b *testing.B) {
	plain, rich := benchNotFound(), benchRich()

	for _, c := range []struct {
		name  string
		build func() *errpkg.AppError
	}{
		{"New", func() *errpkg.AppError { return errpkg.NotFound("note not found") }},
		{"WithReason", func() *errpkg.AppError { return plain.WithReason(noteNotFoundReason) }},
		{"WithCause", func() *errpkg.AppError { return plain.WithCause(errBenchPlain) }},
		{"WithMeta", func() *errpkg.AppError { return plain.WithMeta(benchMetaKey, "42") }},
		{"WithField", func() *errpkg.AppError { return plain.WithField(benchField, benchRule) }},
		{"rich/WithCause", func() *errpkg.AppError { return rich.WithCause(errBenchPlain) }},
		{"rich/WithMeta", func() *errpkg.AppError { return rich.WithMeta("attempt", "2") }},
		{"rich/WithField", func() *errpkg.AppError { return rich.WithField("user.age", "min") }},
		{"chain-of-three", func() *errpkg.AppError {
			return errpkg.NotFound("note not found").WithReason(noteNotFoundReason).WithMeta(benchMetaKey, "42").WithCause(errBenchPlain)
		}},
		{"three-fields", func() *errpkg.AppError {
			return errpkg.Validation("validation failed").WithField(benchField, benchRule).WithField("user.name", "min").WithField("user.age", "min")
		}},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = c.build()
			}
		})
	}
}

// BenchmarkLogValue logs an AppError the way the failure line of a transport
// does. The JSON handler writes nowhere but resolves the value and formats it;
// slog.DiscardHandler would never call LogValue.
func BenchmarkLogValue(b *testing.B) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil)) //nolint:sloglint // see above
	ctx := context.Background()

	for _, c := range []struct {
		name string
		err  *errpkg.AppError
	}{
		{"plain", errpkg.NotFound("note not found")},
		{"reason-and-cause", benchNotFound().WithCause(errBenchPlain)},
		{"rich", benchRich()},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				logger.LogAttrs(ctx, slog.LevelWarn, "http request failed", slog.Any("error", c.err))
			}
		})

		b.Run(c.name+"/LogValue-only", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = c.err.LogValue()
			}
		})
	}
}
