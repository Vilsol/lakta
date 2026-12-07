package pool

import (
	"context"
	"errors"
	"runtime"
	"sync"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"github.com/sourcegraph/conc"
)

const defaultQueueSize = 1024

// ErrPoolClosed is returned by Submit after the pool has been closed.
var ErrPoolClosed = errors.New("worker pool is closed")

// ErrTaskNotRun is what a [Future] returns when a pipeline middleware ended
// the task without running it and without an error of its own.
var ErrTaskNotRun = errors.New("worker pool pipeline did not run the task")

// PoolConfig configures a single pool.
type PoolConfig struct {
	// Workers is the number of concurrent workers. Zero means one per CPU.
	Workers int `koanf:"workers"`

	// QueueSize is the pending-task queue capacity; zero means direct handoff
	// to an idle worker. It is a pointer to keep zero apart from unset: pools
	// are map entries, so WithDefaults fills an unset size (1024) instead of
	// NewDefaultConfig.
	QueueSize *int `koanf:"queue_size"`
}

// WithDefaults returns c with what a pool entry leaves unset filled in.
func (c PoolConfig) WithDefaults() PoolConfig {
	if c.QueueSize == nil {
		c.QueueSize = new(defaultQueueSize)
	}
	return c
}

// Validate checks the rules tags cannot express. Pools are map entries, which
// are validated by value, hence the value receiver.
func (c PoolConfig) Validate() error {
	if c.Workers < 0 {
		return oops.Errorf("workers must not be negative")
	}
	if c.QueueSize != nil && *c.QueueSize < 0 {
		return oops.Errorf("queue_size must not be negative")
	}
	return nil
}

type task struct {
	ctx context.Context //nolint:containedctx // carries the submitter's context per task
	run func(ctx context.Context) error
	// done, when set, receives what the pipeline returned: a middleware may
	// end the task without running it, and a future must still complete.
	done func(err error)
}

// Pool executes submitted tasks on a bounded set of workers fed by a bounded
// FIFO queue.
type Pool struct {
	queue    chan task
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once

	mu     sync.RWMutex
	closed bool

	runner   lakta.TaskRunner
	identity lakta.Task
}

// New creates a pool and starts its workers. Its tasks run through
// [lakta.DefaultTaskRunner], which has no telemetry: only the pools of a
// [Module], which run through the module's pipeline, are measured and traced.
func New(cfg PoolConfig) *Pool {
	return newPool(cfg, lakta.DefaultTaskRunner(), lakta.Task{Kind: lakta.TaskPool})
}

func newPool(cfg PoolConfig, runner lakta.TaskRunner, identity lakta.Task) *Pool {
	cfg = cfg.WithDefaults()

	workers := cfg.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}

	p := &Pool{
		queue:    make(chan task, *cfg.QueueSize),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		runner:   runner,
		identity: identity,
	}

	var wg conc.WaitGroup
	for range workers {
		wg.Go(p.work)
	}
	go func() {
		defer close(p.done)
		wg.Wait()
	}()

	return p
}

// Submit enqueues a fire-and-forget task, blocking while the queue is full
// until ctx is done. The task context is detached from the submitter's
// cancellation but keeps its values. The task runs through the pool's
// pipeline, which by default logs its error and recovers its panic.
func (p *Pool) Submit(ctx context.Context, fn func(ctx context.Context) error) error {
	return p.enqueue(ctx, task{
		ctx: context.WithoutCancel(ctx),
		run: fn,
	})
}

func (p *Pool) enqueue(ctx context.Context, t task) error {
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	if closed {
		return ErrPoolClosed
	}

	select {
	case p.queue <- t:
		return nil
	case <-p.stop:
		return ErrPoolClosed
	case <-ctx.Done():
		return oops.Wrapf(ctx.Err(), "failed to enqueue task")
	}
}

// Close stops intake and drains queued and in-flight tasks, bounded by ctx.
// Submit returns [ErrPoolClosed] afterwards. Close is idempotent.
func (p *Pool) Close(ctx context.Context) error {
	p.beginClose()
	return p.awaitClose(ctx)
}

func (p *Pool) beginClose() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.stopOnce.Do(func() { close(p.stop) })
}

func (p *Pool) awaitClose(ctx context.Context) error {
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return oops.Wrapf(ctx.Err(), "timed out draining worker pool")
	}
}

// work consumes the queue until stopped, then drains whatever is left.
func (p *Pool) work() {
	for {
		select {
		case t := <-p.queue:
			p.execute(t)
		case <-p.stop:
			for {
				select {
				case t := <-p.queue:
					p.execute(t)
				default:
					return
				}
			}
		}
	}
}

func (p *Pool) execute(t task) {
	// The pipeline's boundary has logged a failure; only a future still wants it.
	err := p.runner.RunGuarded(t.ctx, p.identity, t.run)
	if t.done != nil {
		t.done(err)
	}
}
