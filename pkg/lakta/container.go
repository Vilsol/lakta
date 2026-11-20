package lakta

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/samber/oops"
)

type containerKey struct{}

// container holds the provided values, keyed by their Go type.
type container struct {
	mu     sync.RWMutex
	values map[reflect.Type]any
}

func (c *container) get(t reflect.Type) (any, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	v, ok := c.values[t]
	return v, ok
}

func (c *container) set(t reflect.Type, v any) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.values[t]; exists {
		return false
	}

	c.values[t] = v
	return true
}

func containerOf(ctx context.Context) *container {
	c, ok := ctx.Value(containerKey{}).(*container)
	if !ok {
		panic("lakta: context carries no DI container (create one with lakta.NewContext, or use the context the runtime passes to modules)")
	}
	return c
}

// provideReflect registers a value under a type known only at runtime.
func provideReflect(ctx context.Context, t reflect.Type, v any) error {
	if !containerOf(ctx).set(t, v) {
		return oops.With("type", t.String()).Errorf("type %v is already provided", t)
	}
	return nil
}

// ProvidedTypes returns every type registered in ctx's DI container, sorted by name.
func ProvidedTypes(ctx context.Context) []reflect.Type {
	c := containerOf(ctx)

	c.mu.RLock()
	types := make([]reflect.Type, 0, len(c.values))
	for t := range c.values {
		types = append(types, t)
	}
	c.mu.RUnlock()

	slices.SortFunc(types, func(a, b reflect.Type) int { return strings.Compare(a.String(), b.String()) })

	return types
}
