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
	in         []reflect.Type
	deps       []reflect.Type
	supplied   []reflect.Type
	out        []reflect.Type
	returnsErr bool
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

	t := v.Type()
	if t.IsVariadic() {
		panic(fmt.Sprintf("lakta: constructor %T must not be variadic", fn))
	}

	c := Constructor{fn: v, in: slices.Collect(t.Ins()), supplied: supplied, out: slices.Collect(t.Outs())}

	for _, in := range c.in {
		if in != reflect.TypeFor[context.Context]() && !slices.Contains(supplied, in) {
			c.deps = append(c.deps, in)
		}
	}

	if n := len(c.out); n > 0 && c.out[n-1] == reflect.TypeFor[error]() {
		c.returnsErr = true
		c.out = c.out[:n-1]
	}

	return c
}

// Name returns the function's qualified name, e.g. "main.NewServer".
func (c Constructor) Name() string {
	return runtime.FuncForPC(c.fn.Pointer()).Name()
}

// Dependencies returns the parameter types resolved from DI, in declaration order.
func (c Constructor) Dependencies() []reflect.Type { return c.deps }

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
	return c.invoke(ctx, resolved, supplied)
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
		return c.invoke(ctx, resolved, supplied)
	}, nil
}

// resolve looks up the DI parameters; entries for context and supplied
// parameters are left invalid for invoke to fill.
func (c Constructor) resolve(ctx context.Context) ([]reflect.Value, error) {
	resolved := make([]reflect.Value, len(c.in))

	for i, t := range c.in {
		if !slices.Contains(c.deps, t) {
			continue
		}

		// Looked up only when there is a DI parameter, so a function without
		// any runs on a context that carries no DI.
		v, ok := containerOf(ctx).get(t)
		if !ok {
			return nil, oops.
				With("constructor", c.Name()).
				With("type", t.String()).
				Wrapf(ErrUnmetDependency, "constructor %s needs %v but nothing provides it", c.Name(), t)
		}

		resolved[i] = reflect.New(t).Elem()
		if v != nil {
			resolved[i].Set(reflect.ValueOf(v))
		}
	}

	return resolved, nil
}

func (c Constructor) invoke(ctx context.Context, resolved []reflect.Value, supplied []any) ([]any, error) {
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
			return nil, oops.With("constructor", c.Name()).Errorf("constructor %s was not supplied its %v parameter", c.Name(), t)
		}
		args[i] = reflect.ValueOf(supplied[idx])
	}

	results := c.fn.Call(args)

	if c.returnsErr {
		if err, _ := results[len(results)-1].Interface().(error); err != nil {
			return nil, oops.With("constructor", c.Name()).Wrapf(err, "constructor %s failed", c.Name())
		}
		results = results[:len(results)-1]
	}

	out := make([]any, len(results))
	for i, r := range results {
		out[i] = r.Interface()
	}

	return out, nil
}

// DependenciesOf returns the deduplicated parameter types of all constructors,
// sorted by name so module metadata is stable across runs.
func DependenciesOf(constructors ...Constructor) []reflect.Type {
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
