package config

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// NativeKey is the config key and the struct tag of a native block.
const NativeKey = "native"

// Native is the block of a module's configuration that sets fields of T, the
// config struct of the library the module wraps, so that a setting the module
// has no key of its own for needs no Go code:
//
//	type Config struct {
//		ReadTimeout time.Duration               `koanf:"read_timeout" native:"ReadTimeout"`
//		Native      config.Native[fiber.Config] `koanf:"native"`
//	}
//
// The block is always declared under the key "native". A module that builds
// several library structs declares a struct there instead, with one Native
// per part under a fixed key (native.client, native.worker).
//
// Its keys are the snake_case names of T's exported fields, through nested
// structs and pointers to structs; the fields of an embedded struct are keys of
// the struct that embeds it. Only plain data is a key: booleans, numbers,
// strings and durations, named types and pointers of those, and slices and
// string-keyed maps of them. Functions, interfaces and channels stay code-only.
// Loading is as strict as for the module's own keys: an unknown key and a value
// of the wrong type are errors.
//
// Every setting has one place. A key of the module that already sets a library
// field names that Go field in a `native` tag ("ReadTimeout", nested
// "ConnConfig.Host", in a part "client.HostPort"), which takes the field out of
// the block; the same tag on the Native field takes out the fields the module
// sets in code. CheckNative verifies the tags in a test of the module.
//
// A default for a native key is set in NewDefaultConfig with NewNative; a key
// without one is left to the library.
//
// Where the library exports its struct as an alias of an internal type, a
// `type:"client.Options"` tag on the Native field gives the generated reference
// the public name; reflection alone would print the internal one.
//
// Only a library configured through a struct can be reached this way. gRPC and
// OpenTelemetry take functional options, which have no fields to name, so
// their modules have no native block.
type Native[T any] struct {
	// values holds the keys that are set, nested like the configuration, each
	// value already of its field's type. It is replaced, never changed in
	// place: copies of a config share it.
	values map[string]any
}

// NewNative returns a block in which the non-zero plain-data fields of defaults
// are set: the module's defaults for the library, which configuration is loaded
// over.
func NewNative[T any](defaults T) Native[T] {
	v := reflect.ValueOf(&defaults).Elem()

	return Native[T]{values: nativeValues(v, nativeFields(v.Type(), nil))}
}

// Apply sets the fields of dst that have a key set in the block and leaves
// every other field as it is. The entries of a map are added to those dst
// already has.
func (n Native[T]) Apply(dst *T) {
	v := reflect.ValueOf(dst).Elem()
	applyNative(v, nativeFields(v.Type(), nil), n.values)
}

// Values returns the keys that are set, nested like the configuration. It must
// not be modified.
func (n Native[T]) Values() map[string]any {
	return n.values
}

func (n Native[T]) nativeTarget() reflect.Type {
	return reflect.TypeFor[T]()
}

func (n Native[T]) withValues(values map[string]any) any {
	n.values = values
	return n
}

// nativeBlock is Native[T] for any T.
type nativeBlock interface {
	Values() map[string]any
	nativeTarget() reflect.Type
	withValues(values map[string]any) any
}

// NativeField is one key of a native block: a field of the library struct.
type NativeField struct {
	// Key is the snake_case config key of the Go field Name, which Owner
	// declares: the library struct itself or a struct it embeds.
	Key   string
	Name  string
	Owner reflect.Type
	Type  reflect.Type
	// Fields are the keys of a nested struct; a value has none.
	Fields []NativeField

	index []int
}

// NativeSpec is one native block of a config struct.
type NativeSpec struct {
	// Key is the block's key in the config struct: "native", or
	// "native.<part>" in a module that builds several library structs.
	Key string
	// Target is the library struct the block configures.
	Target reflect.Type
	// Fields are the keys the block accepts.
	Fields []NativeField

	index []int
}

// NativeSpecs lists the native blocks a config struct declares, for tools that
// document them. Library fields the config reserves for its own keys are left
// out.
func NativeSpecs(root reflect.Type) []NativeSpec {
	specs, _ := nativeSpecs(root)
	reserved := nativeReserved(root)

	for i := range specs {
		specs[i].Fields = withoutReserved(specs[i].Fields, nativeScope(specs[i].Key), reserved)
	}

	return specs
}

