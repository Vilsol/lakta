package lakta

import (
	"reflect"
	"sync"
	"time"
)

// DrainDelay is how long the runtime keeps serving after a shutdown signal,
// while reporting not ready, before it asks the sync modules to stop. It gives
// load balancers time to take the instance out of rotation. The runtime reads
// it from DI after Init; the config module provides it. Nothing providing it,
// or a value of zero or less, means no delay.
type DrainDelay time.Duration

// Lifecycle says whether the service is draining: it received a shutdown
// signal and is on its way out, though it may still be serving. The runtime
// provides one in DI before any module's Init, so a module or a constructor
// can take it as a parameter.
type Lifecycle struct {
	draining chan struct{}
	once     sync.Once
}

func newLifecycle() *Lifecycle {
	return &Lifecycle{draining: make(chan struct{})}
}

// Draining reports whether a shutdown signal was received. It never goes back
// to false. Readiness answers are built on it; liveness is not.
func (l *Lifecycle) Draining() bool {
	select {
	case <-l.draining:
		return true
	default:
		return false
	}
}

// DrainStarted returns a channel that is closed when the service starts
// draining, for code that stops taking new work ahead of its Start context
// being cancelled.
func (l *Lifecycle) DrainStarted() <-chan struct{} {
	return l.draining
}

func (l *Lifecycle) startDrain() {
	l.once.Do(func() { close(l.draining) })
}

// runtimeProvided reports types the runtime itself puts in DI before any Init,
// so requiring one is not a dependency on any module.
func runtimeProvided(t reflect.Type) bool {
	return t == reflect.TypeFor[*Lifecycle]()
}
