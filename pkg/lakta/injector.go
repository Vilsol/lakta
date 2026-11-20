package lakta

import (
	"context"
	"fmt"
	"reflect"

	"github.com/samber/oops"
)

// NewContext returns a context carrying a fresh, empty DI container. The
// runtime creates one itself; this is for code that needs DI without a runtime,
// such as one-off commands and tests.
func NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, containerKey{}, &container{values: make(map[reflect.Type]any)})
}

// HasInjector reports whether ctx carries a DI container. Modules whose Init may
// run under a bare (test) context use it to guard optional DI access that would
// otherwise panic.
func HasInjector(ctx context.Context) bool {
	_, ok := ctx.Value(containerKey{}).(*container)
	return ok
}

// ProvideValue registers value under type T. It panics if T is already
// provided: two providers of one type is a wiring error, not a runtime condition.
func ProvideValue[T any](ctx context.Context, value T) {
	t := reflect.TypeFor[T]()
	if !containerOf(ctx).set(t, value) {
		panic(fmt.Sprintf("lakta: type %v is already provided", t))
	}
}

// Invoke retrieves the value of type T from the DI container in ctx.
func Invoke[T any](ctx context.Context) (T, error) { //nolint:ireturn
	t := reflect.TypeFor[T]()

	v, ok := containerOf(ctx).get(t)
	if !ok {
		var zero T
		return zero, oops.With("type", t.String()).Errorf("no value of type %v is provided", t)
	}

	value, _ := v.(T)
	return value, nil
}

// MustInvoke is Invoke for wiring code where a missing value is a programming
// error: it panics instead of returning one.
func MustInvoke[T any](ctx context.Context) T { //nolint:ireturn
	value, err := Invoke[T](ctx)
	if err != nil {
		panic(err)
	}
	return value
}