// CheckNative reports mistakes in the native blocks of a config: a block
// outside the "native" key, a `native` tag naming a library field that does not
// exist, and a default set for a field the config reserves. A module calls it
// from a test with its default config, so that a library upgrade which renames
// a reserved field fails that test.
func CheckNative(cfg any) error {
	v := reflect.ValueOf(cfg)
	for v.Kind() == reflect.Pointer {
		v = v.Elem()
	}

	root := v.Type()

	specs, err := nativeSpecs(root)
	if err != nil {
		return err
	}

	var problems []error

	reserved := nativeReserved(root)
	for _, path := range slices.Sorted(maps.Keys(reserved)) {
		if !slices.ContainsFunc(specs, func(s NativeSpec) bool { return s.has(path) }) {
			problems = append(problems, oops.Errorf("%s: native tag names %s, which is not a key of a native block", root, path))
		}
	}

	for _, spec := range specs {
		block, _ := v.FieldByIndex(spec.index).Interface().(nativeBlock)
		for _, key := range setKeys(block.Values(), nativeScope(spec.Key)) {
			if _, taken := reserved[key]; taken {
				problems = append(problems, oops.Errorf("%s: %s.%s has a default but is reserved", root, NativeKey, key))
			}
		}
	}

	return errors.Join(problems...)
}

// has reports whether path, a key path under "native", is a key of the block.
func (s NativeSpec) has(path string) bool {
	scope := nativeScope(s.Key)
	if !strings.HasPrefix(path, scope) {
		return false
	}

	fields := s.Fields
	segments := strings.Split(strings.TrimPrefix(path, scope), ".")

	for i, segment := range segments {
		at := slices.IndexFunc(fields, func(f NativeField) bool { return f.Key == segment })
		if at < 0 {
			return false
		}
		if i < len(segments)-1 {
			fields = fields[at].Fields
		}
	}

	return true
}

// nativeScope turns a block's key into the prefix of its keys under "native":
// "" for the block itself, "client." for the part native.client.
func nativeScope(specKey string) string {
	if part, found := strings.CutPrefix(specKey, NativeKey+"."); found {
		return part + "."
	}

	return ""
}

// setKeys lists the dotted keys set in values, blocks included.
func setKeys(values map[string]any, prefix string) []string {
	var keys []string
	for key, value := range values {
		keys = append(keys, prefix+key)
		if sub, ok := value.(map[string]any); ok {
			keys = append(keys, setKeys(sub, prefix+key+".")...)
		}
	}

	return keys
}

// nativeSpecs finds the native blocks of a config struct: the field keyed
// "native", or the Native fields of the struct declared there.
func nativeSpecs(root reflect.Type) ([]NativeSpec, error) {
	if root.Kind() != reflect.Struct {
		return nil, nil
	}

	var specs []NativeSpec

	for f := range root.Fields() {
		key := koanfName(f)
		target, isBlock := nativeTargetOf(f.Type)

		switch {
		case isBlock && key != NativeKey:
			return nil, oops.Errorf("%s.%s: a config.Native block must have the key %q", root, f.Name, NativeKey)
		case isBlock:
			specs = append(specs, NativeSpec{Key: key, Target: target, Fields: nativeFields(target, nil), index: f.Index})
		case key == NativeKey && f.Type.Kind() == reflect.Struct:
			for part := range f.Type.Fields() {
				partTarget, ok := nativeTargetOf(part.Type)
				if !ok || koanfName(part) == "" {
					return nil, oops.Errorf("%s.%s: every field of a native block must be a keyed config.Native", f.Type, part.Name)
				}

				specs = append(specs, NativeSpec{
					Key:    key + "." + koanfName(part),
					Target: partTarget,
					Fields: nativeFields(partTarget, nil),
					index:  append(slices.Clone(f.Index), part.Index...),
				})
			}
		case key != "" && holdsNative(f.Type, nil):
			// Nothing would load it there, and nothing would say so.
			return nil, oops.Errorf("%s.%s: a config.Native block is loaded only under the key %q of the config itself", root, f.Name, NativeKey)
		default:
		}
	}

	return specs, nil
}

