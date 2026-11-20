package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// UnmarshalKoanf loads the configuration at path into c. A key under path that
// c has no field for is an error naming the key and the closest valid one,
// because a misspelled key would otherwise leave its default in place silently.
func UnmarshalKoanf[C any](c *C, k *koanf.Koanf, path string) error {
	var meta mapstructure.Metadata

	err := k.UnmarshalWithConf(path, c, koanf.UnmarshalConf{DecoderConfig: &mapstructure.DecoderConfig{
		// Same hooks koanf applies by default; set here only to attach Metadata.
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(),
			mapstructure.TextUnmarshallerHookFunc(),
			keepNative,
		),
		Metadata:         &meta,
		WeaklyTypedInput: true,
	}})
	if err != nil {
		return oops.Wrapf(err, "failed to load config from koanf at path %s", path)
	}

	normalizeEnums(reflect.ValueOf(c).Elem())

	// mapstructure writes map and slice elements as caches[users]; config
	// keys are dotted.
	dotted := strings.NewReplacer("[", ".", "]", "")

	nativeUnknown, nativeErr := loadNative(reflect.ValueOf(c).Elem(), k, path)

	unknown := make([]string, 0, len(meta.Unused)+len(nativeUnknown))
	for _, key := range meta.Unused {
		unknown = append(unknown, dotted.Replace(key))
	}
	unknown = append(unknown, nativeUnknown...)

	if len(unknown) == 0 {
		return nativeErr
	}

	problems := make([]string, len(unknown))
	for i, key := range unknown {
		problems[i] = describeUnknownKey(reflect.TypeFor[C](), path, key)
	}

	slices.Sort(problems)

	err = oops.With("path", path).With("keys", unknown).Errorf("unknown config %s", strings.Join(problems, "; "))
	if nativeErr != nil {
		return errors.Join(err, nativeErr)
	}

	return err
}

func describeUnknownKey(t reflect.Type, path, key string) string {
	segments := strings.Split(key, ".")
	parent, leaf := segments[:len(segments)-1], segments[len(segments)-1]

	full := key
	if path != "" {
		full = path + "." + key
	}

	if suggestion := closest(leaf, keysAt(t, parent)); suggestion != "" {
		return fmt.Sprintf("key %s (did you mean %q?)", full, suggestion)
	}

	return "key " + full
}

// keysAt returns the koanf keys valid under the given path inside t, walking
// through pointers and treating one path segment as the name or index of a map
// or slice element.
func keysAt(t reflect.Type, path []string) []string {
	if keys, inNative := nativeKeysAt(t, path); inNative {
		return keys
	}

	for {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}

		switch t.Kind() {
		case reflect.Map, reflect.Slice, reflect.Array:
			if len(path) == 0 {
				return nil
			}
			t, path = t.Elem(), path[1:]

			continue
		case reflect.Struct:
		default:
			return nil
		}

		fields := koanfFields(t)
		if len(path) == 0 {
			return slices.Sorted(mapKeys(fields))
		}

		next, ok := fields[path[0]]
		if !ok {
			return nil
		}
		t, path = next, path[1:]
	}
}

func koanfFields(t reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, t.NumField())

	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
		if name == "" || name == "-" || !f.IsExported() {
			continue
		}
		fields[name] = f.Type
	}

	return fields
}

func mapKeys(m map[string]reflect.Type) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// closest returns the candidate within a small edit distance of key, or "".
func closest(key string, candidates []string) string {
	const maxDistance = 2

	best, bestDistance := "", maxDistance+1
	for _, c := range candidates {
		if d := editDistance(key, c); d < bestDistance {
			best, bestDistance = c, d
		}
	}

	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}

	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i

		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}

		prev = cur
	}

	return prev[len(b)]
}

// normalizeEnums rewrites enum-tagged strings that match an allowed value in a
// different case to that value's spelling, so LEVEL=INFO loads as "info" and
// modules only ever see the canonical form.
func normalizeEnums(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			normalizeEnums(v.Elem())
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			normalizeEnums(v.Index(i))
		}
	case reflect.Map:
		// Map elements are not addressable: normalize a copy and store it back.
		for _, key := range v.MapKeys() {
			elem := reflect.New(v.Type().Elem()).Elem()
			elem.Set(v.MapIndex(key))
			normalizeEnums(elem)
			v.SetMapIndex(key, elem)
		}
	case reflect.Struct:
		t := v.Type()
		for i := range t.NumField() {
			field := v.Field(i)
			if !field.CanSet() {
				continue
			}

			if enum := t.Field(i).Tag.Get("enum"); enum != "" && field.Kind() == reflect.String {
				for allowed := range strings.SplitSeq(enum, ",") {
					if strings.EqualFold(allowed, field.String()) {
						field.SetString(allowed)
						break
					}
				}

				continue
			}

			normalizeEnums(field)
		}
	default:
	}
}
