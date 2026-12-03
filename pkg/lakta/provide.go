package lakta

import (
	"context"
	"reflect"
	"slices"

	"github.com/samber/oops"
)

type provideModule struct {
	constructors []Constructor
}

// Provide returns a module that builds application values from constructors at
// Init: each constructor's parameters are resolved from DI and its results are
// registered for others to depend on. Constructors passed together may depend
// on each other in any order.
func Provide(constructors ...any) Module { //nolint:ireturn
	m := &provideModule{}
	for _, fn := range constructors {
		// The call shape of the removed lakta.Provide(ctx, provider) still compiles.
		if _, isContext := fn.(context.Context); isContext {
			panic("lakta.Provide: got a context.Context; Provide takes constructor functions and returns a module for NewRuntime. " +
				"To register a value inside Init, return it from Init or use lakta.ProvideValue(ctx, value)")
		}
		m.constructors = append(m.constructors, NewConstructor(fn))
	}
	return m
}

func (m *provideModule) Init(ctx context.Context) error {
	store := containerOf(ctx)
	pending := m.constructors

	for len(pending) > 0 {
		var blocked []Constructor

		for _, c := range pending {
			ready := !slices.ContainsFunc(c.deps, func(t reflect.Type) bool { return !store.has(t) })
			if !ready {
				blocked = append(blocked, c)
				continue
			}

			values, err := c.Call(ctx)
			if err != nil {
				return err
			}

			for i, v := range values {
				if err := provideReflect(ctx, c.out[i], v); err != nil {
					return oops.With("constructor", c.Name()).Wrapf(err, "constructor %s", c.Name())
				}
			}
		}

		if len(blocked) == len(pending) {
			// Calling a blocked constructor reports which type it is missing.
			_, err := blocked[0].Call(ctx)
			return oops.Wrapf(err, "constructors cannot be resolved (missing provider or dependency cycle)")
		}

		pending = blocked
	}

	return nil
}

func (m *provideModule) Shutdown(_ context.Context) error { return nil }

func (m *provideModule) requirer(t reflect.Type) string {
	for _, c := range m.constructors {
		if slices.Contains(c.deps, t) {
			return "constructor " + c.Name()
		}
	}
	return ""
}

func (m *provideModule) Provides() []reflect.Type {
	var provides []reflect.Type
	for _, c := range m.constructors {
		provides = append(provides, c.out...)
	}
	return provides
}

// Dependencies reports parameter types that no constructor in this module
// provides itself, so the runtime only orders it after external providers.
func (m *provideModule) Dependencies() ([]reflect.Type, []reflect.Type) {
	own := m.Provides()
	required := slices.DeleteFunc(dependenciesOf(m.constructors...), func(t reflect.Type) bool {
		return slices.Contains(own, t)
	})

	var optional []reflect.Type
	for _, c := range m.constructors {
		optional = append(optional, c.optional...)
	}

	return required, optional
}
