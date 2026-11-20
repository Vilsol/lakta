package config

import (
	"reflect"
	"slices"
	"strings"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/knadh/koanf/v2"
)

// Base carries what every configurable module would otherwise repeat: its
// instance name and the ConfigPath / LoadConfig / DescribeConfig trio. Embed it
// and point it at the module's own config struct:
//
//	type Module struct {
//		config.Base[Config]
//
//		config Config
//	}
//
//	func NewModule(options ...Option) *Module {
//		m := &Module{config: NewConfig(options...)}
//		m.Base = config.NewBase(config.CategoryDB, "pgx", m.config.Name, &m.config)
//		return m
//	}
type Base[C any] struct {
	name string
	path string
	cfg  *C
	// code is the config as set in code (defaults plus options), before any
	// file, environment or flag value: what the service's own defaults are.
	code C
}

// NewBase binds a module instance to its config path
// (modules.<category>.<moduleType>.<name>) and to the config struct that path
// is loaded into. Call it after options are applied: the config's state at
// this point is recorded as the module's defaults.
func NewBase[C any](category, moduleType, name string, cfg *C) Base[C] {
	if name == "" {
		name = DefaultInstanceName
	}

	return Base[C]{name: name, path: ModulePath(category, moduleType, name), cfg: cfg, code: deepCopy(*cfg)}
}

// Name returns the instance name.
func (b Base[C]) Name() string { return b.name }

// ConfigPath returns the koanf path for this instance's configuration.
func (b Base[C]) ConfigPath() string { return b.path }

// LoadConfig unmarshals the instance's configuration over the module's config.
func (b Base[C]) LoadConfig(k *koanf.Koanf) error {
	return UnmarshalKoanf(b.cfg, k, b.path)
}

// ValidateConfig checks the loaded config against its required/enum tags and
// its Validate method; the runtime calls it before Init.
func (b Base[C]) ValidateConfig() error {
	return Validate(b.cfg, b.path)
}

// ValidateReload checks a reloaded configuration before it is committed: the
// config module rejects the whole reload when any module's section fails to
// load or validate, so a bad edit never becomes the live config.
func (b Base[C]) ValidateReload(k *koanf.Koanf) error {
	cfg := deepCopy(b.code)
	if err := UnmarshalKoanf(&cfg, k, b.path); err != nil {
		return err
	}

	return Validate(&cfg, b.path)
}

// DefaultConfig returns the config as set in code, before any configuration
// source was loaded over it.
func (b Base[C]) DefaultConfig() any {
	return deepCopy(b.code)
}

// CodeConfig is DefaultConfig with its static type, for a module that rebuilds
// its config on hot reload: starting from it keeps what code set.
func (b Base[C]) CodeConfig() C { //nolint:ireturn
	return deepCopy(b.code)
}

// DescribeConfig returns the config as it would be after loading from k,
// without changing the module.
func (b Base[C]) DescribeConfig(k *koanf.Koanf) (any, error) {
	cfg := deepCopy(b.code)
	err := UnmarshalKoanf(&cfg, k, b.path)
	return cfg, err
}

// ConfigChanges lists the keys under this instance's path whose value differs
// between two loads. A change is Reloadable when its field, or a block it sits
// in, is tagged reload:"true"; whether the module applies it also depends on
// the module implementing lakta.HotReloadable.
func (b Base[C]) ConfigChanges(previous, current *koanf.Koanf) []lakta.ConfigChange {
	before, after := previous.Cut(b.path).All(), current.Cut(b.path).All()

	keys := make([]string, 0, len(after))
	for key := range after {
		keys = append(keys, key)
	}
	for key := range before {
		if _, ok := after[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)

	var changes []lakta.ConfigChange
	for _, key := range keys {
		if reflect.DeepEqual(before[key], after[key]) {
			continue
		}
		changes = append(changes, lakta.ConfigChange{
			Key:        b.path + "." + key,
			Reloadable: reloadableAt(reflect.TypeFor[C](), strings.Split(key, ".")),
		})
	}

	return changes
}

// reloadableAt reports whether the field at path, or any block on the way to
// it, carries reload:"true".
func reloadableAt(t reflect.Type, path []string) bool {
	for len(path) > 0 {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}

		switch t.Kind() {
		case reflect.Map, reflect.Slice, reflect.Array:
			t, path = t.Elem(), path[1:]
			continue
		case reflect.Struct:
		default:
			return false
		}

		found := false
		for f := range t.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
			if name != path[0] {
				continue
			}
			if f.Tag.Get("reload") == "true" {
				return true
			}
			t, path, found = f.Type, path[1:], true

			break
		}
		if !found {
			return false
		}
	}

	return false
}

// deepCopy copies v so that the maps, slices and pointed-to values of its
// config-backed fields are not shared with the original: loading config into
// one must not alter the other. Code-only fields (koanf:"-" or untagged) keep
// sharing what they point to; they hold library objects such as TLS configs
// that config loading never touches and that must not be copied by value.
func deepCopy[T any](v T) T { //nolint:ireturn
	out := reflect.New(reflect.TypeFor[T]()).Elem()
	copyValue(out, reflect.ValueOf(&v).Elem())

	result, _ := out.Interface().(T)

	return result
}

func copyValue(dst, src reflect.Value) {
	switch src.Kind() {
	case reflect.Pointer:
		if src.IsNil() {
			return
		}
		dst.Set(reflect.New(src.Type().Elem()))
		copyValue(dst.Elem(), src.Elem())
	case reflect.Map:
		if src.IsNil() {
			return
		}
		dst.Set(reflect.MakeMapWithSize(src.Type(), src.Len()))
		for _, key := range src.MapKeys() {
			elem := reflect.New(src.Type().Elem()).Elem()
			copyValue(elem, src.MapIndex(key))
			dst.SetMapIndex(key, elem)
		}
	case reflect.Slice:
		if src.IsNil() {
			return
		}
		dst.Set(reflect.MakeSlice(src.Type(), src.Len(), src.Len()))
		for i := range src.Len() {
			copyValue(dst.Index(i), src.Index(i))
		}
	case reflect.Struct:
		// Set first so every field comes along, then deepen the config-backed ones.
		dst.Set(src)

		t := src.Type()
		for i := range t.NumField() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("koanf"), ",")
			if name != "" && name != "-" && dst.Field(i).CanSet() {
				copyValue(dst.Field(i), src.Field(i))
			}
		}
	default:
		dst.Set(src)
	}
}