// holdsNative reports whether a native block is declared anywhere in the
// config keys of t.
func holdsNative(t reflect.Type, parents []reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return holdsNative(t.Elem(), parents)
	case reflect.Struct:
	default:
		return false
	}

	if _, isBlock := nativeTargetOf(t); isBlock || slices.Contains(parents, t) {
		return isBlock
	}

	parents = append(slices.Clip(parents), t)
	for f := range t.Fields() {
		if koanfName(f) != "" && holdsNative(f.Type, parents) {
			return true
		}
	}

	return false
}

func nativeTargetOf(t reflect.Type) (reflect.Type, bool) {
	if !t.Implements(reflect.TypeFor[nativeBlock]()) {
		return nil, false
	}

	block, _ := reflect.Zero(t).Interface().(nativeBlock)

	return block.nativeTarget(), true
}

// koanfName returns the config key of a field, or "" when it has none.
func koanfName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
	if name == "-" || !f.IsExported() {
		return ""
	}

	return name
}

// nativeReserved maps each key path under "native" that the config keeps out
// of its native blocks to the config key that sets the library field instead,
// or to "" where the module sets it in code.
func nativeReserved(root reflect.Type) map[string]string {
	reserved := map[string]string{}
	if root.Kind() != reflect.Struct {
		return reserved
	}

	reserve := func(f reflect.StructField, scope, owner string) {
		tag := f.Tag.Get(NativeKey)
		if tag == "" {
			return
		}
		for path := range strings.SplitSeq(tag, ",") {
			segments := strings.Split(path, ".")
			for i := range segments {
				segments[i] = snakeCase(segments[i])
			}
			reserved[scope+strings.Join(segments, ".")] = owner
		}
	}

	for f := range root.Fields() {
		key := koanfName(f)
		if key != NativeKey {
			reserve(f, "", key)
			continue
		}

		reserve(f, "", "")
		if _, isBlock := nativeTargetOf(f.Type); !isBlock && f.Type.Kind() == reflect.Struct {
			for part := range f.Type.Fields() {
				reserve(part, koanfName(part)+".", "")
			}
		}
	}

	return reserved
}

func withoutReserved(fields []NativeField, prefix string, reserved map[string]string) []NativeField {
	var kept []NativeField

	for _, f := range fields {
		if _, taken := reserved[prefix+f.Key]; taken {
			continue
		}

		if len(f.Fields) > 0 {
			f.Fields = withoutReserved(f.Fields, prefix+f.Key+".", reserved)
			if len(f.Fields) == 0 {
				continue
			}
		}

		kept = append(kept, f)
	}

	return kept
}

// nativeFields lists the plain-data fields of a library struct. parents stops
// a struct that contains itself.
func nativeFields(t reflect.Type, parents []reflect.Type) []NativeField {
	if t.Kind() != reflect.Struct || slices.Contains(parents, t) {
		return nil
	}

	parents = append(slices.Clip(parents), t)

	var fields []NativeField

	for _, f := range reflect.VisibleFields(t) {
		owner, settable := fieldOwner(t, f.Index)
		block := structOf(f.Type)

		// An embedded struct is not a key of its own: its fields are listed
		// as fields of t.
		if !settable || (f.Anonymous && block != nil) {
			continue
		}

		field := NativeField{Key: snakeCase(f.Name), Name: f.Name, Owner: owner, Type: f.Type, index: f.Index}
		if slices.ContainsFunc(fields, func(other NativeField) bool { return other.Key == field.Key }) {
			continue
		}

		switch {
		case nativeLeaf(f.Type):
		case block != nil:
			if field.Fields = nativeFields(block, parents); len(field.Fields) == 0 {
				continue
			}
		default:
			continue
		}

		fields = append(fields, field)
	}

	return fields
}

// fieldOwner returns the struct that declares the field at index, and whether
// the field can be set: it and every embedded struct on the way are exported.
func fieldOwner(t reflect.Type, index []int) (reflect.Type, bool) {
	for i, at := range index {
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}

		f := t.Field(at)
		if !f.IsExported() {
			return nil, false
		}
		if i < len(index)-1 {
			t = f.Type
		}
	}

	return t, true
}

func structOf(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}

	return t
}

