package lakta

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/samber/oops"
)

// Constructor is a function whose parameters are resolved from DI when it is
// called. Its parameter types are its dependencies and its results (minus a
// trailing error) are what it provides.
type Constructor struct {
	fn         reflect.Value
	name       string
	in         []reflect.Type
	deps       []reflect.Type
	optional   []reflect.Type
	supplied   []reflect.Type
	out        []reflect.Type
	returnsErr bool
	// then, when set, turns the first result into what the constructor yields.
	then func(v any) (any, error)
}

// NewConstructor wraps fn. supplied lists parameter types the caller passes to
// Call itself instead of DI, such as the *fiber.App a router receives; a
// context.Context parameter is always supplied and receives Call's ctx.
// It panics if fn is not a non-variadic function: that is a programming error
// visible at the call site, before anything starts.
func NewConstructor(fn any, supplied ...reflect.Type) Constructor {
	v := reflect.ValueOf(fn)
	if v.Kind() != reflect.Func {
		panic(fmt.Sprintf("lakta: constructor must be a function, got %T", fn))
	}

	c, err := newConstructor(v, runtime.FuncForPC(v.Pointer()).Name(), supplied)
	if err != nil {
		panic(fmt.Sprintf("lakta: %v", err))
	}

	return c
}

func newConstructor(fn reflect.Value, name string, supplied []reflect.Type) (Constructor, error) {
	t := fn.Type()
	if t.IsVariadic() {
		return Constructor{}, oops.Errorf("%s must not be variadic", name)
	}

	c := Constructor{fn: fn, name: name, in: slices.Collect(t.Ins()), supplied: supplied, out: slices.Collect(t.Outs())}

	for _, in := range c.in {
		if !c.fromDI(in) {
			continue
		}

		// Optional and Instances depend on their underlying type only for
		// ordering: the function still runs when nothing provides it.
		if wrapper, ok := reflect.Zero(in).Interface().(wrapperType); ok {
			c.optional = append(c.optional, wrapper.wrapped())
			continue
		}

		c.deps = append(c.deps, in)
	}

	if n := len(c.out); n > 0 && c.out[n-1] == reflect.TypeFor[error]() {
		c.returnsErr = true
		c.out = c.out[:n-1]
	}

	return c, nil
}

func (c Constructor) fromDI(t reflect.Type) bool {
	return t != reflect.TypeFor[context.Context]() && !slices.Contains(c.supplied, t)
}

// Name returns the function's qualified name, e.g. "main.NewServer".
func (c Constructor) Name() string { return c.name }

// Dependencies returns the parameter types that must be provided, in declaration order.
func (c Constructor) Dependencies() []reflect.Type { return c.deps }

// OptionalDependencies returns the types behind Optional and Instances
// parameters: the function runs without them, but after their providers.
func (c Constructor) OptionalDependencies() []reflect.Type { return c.optional }

// Provides returns the result types, excluding a trailing error.
func (c Constructor) Provides() []reflect.Type { return c.out }

// Call invokes the function, taking each parameter from supplied (for the types
// declared to NewConstructor) or from DI. The returned values line up with
// Provides(). A parameter nothing provides yields an error matching
// ErrUnmetDependency.
func (c Constructor) Call(ctx context.Context, supplied ...any) ([]any, error) {
	resolved, err := c.resolve(ctx)
	if err != nil {
		return nil, err
	}
	return c.invoke(ctx, resolved, supplied, true)
}

// Bind resolves the DI parameters now and returns a function that invokes the
// constructor with them later, taking the context and supplied parameters per
// call. It is for functions that run repeatedly (jobs, handlers): a missing
// dependency fails here, at Init, instead of on the first run.
func (c Constructor) Bind(ctx context.Context) (func(ctx context.Context, supplied ...any) ([]any, error), error) {
	resolved, err := c.resolve(ctx)
	if err != nil {
		return nil, err
	}

	return func(ctx context.Context, supplied ...any) ([]any, error) {
		return c.invoke(ctx, resolved, supplied, true)
	}, nil
}

