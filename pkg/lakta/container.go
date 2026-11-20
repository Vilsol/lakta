package lakta

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/samber/oops"
)

// DefaultInstance is the instance name values are registered under when the
// providing module has no name of its own.
const DefaultInstance = "default"

type (
	containerKey struct{}
	instanceKey  struct{}
)

// container holds the provided values, keyed by Go type and then by the
// instance name of the module that provided them.
type container struct {
	mu     sync.RWMutex
	values map[reflect.Type]*instanceSet
}

// instanceSet is every instance of one type, plus the answer to a request that
// names no instance, kept ready because that is the per-request lookup.
type instanceSet struct {
	byName map[string]any

	unnamed     any
	unnamedName string
	hasUnnamed  bool
}

// refresh recomputes the unnamed answer: the only instance if there is one,
// otherwise the default one. Several instances with no default have none,
// because picking one would be a guess.
func (s *instanceSet) refresh() {
	if len(s.byName) == 1 {
		for name, v := range s.byName {
			s.unnamed, s.unnamedName, s.hasUnnamed = v, name, true
		}
		return
	}

	s.unnamed, s.hasUnnamed = s.byName[DefaultInstance]
	s.unnamedName = DefaultInstance
}

func (c *container) set(t reflect.Type, instance string, v any) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	set := c.values[t]
	if set == nil {
		set = &instanceSet{byName: make(map[string]any)}
		c.values[t] = set
	}

	if _, exists := set.byName[instance]; exists {
		return false
	}

	set.byName[instance] = v
	set.refresh()

	return true
}

func (c *container) has(t reflect.Type) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.values[t] != nil
}

// instances returns a copy of every instance registered for t.
func (c *container) instances(t reflect.Type) map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if set := c.values[t]; set != nil {
		return maps.Clone(set.byName)
	}

	return nil
}

// get resolves a request for t that names no instance.
func (c *container) get(t reflect.Type) (any, bool, error) {
	v, _, ok, err := c.getNamed(t, "")
	return v, ok, err
}

// getNamed resolves t for the given instance, or by the unnamed rule when name
// is empty, and reports which instance it resolved to.
func (c *container) getNamed(t reflect.Type, name string) (any, string, bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	set := c.values[t]
	if set == nil {
		return nil, "", false, nil
	}

	if name != "" {
		v, ok := set.byName[name]
		return v, name, ok, nil
	}

	if set.hasUnnamed {
		return set.unnamed, set.unnamedName, true, nil
	}

	names := slices.Sorted(maps.Keys(set.byName))

	return nil, "", false, oops.
		With("type", t.String()).
		With("instances", names).
		Errorf("%v has several instances (%s) and none is named %q; ask for lakta.Instances[%v] and pick one by name",
			t, strings.Join(names, ", "), DefaultInstance, t)
}

func containerOf(ctx context.Context) *container {
	c, ok := ctx.Value(containerKey{}).(*container)
	if !ok {
		panic("lakta: context carries no DI container (create one with lakta.NewContext, or use the context the runtime passes to modules)")
	}
	return c
}

// instanceOf is the instance name values provided through ctx are registered
// under: the name of the module whose Init is running, else the default.
func instanceOf(ctx context.Context) string {
	if name, ok := ctx.Value(instanceKey{}).(string); ok && name != "" {
		return name
	}
	return DefaultInstance
}

// provideReflect registers a value under a type known only at runtime.
func provideReflect(ctx context.Context, t reflect.Type, v any) error {
	if instance := instanceOf(ctx); !containerOf(ctx).set(t, instance, v) {
		return oops.With("type", t.String()).With("instance", instance).Errorf("type %v is already provided for instance %q", t, instance)
	}
	return nil
}

// resolve looks t up for a parameter or Invoke. Optional[T] and Instances[T]
// are built from whatever is registered for T and are therefore always found.
func resolve(ctx context.Context, t reflect.Type) (any, bool, error) {
	store := containerOf(ctx)

	if wrapper, ok := reflect.Zero(t).Interface().(wrapperType); ok {
		target := reflect.New(t)
		filler, _ := target.Interface().(wrapperFiller)

		if err := filler.fill(store, wrapper.wrapped()); err != nil {
			return nil, false, err
		}

		return target.Elem().Interface(), true, nil
	}

	return store.get(t)
}

// ProvidedTypes returns every type registered in ctx's DI container, sorted by name.
func ProvidedTypes(ctx context.Context) []reflect.Type {
	c := containerOf(ctx)

	c.mu.RLock()
	types := slices.Collect(maps.Keys(c.values))
	c.mu.RUnlock()

	slices.SortFunc(types, func(a, b reflect.Type) int { return strings.Compare(a.String(), b.String()) })

	return types
}