func nativeLeaf(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice:
		return nativeScalar(t.Elem())
	case reflect.Map:
		return t.Key().Kind() == reflect.String && nativeScalar(t.Elem())
	default:
		return nativeScalar(t)
	}
}

func nativeScalar(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// snakeCase turns a Go field name into its config key: ReadTimeout is
// read_timeout, EnableIPValidation is enable_ip_validation.
func snakeCase(name string) string {
	runes := []rune(name)

	var b strings.Builder

	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) {
			prev := runes[i-1]
			endsAcronym := unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1])

			if unicode.IsLower(prev) || unicode.IsDigit(prev) || endsAcronym {
				b.WriteByte('_')
			}
		}

		b.WriteRune(unicode.ToLower(r))
	}

	return b.String()
}

// nativeValues collects the non-zero fields of v, a library struct.
func nativeValues(v reflect.Value, fields []NativeField) map[string]any {
	var values map[string]any

	for _, f := range fields {
		field, err := v.FieldByIndexErr(f.index)
		if err != nil || field.IsZero() {
			continue
		}

		value := field.Interface()

		if len(f.Fields) > 0 {
			sub := nativeValues(reflect.Indirect(field), f.Fields)
			if sub == nil {
				continue
			}
			value = sub
		}

		if values == nil {
			values = map[string]any{}
		}
		values[f.Key] = value
	}

	return values
}

func applyNative(dst reflect.Value, fields []NativeField, values map[string]any) {
	for _, f := range fields {
		value, ok := values[f.Key]
		if !ok {
			continue
		}

		field := dst
		for _, at := range f.index {
			field = allocated(field).Field(at)
		}

		if len(f.Fields) > 0 {
			sub, _ := value.(map[string]any)
			applyNative(allocated(field), f.Fields, sub)

			continue
		}

		field.Set(detached(field, reflect.ValueOf(value)))
	}
}

// allocated returns the struct behind v, allocating it when v is a nil pointer.
func allocated(v reflect.Value) reflect.Value {
	if v.Kind() != reflect.Pointer {
		return v
	}
	if v.IsNil() {
		v.Set(reflect.New(v.Type().Elem()))
	}

	return v.Elem()
}

// detached copies value so that the struct it is set on shares no memory with
// the block; a map keeps the entries current already has.
func detached(current, value reflect.Value) reflect.Value {
	switch value.Kind() {
	case reflect.Map:
		merged := reflect.MakeMapWithSize(value.Type(), current.Len()+value.Len())
		for _, m := range []reflect.Value{current, value} {
			for iter := m.MapRange(); iter.Next(); {
				merged.SetMapIndex(iter.Key(), iter.Value())
			}
		}

		return merged
	case reflect.Slice:
		return reflect.AppendSlice(reflect.MakeSlice(value.Type(), 0, value.Len()), value)
	case reflect.Pointer:
		copied := reflect.New(value.Type().Elem())
		copied.Elem().Set(value.Elem())

		return copied
	default:
		return value
	}
}

// nativeLoad is one load of a config's native blocks.
type nativeLoad struct {
	path     string
	reserved map[string]string
	// unknown collects the keys no library field answers to, relative to
	// path, for UnmarshalKoanf to report with the config's own unknown keys.
	unknown  []string
	problems []error
}

// loadNative fills the native blocks of cfg, a config struct, from the
// configuration at path. Keys that are set replace their defaults one by one.
func loadNative(cfg reflect.Value, k *koanf.Koanf, path string) ([]string, error) {
	specs, err := nativeSpecs(cfg.Type())
	if err != nil {
		return nil, err
	}

	load := nativeLoad{path: path, reserved: nativeReserved(cfg.Type())}

	for _, spec := range specs {
		raw := k.Get(load.full(spec.Key))
		if raw == nil {
			continue
		}

		field := cfg.FieldByIndex(spec.index)
		block, _ := field.Interface().(nativeBlock)
		field.Set(reflect.ValueOf(block.withValues(load.block(spec.Fields, block.Values(), raw, spec.Key))))
	}

	if len(load.problems) > 0 {
		return load.unknown, oops.With("path", path).Wrapf(errors.Join(load.problems...), "invalid config")
	}

	return load.unknown, nil
}

func (l *nativeLoad) full(key string) string {
	if l.path == "" {
		return key
	}

	return l.path + "." + key
}