// resolve looks up the DI parameters; entries for context and supplied
// parameters are left invalid for invoke to fill.
func (c Constructor) resolve(ctx context.Context) ([]reflect.Value, error) {
	resolved := make([]reflect.Value, len(c.in))

	for i, t := range c.in {
		if !c.fromDI(t) {
			continue
		}

		// Looked up only when there is a DI parameter, so a function without
		// any runs on a context that carries no DI.
		v, ok, err := resolve(ctx, t)
		if err != nil {
			return nil, oops.With("constructor", c.name).Wrapf(err, "%s cannot resolve its %v parameter", c.name, t)
		}
		if !ok {
			return nil, oops.
				With("constructor", c.name).
				With("type", t.String()).
				Wrapf(ErrUnmetDependency, "constructor %s needs %v but nothing provides it", c.name, t)
		}

		resolved[i] = reflect.New(t).Elem()
		if v != nil {
			resolved[i].Set(reflect.ValueOf(v))
		}
	}

	return resolved, nil
}

// invoke calls the function. wrap adds the constructor's name to a returned
// error; module Init errors skip it because the runtime names the module.
func (c Constructor) invoke(ctx context.Context, resolved []reflect.Value, supplied []any, wrap bool) ([]any, error) {
	args := slices.Clone(resolved)

	for i, t := range c.in {
		if args[i].IsValid() {
			continue
		}

		if t == reflect.TypeFor[context.Context]() {
			args[i] = reflect.ValueOf(ctx)
			continue
		}

		idx := slices.IndexFunc(supplied, func(s any) bool { return s != nil && reflect.TypeOf(s).AssignableTo(t) })
		if idx < 0 {
			return nil, oops.With("constructor", c.name).Errorf("constructor %s was not supplied its %v parameter", c.name, t)
		}
		args[i] = reflect.ValueOf(supplied[idx])
	}

	results := c.fn.Call(args)

	if c.returnsErr {
		if err, _ := results[len(results)-1].Interface().(error); err != nil {
			if !wrap {
				return nil, err
			}
			return nil, oops.With("constructor", c.name).Wrapf(err, "constructor %s failed", c.name)
		}
		results = results[:len(results)-1]
	}

	out := make([]any, len(results))
	for i, r := range results {
		out[i] = r.Interface()
	}

	if c.then == nil {
		return out, nil
	}
	if len(out) == 0 || isNil(out[0]) {
		return nil, nil
	}

	mapped, err := c.then(out[0])
	if err != nil {
		return nil, oops.With("constructor", c.name).Wrapf(err, "constructor %s failed", c.name)
	}

	return []any{mapped}, nil
}

// MapConstructor returns a constructor with c's name and parameters that
// yields fn applied to c's first result. An option taking "a T or a
// constructor of T" uses it to turn the T into what its module runs (an
// interceptor around an authorizer, say), while the runtime still sees the
// dependencies of the constructor the application wrote. When c yields
// nothing or nil, fn is not called and the result yields nothing either.
func MapConstructor[T, U any](c Constructor, fn func(T) (U, error)) Constructor {
	name, previous := c.name, c.then

	c.out = []reflect.Type{reflect.TypeFor[U]()}
	c.then = func(v any) (any, error) {
		if previous != nil {
			var err error
			if v, err = previous(v); err != nil || isNil(v) {
				return nil, err
			}
		}

		typed, ok := As[T](v)
		if !ok {
			return nil, oops.Errorf("%s returned a %T, not a %v", name, v, reflect.TypeFor[T]())
		}
		return fn(typed)
	}

	return c
}

// dependenciesOf returns the deduplicated required parameter types of all
// constructors, sorted by name so module metadata is stable across runs.
func dependenciesOf(constructors ...Constructor) []reflect.Type {
	var deps []reflect.Type
	for _, c := range constructors {
		for _, t := range c.deps {
			if !slices.Contains(deps, t) {
				deps = append(deps, t)
			}
		}
	}

	slices.SortFunc(deps, func(a, b reflect.Type) int { return strings.Compare(a.String(), b.String()) })

	return deps
}
