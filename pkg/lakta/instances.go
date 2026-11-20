package lakta

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/samber/oops"
)

// wrapperType is implemented by Optional and Instances so a parameter of
// either type can be recognised, and its underlying type read, from the
// reflect.Type alone.
type wrapperType interface {
	wrapped() reflect.Type
}

type wrapperFiller interface {
	fill(store *container, t reflect.Type) error
}

// Optional is a dependency that may be absent. Use it as a constructor or
// module Init parameter for something the code can work without:
//
//	func (m *Module) Init(ctx context.Context, h lakta.Optional[*health.Health]) error
type Optional[T any] struct {
	value T
	ok    bool
}

// Get returns the value and whether anything provides it.
func (o Optional[T]) Get() (T, bool) { //nolint:ireturn
	return o.value, o.ok
}

func (Optional[T]) wrapped() reflect.Type { return reflect.TypeFor[T]() }

func (o *Optional[T]) fill(store *container, t reflect.Type) error {
	v, ok, err := store.get(t)
	if err != nil || !ok {
		return err
	}

	o.value, _ = v.(T)
	o.ok = true

	return nil
}

// Instances gives access to every instance of T by the name of the module
// instance that provided it. Use it when several instances of one module are
// registered (a primary and a replica database), or when the instance to use
// is chosen by configuration:
//
//	func NewRepo(pools lakta.Instances[*pgxpool.Pool]) (*Repo, error) {
//		replica, err := pools.Get("replica")
//		...
//	}
type Instances[T any] struct {
	byName map[string]T
}

// Get returns the instance with the given name, or an error listing the names that exist.
func (i Instances[T]) Get(name string) (T, error) { //nolint:ireturn
	if v, ok := i.byName[name]; ok {
		return v, nil
	}

	var zero T

	return zero, oops.
		With("instance", name).
		Errorf("no instance %q of %v (have: %s)", name, reflect.TypeFor[T](), strings.Join(i.Names(), ", "))
}

// Names returns the registered instance names, sorted.
func (i Instances[T]) Names() []string {
	return slices.Sorted(maps.Keys(i.byName))
}

func (Instances[T]) wrapped() reflect.Type { return reflect.TypeFor[T]() }

func (i *Instances[T]) fill(store *container, t reflect.Type) error {
	values := store.instances(t)

	i.byName = make(map[string]T, len(values))
	for name, v := range values {
		i.byName[name], _ = v.(T)
	}

	return nil
}
