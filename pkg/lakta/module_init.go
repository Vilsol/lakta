package lakta

import (
	"context"
	"fmt"
	"reflect"

	"github.com/samber/oops"
)

// moduleInit wraps m's Init method as a constructor.
func moduleInit(m Module) (Constructor, error) {
	method := reflect.ValueOf(m).MethodByName("Init")
	if !method.IsValid() {
		return Constructor{}, oops.Errorf("module %T has no Init method", m)
	}

	return newConstructor(method, fmt.Sprintf("%T.Init", m), nil)
}

// instanceName is the name m's values are registered under.
func instanceName(m Module) string {
	if nm, ok := m.(NamedModule); ok && nm.Name() != "" {
		return nm.Name()
	}
	return DefaultInstance
}

// InitModule runs m's Init the way the runtime does: parameters are resolved
// from ctx's DI and results are registered under m's instance name. It is for
// tests and one-off commands that drive a module without a runtime.
func InitModule(ctx context.Context, m Module) error {
	init, err := moduleInit(m)
	if err != nil {
		return err
	}

	// The runtime validates config before Init; skipping it here would let a
	// module run with settings its own rules reject.
	if v, ok := m.(ConfigValidator); ok {
		if d, disableable := m.(Disableable); !disableable || d.Enabled() {
			if err := v.ValidateConfig(); err != nil {
				return err //nolint:wrapcheck // already names the config path
			}
		}
	}

	return runInit(ctx, m, init)
}

func runInit(ctx context.Context, m Module, init Constructor) error {
	ctx = context.WithValue(ctx, instanceKey{}, instanceName(m))

	resolved, err := init.resolve(ctx)
	if err != nil {
		return err
	}

	values, err := init.invoke(ctx, resolved, nil, false)
	if err != nil {
		return err
	}

	for i, v := range values {
		if isNil(v) {
			continue
		}
		if err := provideReflect(ctx, init.out[i], v); err != nil {
			return err
		}
	}

	return nil
}

func isNil(v any) bool {
	if v == nil {
		return true
	}

	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return rv.IsNil()
	default:
		return false
	}
}
