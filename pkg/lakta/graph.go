package lakta

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// moduleMeta is what the runtime knows about one module's wiring: its Init as a
// constructor plus every type it provides or depends on, from the Init
// signature and from the optional declaration interfaces.
type moduleMeta struct {
	init     Constructor
	instance string
	provides []reflect.Type
	required []reflect.Type
	optional []reflect.Type
}

// Wiring is what a module provides and depends on, as the runtime derives it
// from the module's Init signature and its declaration interfaces.
type Wiring struct {
	Provides []reflect.Type
	Required []reflect.Type
	Optional []reflect.Type
}

// WiringOf returns m's wiring without initializing anything; it is for tooling
// and test harnesses.
func WiringOf(m Module) (Wiring, error) {
	meta, err := describeModule(m)
	if err != nil {
		return Wiring{}, err
	}
	return Wiring{Provides: meta.provides, Required: meta.required, Optional: meta.optional}, nil
}

func describeModule(m Module) (moduleMeta, error) {
	init, err := moduleInit(m)
	if err != nil {
		return moduleMeta{}, err
	}

	meta := moduleMeta{init: init, instance: instanceName(m)}

	add := func(dst *[]reflect.Type, types ...reflect.Type) {
		for _, t := range types {
			if !slices.Contains(*dst, t) {
				*dst = append(*dst, t)
			}
		}
	}

	add(&meta.provides, init.out...)
	add(&meta.required, init.deps...)
	add(&meta.optional, init.optional...)

	if p, ok := m.(Provider); ok {
		add(&meta.provides, p.Provides()...)
	}

	if d, ok := m.(Dependent); ok {
		required, optional := d.Dependencies()
		add(&meta.required, required...)
		add(&meta.optional, optional...)
	}

	if h, ok := m.(ConstructorHolder); ok {
		for _, c := range h.Constructors() {
			add(&meta.required, c.deps...)
			add(&meta.optional, c.optional...)
		}
	}

	// What the runtime itself provides is always there: nothing has to
	// provide it, in a runtime or in a test slice.
	meta.required = slices.DeleteFunc(meta.required, runtimeProvided)

	// Config is loaded before Init, so whatever provides it must come first.
	if _, ok := m.(Configurable); ok {
		add(&meta.optional, reflect.TypeFor[*koanf.Koanf]())
	}

	return meta, nil
}

// sortModules topologically sorts modules by what they provide and depend on,
// using Kahn's algorithm. The order is stable: list order wins wherever deps
// allow. meta[i] holds the wiring derived for sorted[i]. seeded reports types
// already present in the container, which satisfy required dependencies no
// module provides. Unmet required deps satisfy errors.Is(err, ErrUnmetDependency).
func sortModules(modules []Module, seeded func(reflect.Type) bool) ([]Module, []moduleMeta, error) {
	metaByIdx := make([]moduleMeta, len(modules))
	owners := make(map[reflect.Type][]int)

	type slot struct {
		t        reflect.Type
		instance string
	}
	taken := make(map[slot]int)

	for i, m := range modules {
		meta, err := describeModule(m)
		if err != nil {
			return nil, nil, err
		}
		metaByIdx[i] = meta

		for _, t := range meta.provides {
			key := slot{t: t, instance: meta.instance}
			if other, dup := taken[key]; dup {
				return nil, nil, oops.
					With("type", t.String()).
					With("instance", meta.instance).
					Errorf("modules %T and %T both provide %v for instance %q; give one of them a different instance name",
						modules[other], m, t, meta.instance)
			}
			taken[key] = i
			owners[t] = append(owners[t], i)
		}
	}

	// edges[i] = module indices that must init after module i
	edges := make([][]int, len(modules))
	inDegree := make([]int, len(modules))

	link := func(i int, t reflect.Type) {
		for _, owner := range owners[t] {
			if owner != i {
				edges[owner] = append(edges[owner], i)
				inDegree[i]++
			}
		}
	}

	for i, m := range modules {
		for _, t := range metaByIdx[i].required {
			if len(owners[t]) == 0 && (seeded == nil || !seeded(t)) {
				return nil, nil, oops.
					With("module", fmt.Sprintf("%T", m)).
					With("type", t.String()).
					Wrapf(ErrUnmetDependency, "%s requires type %v but no module provides it", requirerName(m, t), t)
			}
			link(i, t)
		}

		for _, t := range metaByIdx[i].optional {
			link(i, t)
		}
	}

	// The ready set is ordered by list position: the next module is always the
	// earliest-listed one whose deps are met.
	ready := make([]int, 0, len(modules))
	for i := range modules {
		if inDegree[i] == 0 {
			ready = append(ready, i)
		}
	}

	sorted := make([]Module, 0, len(modules))
	meta := make([]moduleMeta, 0, len(modules))

	for len(ready) > 0 {
		idx := ready[0]
		ready = ready[1:]
		sorted = append(sorted, modules[idx])
		meta = append(meta, metaByIdx[idx])

		for _, next := range edges[idx] {
			inDegree[next]--
			if inDegree[next] == 0 {
				pos, _ := slices.BinarySearch(ready, next)
				ready = slices.Insert(ready, pos, next)
			}
		}
	}

	if len(sorted) != len(modules) {
		return nil, nil, oops.Errorf("cycle detected in module dependencies")
	}

	return sorted, meta, nil
}

// checkRequired verifies every required dependency of sorted[order] was
// actually registered before its Init runs. The topo-sort only proves some
// module declares the type; that module may be disabled, decline to provide it
// (a nil result), or register it too late (in Start).
func checkRequired(ctx context.Context, sorted []Module, meta []moduleMeta, info *RuntimeInfo, order int) error {
	store := containerOf(ctx)

	for _, t := range meta[order].required {
		if store.has(t) || slices.Contains(meta[order].provides, t) {
			continue
		}

		reason := "no module provided it"
		for i, m := range sorted {
			if !slices.Contains(meta[i].provides, t) {
				continue
			}
			if info.disabled(i) {
				reason = fmt.Sprintf("%T would provide it but is disabled", m)
			} else {
				reason = fmt.Sprintf("%T declares it but did not provide it during Init", m)
			}
		}

		return oops.
			With("module", fmt.Sprintf("%T", sorted[order])).
			With("type", t.String()).
			Wrapf(ErrUnmetDependency, "%s requires %v: %s", requirerName(sorted[order], t), t, reason)
	}

	return nil
}

// requirerName says who needs t in an unmet-dependency error: the module, or
// the app constructor behind it when the module can tell.
func requirerName(m Module, t reflect.Type) string {
	if r, ok := m.(interface{ requirer(t reflect.Type) string }); ok {
		if name := r.requirer(t); name != "" {
			return name
		}
	}
	return fmt.Sprintf("module %T", m)
}