// block lays the keys of raw over values, the ones already set. key is the
// block's key relative to the config path.
func (l *nativeLoad) block(fields []NativeField, values map[string]any, raw any, key string) map[string]any {
	in, ok := raw.(map[string]any)
	if !ok {
		l.problems = append(l.problems, fmt.Errorf("key %s must hold keys of its own, got %T", l.full(key), raw)) //nolint:err113 // names the key
		return values
	}

	merged := make(map[string]any, len(values)+len(in))
	maps.Copy(merged, values)

	for _, name := range slices.Sorted(maps.Keys(in)) {
		child := key + "." + name

		at := slices.IndexFunc(fields, func(f NativeField) bool { return f.Key == name })
		if at < 0 {
			l.unknown = append(l.unknown, child)
			continue
		}

		if owner, taken := l.reserved[strings.TrimPrefix(child, NativeKey+".")]; taken {
			l.problems = append(l.problems, l.reservedError(child, owner))
			continue
		}

		f := fields[at]

		switch {
		case in[name] == nil:
		case len(f.Fields) > 0:
			sub, _ := merged[name].(map[string]any)
			merged[name] = l.block(f.Fields, sub, in[name], child)
		default:
			value, err := decodeNative(f.Type, in[name], l.full(child))
			if err != nil {
				l.problems = append(l.problems, err)
				continue
			}
			merged[name] = value
		}
	}

	return merged
}

func (l *nativeLoad) reservedError(key, owner string) error {
	if owner == "" {
		return fmt.Errorf("key %s cannot be set: the module sets that field itself", l.full(key)) //nolint:err113 // names the key
	}

	return fmt.Errorf("key %s cannot be set in the native block: use %s", l.full(key), l.full(owner)) //nolint:err113 // names both keys
}

// decodeNative converts a configuration value to a library field's type, with
// the conversions the module's own keys get ("30s", "true", "8080").
func decodeNative(t reflect.Type, raw any, key string) (any, error) {
	out := reflect.New(t)

	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		DecodeHook:       mapstructure.StringToTimeDurationHookFunc(),
		Result:           out.Interface(),
		WeaklyTypedInput: true,
	})
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build decoder for key %s", key)
	}

	// mapstructure's own message names Go types and no key.
	if err := decoder.Decode(raw); err != nil {
		return nil, fmt.Errorf("key %s must be of type %s, got %#v", key, nativeTypeName(t), raw) //nolint:err113 // names the key
	}

	return out.Elem().Interface(), nil
}

// nativeTypeName names a field's type the way a value is written for it.
func nativeTypeName(t reflect.Type) string {
	switch {
	case t == reflect.TypeFor[time.Duration]():
		return "duration"
	case t.Kind() == reflect.Pointer:
		return nativeTypeName(t.Elem())
	case t.Kind() == reflect.Slice:
		return "[]" + nativeTypeName(t.Elem())
	case t.Kind() == reflect.Map:
		return "map[string]" + nativeTypeName(t.Elem())
	default:
		return t.Kind().String()
	}
}

// keepNative is the decode hook that leaves a native block to loadNative:
// mapstructure would find no field for any of its keys.
func keepNative(from, to reflect.Value) (any, error) {
	if _, isBlock := nativeTargetOf(to.Type()); isBlock {
		return to.Interface(), nil
	}

	return from.Interface(), nil
}

// nativeKeysAt returns the keys valid under path when it leads into a native
// block of root.
func nativeKeysAt(root reflect.Type, path []string) ([]string, bool) {
	at := strings.Join(path, ".") + "."

	for _, spec := range NativeSpecs(root) {
		rest, inside := strings.CutPrefix(at, spec.Key+".")
		if !inside {
			continue
		}

		fields := spec.Fields
		for segment := range strings.SplitSeq(strings.TrimSuffix(rest, "."), ".") {
			if segment == "" {
				break
			}

			next := slices.IndexFunc(fields, func(f NativeField) bool { return f.Key == segment })
			if next < 0 {
				return nil, true
			}
			fields = fields[next].Fields
		}

		keys := make([]string, len(fields))
		for i, f := range fields {
			keys[i] = f.Key
		}
		slices.Sort(keys)

		return keys, true
	}

	return nil, false
}
