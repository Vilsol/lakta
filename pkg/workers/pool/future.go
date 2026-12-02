package pool

import (
	"cmp"
	"context"

	"github.com/samber/oops"
)

// Future holds the eventual result of a task submitted via [SubmitResult].
type Future[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// SubmitResult enqueues a task whose result the caller awaits via the
// returned Future. Unlike Submit, the task keeps the submitter's live
// context: cancellation propagates, and a task still queued when ctx is
// cancelled is skipped. The task's error or panic passes through the pool's
// pipeline like any other task's, so middleware sees the real outcome and the
// boundary logs it, and Get returns what came out of the pipeline.
func SubmitResult[T any](ctx context.Context, p *Pool, fn func(ctx context.Context) (T, error)) (*Future[T], error) {
	f := &Future[T]{done: make(chan struct{})}
	ran := false

	err := p.enqueue(ctx, task{
		ctx: ctx,
		run: func(taskCtx context.Context) error {
			ran = true
			if err := taskCtx.Err(); err != nil {
				return oops.Wrapf(err, "task cancelled before execution")
			}

			var err error
			f.val, err = fn(taskCtx)

			return err
		},
		done: func(err error) {
			f.err = err
			if !ran {
				f.err = oops.Wrapf(cmp.Or(err, ErrTaskNotRun), "task refused by the pool's pipeline")
			}
			close(f.done)
		},
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Get blocks until the task completes or ctx is done. Safe to call
// repeatedly and from multiple goroutines.
func (f *Future[T]) Get(ctx context.Context) (T, error) { //nolint:ireturn // generic accessor returns the task result
	select {
	case <-f.done:
		return f.val, f.err
	case <-ctx.Done():
		var zero T
		return zero, oops.Wrapf(ctx.Err(), "context done while awaiting task result")
	}
}
