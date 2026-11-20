package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/samber/oops"
)

// Validate checks cfg against its struct tags and its own rules:
//
//   - required:"true" — the field must not be its zero value;
//   - enum:"a,b,c" — a non-empty value must be one of the listed ones;
//   - a Validate() error method on the struct (or any nested one) for rules
//     tags cannot express, such as "required when enabled".
//
// path prefixes the keys in the reported problems. Every problem is reported,
// not just the first.
func Validate(cfg any, path string) error {
	var problems []error

	validateValue(reflect.ValueOf(cfg), path, &problems)

	if len(problems) == 0 {
		return nil
	}

	return oops.With("path", path).Wrapf(errors.Join(problems...), "invalid config")
}

func validateValue(v reflect.Value, path string, problems *[]error) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}

	switch v.Kind() {
	case reflect.Map:
		for _, key := range v.MapKeys() {
			validateValue(v.MapIndex(key), fmt.Sprintf("%s.%v", path, key.Interface()), problems)
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			validateValue(v.Index(i), fmt.Sprintf("%s.%d", path, i), problems)
		}
	case reflect.Struct:
		validateStruct(v, path, problems)
	default:
	}
}

func validateStruct(v reflect.Value, path string, problems *[]error) {
	t := v.Type()

	for i := range t.NumField() {
		f := t.Field(i)

		name, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
		if !f.IsExported() || name == "-" || name == "" {
			continue
		}

		key := path + "." + name
		field := v.Field(i)

		if f.Tag.Get("required") == "true" && field.IsZero() {
			*problems = append(*problems, fmt.Errorf("%s is required", key)) //nolint:err113 // one-off message naming the key
		}

		if enum := f.Tag.Get("enum"); enum != "" && field.Kind() == reflect.String && field.String() != "" {
			if allowed := strings.Split(enum, ","); !slices.Contains(allowed, field.String()) {
				*problems = append(*problems, //nolint:err113 // one-off message naming the key
					fmt.Errorf("%s must be one of %s, got %q", key, strings.Join(allowed, ", "), field.String()))
			}
		}

		validateValue(field, key, problems)
	}

	// Validate may have a pointer receiver, and a struct read out of a map is
	// not addressable, so such a value is checked through a copy.
	var target reflect.Value
	if v.CanAddr() {
		target = v.Addr()
	} else {
		target = reflect.New(t)
		target.Elem().Set(v)
	}

	if validatable, ok := target.Interface().(Validatable); ok {
		if err := validatable.Validate(); err != nil {
			*problems = append(*problems, fmt.Errorf("%s: %w", path, err))
		}
	}
}
