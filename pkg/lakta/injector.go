package lakta

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/samber/oops"
)

// NewContext returns a context carrying a fresh, empty DI container. The
// runtime creates one itself; this is for code that needs DI without a runtime,
// such as one-off commands and tests.
func NewContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, containerKey{}, &container{values: make(map[reflect.Type]*instanceSet)})
}

// HasInjector reports whether ctx carries a DI container. Modules whose Init may
// run under a bare (test) context use it to guard optional DI access that would
// otherwise panic.
func HasInjector(ctx context.Context) bool {
	_, ok := ctx.Value(containerKey{}).(*container)
	return ok
}

// ProvideValue registers value under type T, for the module instance whose
// Init is running (the default instance otherwise). It panics if that instance
// already provides T: that is a wiring error, not a runtime condition.
func ProvideValue[T any](ctx context.Context, value T) {
	if err := provideReflect(ctx, reflect.TypeFor[T](), value); err != nil {
		panic(fmt.Sprintf("lakta: %v", err))
	}
}

// Invoke retrieves the value of type T from the DI container in ctx. When
// several instances provide T it returns the default one; ask for
// Instances[T] to pick another.
func Invoke[T any](ctx context.Context) (T, error) { //nolint:ireturn
	t := reflect.TypeFor[T]()

	var (
		zero T
		v    any
		ok   bool
		err  error
	)

	// Optional and Instances are built on demand; everything else is a plain
	// lookup, kept free of reflection because handlers may call this per request.
	if _, wrapper := any(zero).(wrapperType); wrapper {
		v, ok, err = resolve(ctx, t)
	} else {
		v, ok, err = containerOf(ctx).get(t)
	}

	if err != nil {
		return zero, err
	}
	if !ok {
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

// InvokeNamed retrieves the T provided by the module instance called name and
// returns it with that instance's name. An empty name resolves the way a plain
// dependency does (the only instance, else the default one), which is how a
// caller learns which instance that is. It allocates nothing, unlike asking
// for Instances[T], so it suits per-request lookups.
func InvokeNamed[T any](ctx context.Context, name string) (T, string, error) { //nolint:ireturn
	t := reflect.TypeFor[T]()

	var zero T

	v, instance, ok, err := containerOf(ctx).getNamed(t, name)
	if err != nil {
		return zero, "", err
	}
	if !ok {
		have := slices.Sorted(maps.Keys(containerOf(ctx).instances(t)))

		return zero, "", oops.
			With("type", t.String()).
			With("instance", name).
			Errorf("no instance %q of %v (have: %s)", name, t, strings.Join(have, ", "))
	}

	value, _ := v.(T)

	return value, instance, nil
}
