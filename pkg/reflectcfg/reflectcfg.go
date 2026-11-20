// Package reflectcfg reflects config structs into one documentation tree and
// emits it as the YAML docgen output, a Draft 2020-12 JSON Schema, or the
// describe-mode listing. It is the reflection source behind lakta's own
// `docgen`, and the public API for downstream services: pair each registered
// module (or config.Bind binding) with its default config via FromModule, then
// Reflect + EncodeYAML/EncodeSchema.
package reflectcfg

import (
	"encoding"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"gopkg.in/yaml.v3"
)

const (
	yamlIndent = 2
	// tagValueTrue is the "true" literal used by the code_only, required,
	// secret and reload tags.
	tagValueTrue = "true"
	// configPathSegments is the segment count of a module config path:
	// modules.<category>.<type>.<instance>.
	configPathSegments = 4
	// modulesRoot is the first segment of every module config path.
	modulesRoot = "modules"
	// envPrefix starts every environment variable name.
	envPrefix = "LAKTA_"
	// optionPrefix names the option of a code_only:"true" field: With<Field>.
	optionPrefix = "With"

	// MapKeyPlaceholder is the key of the level a user names themselves: a
	// module instance, or an entry of a map of config structs.
	MapKeyPlaceholder = "<name>"
	// SliceItemKey is the key of the item level of a slice of config structs.
	SliceItemKey = "[]"
)

// Output is the root doc tree.
type Output struct {
	Modules []ModuleDoc `yaml:"modules"`
}

// ModuleDoc describes the config surface loaded from one path. Category and
// Type are set for a module ("modules.<category>.<type>.<name>") and empty for
// config bound at any other path, as config.Bind does.
type ModuleDoc struct {
	Category    string        `yaml:"category,omitempty"`
	Type        string        `yaml:"type,omitempty"`
	Package     string        `yaml:"package"`
	ConfigPath  string        `yaml:"configPath"`
	Description string        `yaml:"description,omitempty"`
	Fields      []FieldDoc    `yaml:"fields,omitempty"`
	CodeOnly    []CodeOnlyDoc `yaml:"codeOnly,omitempty"`
}

// FieldDoc is one config key, nested the way it is written in YAML. A scalar
// field carries Default, Enum and EnvVar; a nested struct carries its keys in
// Fields. A map or slice of config structs has exactly one child, keyed
// MapKeyPlaceholder or SliceItemKey, that stands for the element level:
//
//	caches:          key: caches
//	  <name>:          key: <name>
//	    max_size: 0      key: max_size
//
// EnvVar is empty where no environment variable can set the key (slice items).
// Reloadable marks a key that is applied on a config reload without a restart:
// its field, or a block it sits in, is tagged reload:"true".
//
// Native marks a config.Native block: its keys are the fields of the library
// struct named by Type. A key in it without a Default is left to the library,
// which applies its own.
type FieldDoc struct {
	Key         string     `yaml:"key"`
	Type        string     `yaml:"type"`
	Default     string     `yaml:"default,omitempty"`
	Enum        string     `yaml:"enum,omitempty"`
	Required    bool       `yaml:"required,omitempty"`
	Secret      bool       `yaml:"secret,omitempty"`
	Reloadable  bool       `yaml:"reloadable,omitempty"`
	Native      bool       `yaml:"native,omitempty"`
	EnvVar      string     `yaml:"envVar,omitempty"`
	Description string     `yaml:"description,omitempty"`
	Fields      []FieldDoc `yaml:"fields,omitempty"`
}

// CodeOnlyDoc is an option that exists only in Go code (a koanf:"-" field
// tagged code_only); excluded from the schema. Type is what the option takes.
type CodeOnlyDoc struct {
	Option      string `yaml:"option"`
	Type        string `yaml:"type"`
	Description string `yaml:"description,omitempty"`
}

// Entry pairs a default config value with the koanf path it is loaded from.
type Entry struct {
	// Path is the config path. In a module path
	// ("modules.<category>.<type>.<instance>") the instance segment is
	// documented as "<name>"; any other path, such as the "app" of
	// config.Bind[T]("app"), is documented as given. An empty path falls back
	// to a module path inferred from the config's package.
	Path   string
	Config any
}

// FromModule builds an Entry from anything that declares a ConfigPath() — a
// module or a config.Bind binding — and its default config value:
//
//	reflectcfg.FromModule(server.NewModule(), server.NewDefaultConfig())
//	reflectcfg.FromModule(config.Bind[AppConfig]("app"), AppConfig{MaxItems: 100})
func FromModule(mod interface{ ConfigPath() string }, cfg any) Entry {
	return Entry{Path: mod.ConfigPath(), Config: cfg}
}

// Reflect walks the default config values into the doc tree. Descriptions come
// from the doc comments in the configs' Go source, when it can be found.
func Reflect(entries []Entry) Output {
	configs := make([]any, len(entries))
	for i, e := range entries {
		configs[i] = e.Config
	}

	src := readSource(configs)
	r := reflector{docs: src.docs, options: src.options}

	var out Output
	for _, e := range entries {
		out.Modules = append(out.Modules, r.module(e))
	}
	return out
}

// EncodeYAML writes the doc tree as YAML (the current docgen behavior).
func EncodeYAML(w io.Writer, out Output) error {
	return encodeYAML(w, out)
}

func encodeYAML(w io.Writer, out any) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(yamlIndent)
	if err := enc.Encode(out); err != nil {
		return fmt.Errorf("failed to encode yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("failed to close yaml encoder: %w", err)
	}
	return nil
}

// reflector builds the one tree every output is rendered from.
type reflector struct {
	docs Descriptions
	// options holds the option functions declared per package; a package
	// that is absent had no readable source.
	options map[string]map[string]optionFunc
	// concrete keeps paths and collection elements as they are (describe
	// mode) instead of documenting them with placeholders.
	concrete bool
	// natives are the native blocks of the config being documented.
	natives []config.NativeSpec
}

func (r reflector) module(e Entry) ModuleDoc {
	t, v := configValue(e.Config)
	if t == nil || t.Kind() != reflect.Struct {
		return ModuleDoc{ConfigPath: e.Path}
	}

	category, modType, configPath := r.configPath(e.Path, t.PkgPath())
	r.natives = config.NativeSpecs(t)

	return ModuleDoc{
		Category:    category,
		Type:        modType,
		Package:     t.PkgPath(),
		ConfigPath:  configPath,
		Description: r.docs.typeDoc(t),
		Fields:      r.structFields(t, v, configPath, false, nil),
		CodeOnly:    r.codeOnly(t),
	}
}

// configPath resolves an entry's path into the documented one, plus the
// category and type of a module path.
func (r reflector) configPath(path, pkgPath string) (string, string, string) {
	parts := strings.Split(path, ".")
	isModule := len(parts) == configPathSegments && parts[0] == modulesRoot

	switch {
	case isModule && r.concrete:
		return parts[1], parts[2], path
	case isModule:
		parts[3] = MapKeyPlaceholder
		return parts[1], parts[2], strings.Join(parts, ".")
	case path != "":
		return "", "", path
	default:
		category, modType := inferCategoryAndType(pkgPath)
		return category, modType, strings.Join([]string{modulesRoot, category, modType, MapKeyPlaceholder}, ".")
	}
}

// structFields documents the koanf-tagged fields of st. path is the dotted
// key of st itself and names the env var of each field; it is empty where
// env vars cannot reach (inside slice items). reloadable is inherited from an
// enclosing reload:"true" block. parents guards against self-referential
// config types.
func (r reflector) structFields(st reflect.Type, sv reflect.Value, path string, reloadable bool, parents []reflect.Type) []FieldDoc {
	parents = append(slices.Clip(parents), st)

	var fields []FieldDoc
	for i := range st.NumField() {
		f := st.Field(i)
		key := koanfKey(f)
		if key == "" {
			continue
		}

		fd := FieldDoc{
			Key:         key,
			Type:        formatType(f.Type),
			Required:    f.Tag.Get("required") == tagValueTrue,
			Reloadable:  reloadable || f.Tag.Get("reload") == tagValueTrue,
			Description: r.docs.fieldDoc(st, f.Name),
		}
		fv, fieldPath := sv.Field(i), childPath(path, key)

		if spec, values, ok := r.nativeSpec(key, fv); ok {
			// describe mode lists what is set: an empty block has no keys
			if block := r.nativeBlock(fd, spec, values, fieldPath); !r.concrete || len(block.Fields) > 0 {
				// A library may export its struct as an alias of an internal
				// type; reflection only sees the internal name, so the field
				// can state the public one.
				if public := f.Tag.Get("type"); public != "" {
					block.Type = public
				}
				fields = append(fields, block)
			}
			continue
		}

		switch block, elem := blockStruct(f.Type), collectionElem(f.Type); {
		case block != nil && !slices.Contains(parents, block):
			if fd.Description == "" {
				fd.Description = r.docs.typeDoc(block)
			}
			fd.Fields = r.structFields(block, derefOrZero(fv, block), fieldPath, fd.Reloadable, parents)
			// only a block of native parts none of which is set (describe mode)
			if len(fd.Fields) == 0 {
				continue
			}
		case elem != nil && !slices.Contains(parents, elem):
			fd.Fields = r.elements(f.Type, fv, elem, fieldPath, fd.Reloadable, parents)
		default:
			// a required key rejects its zero value, so that is no default
			if r.concrete || !fd.Required || !fv.IsZero() {
				fd.Default = defaultValue(fv)
			}
			fd.Enum = f.Tag.Get("enum")
			fd.Secret = f.Tag.Get("secret") == tagValueTrue
			fd.EnvVar = envVarName(fieldPath)
		}

		fields = append(fields, fd)
	}

	return fields
}

// nativeSpec returns the native block declared by the field keyed key, with
// the keys its value has set.
func (r reflector) nativeSpec(key string, fv reflect.Value) (config.NativeSpec, map[string]any, bool) {
	block, ok := fv.Interface().(interface{ Values() map[string]any })
	if !ok {
		return config.NativeSpec{}, nil, false
	}

	for _, spec := range r.natives {
		if spec.Key == key || strings.HasSuffix(spec.Key, "."+key) {
			return spec, block.Values(), true
		}
	}

	return config.NativeSpec{}, nil, false
}

// nativeBlock documents a config.Native field: the plain-data fields of the
// library struct it configures. Nothing in it is applied by a reload.
func (r reflector) nativeBlock(fd FieldDoc, spec config.NativeSpec, values map[string]any, path string) FieldDoc {
	fd.Type = formatType(spec.Target)
	fd.Native = true
	fd.Reloadable = false
	fd.Fields = r.nativeFields(spec.Fields, values, path)

	if fd.Description == "" {
		fd.Description = "Sets " + fd.Type + " fields by the snake_case name of the field; a key left unset keeps the library's default"
	}

	return fd
}

// nativeFields documents library fields. Descriptions are the library's own
// doc comments, and a default is shown only for a key the config sets: the
// zero value of any other would hide the default the library applies. For the
// same reason describe mode, which reports values, leaves unset keys out.
func (r reflector) nativeFields(fields []config.NativeField, values map[string]any, path string) []FieldDoc {
	var docs []FieldDoc

	for _, f := range fields {
		fd := FieldDoc{Key: f.Key, Type: nativeType(f.Type), Description: r.docs.fieldDoc(f.Owner, f.Name)}
		value, set := values[f.Key]
		fieldPath := childPath(path, f.Key)

		if len(f.Fields) > 0 {
			sub, _ := value.(map[string]any)
			fd.Type = formatType(f.Type)
			fd.Fields = r.nativeFields(f.Fields, sub, fieldPath)
			set = len(fd.Fields) > 0
		} else {
			if set {
				fd.Default = defaultValue(reflect.ValueOf(value))
			}
			fd.EnvVar = envVarName(fieldPath)
		}

		if set || !r.concrete {
			docs = append(docs, fd)
		}
	}

	return docs
}

// nativeType names the type of a library field by what is written for it: a
// named type such as tls.ClientAuthType is documented as its kind.
func nativeType(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + nativeType(t.Elem())
	case reflect.Slice:
		return "[]" + nativeType(t.Elem())
	case reflect.Map:
		return "map[" + goTypeString + "]" + nativeType(t.Elem())
	default:
	}

	if t == reflect.TypeFor[time.Duration]() {
		return goTypeDuration
	}

	return t.Kind().String()
}

// elements documents the element level of a map or slice of config structs.
// The doc tree gets one placeholder child: a map entry is env-addressable by
// its name, a slice item is not, and takes its defaults from the first
// element of the default slice (map order is not deterministic, so map
// entries document zero values). Describe mode lists the real elements.
func (r reflector) elements(
	ct reflect.Type, cv reflect.Value, elem reflect.Type, path string, reloadable bool, parents []reflect.Type,
) []FieldDoc {
	node := func(key string, v reflect.Value, path string) FieldDoc {
		return FieldDoc{
			Key:         key,
			Type:        formatType(ct.Elem()),
			Reloadable:  reloadable,
			Description: r.docs.typeDoc(elem),
			Fields:      r.structFields(elem, derefOrZero(v, elem), path, reloadable, parents),
		}
	}

	isMap := ct.Kind() == reflect.Map

	switch {
	case isMap && r.concrete:
		keys := cv.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })

		nodes := make([]FieldDoc, 0, len(keys))
		for _, k := range keys {
			nodes = append(nodes, node(fmt.Sprint(k), cv.MapIndex(k), childPath(path, fmt.Sprint(k))))
		}
		return nodes
	case isMap:
		return []FieldDoc{node(MapKeyPlaceholder, reflect.Value{}, childPath(path, MapKeyPlaceholder))}
	case r.concrete:
		nodes := make([]FieldDoc, 0, cv.Len())
		for i := range cv.Len() {
			nodes = append(nodes, node(strconv.Itoa(i), cv.Index(i), ""))
		}
		return nodes
	default:
		var first reflect.Value
		if cv.Len() > 0 {
			first = cv.Index(0)
		}
		return []FieldDoc{node(SliceItemKey, first, "")}
	}
}

// codeOnly lists the options behind code_only fields. An option whose
// function is gone from the package source is dropped: the tag outlived it.
func (r reflector) codeOnly(t reflect.Type) []CodeOnlyDoc {
	declared, known := r.options[t.PkgPath()]

	var docs []CodeOnlyDoc
	for f := range t.Fields() {
		option := f.Tag.Get("code_only")
		if option == "" || f.Tag.Get("koanf") != "-" {
			continue
		}
		if option == tagValueTrue {
			option = optionPrefix + strings.ToUpper(f.Name[:1]) + f.Name[1:]
		}

		fn, ok := declared[option]
		if known && !ok {
			continue
		}

		doc := CodeOnlyDoc{Option: option, Type: formatType(f.Type), Description: fn.doc}
		if fn.params != "" {
			doc.Type = fn.params
		}
		docs = append(docs, doc)
	}

	return docs
}

// configValue unwraps a config passed by value or by pointer; a nil pointer
// documents the zero value.
func configValue(cfg any) (reflect.Type, reflect.Value) {
	v := reflect.ValueOf(cfg)
	if !v.IsValid() {
		return nil, v
	}

	t := v.Type()
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t, derefOrZero(v, t)
}

// derefOrZero returns the struct value behind v, or the zero value of t when
// v is a nil pointer or absent, so the keys are documented either way.
func derefOrZero(v reflect.Value, t reflect.Type) reflect.Value {
	if !v.IsValid() {
		return reflect.New(t).Elem()
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return reflect.New(t).Elem()
		}
		return v.Elem()
	}
	return v
}

// koanfKey returns the config key of a struct field, or "" for a field that
// is not loaded from config (unexported, untagged, "-", or a bare ",remain").
func koanfKey(f reflect.StructField) string {
	key, _, _ := strings.Cut(f.Tag.Get("koanf"), ",")
	if !f.IsExported() || key == "-" {
		return ""
	}
	return key
}

// blockStruct returns the struct type of a nested config block — the struct
// itself or its pointer target (the idiom for optional blocks), from any
// package. A struct counts as config when it has koanf-tagged fields; one
// without them (time.Time, tls.Config) or one decoded from text stays opaque.
func blockStruct(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return nil
	}
	for f := range t.Fields() {
		if koanfKey(f) != "" {
			return t
		}
	}
	return nil
}

// collectionElem returns the element type of a []T or map[K]T field when T is
// a config struct (or pointer to one); nil otherwise.
func collectionElem(t reflect.Type) reflect.Type {
	if t.Kind() != reflect.Slice && t.Kind() != reflect.Map {
		return nil
	}
	return blockStruct(t.Elem())
}

// defaultValue renders a field's value. Scalars always render, zero included
// (false, 0, 0s), so "defaults to zero" is told apart from "has no default";
// only an empty string and a nil or empty pointer, map or slice render as "".
// Slices and maps of plain scalars render as JSON (valid in YAML configs
// too); other compound values are omitted rather than rendered as Go syntax.
func defaultValue(v reflect.Value) string {
	if !v.IsValid() {
		return ""
	}

	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return ""
		}
		return defaultValue(v.Elem())
	case reflect.Slice, reflect.Map:
		if v.Len() == 0 || !plainScalar(v.Type().Elem()) {
			return ""
		}
		b, err := json.Marshal(v.Interface())
		if err != nil {
			return ""
		}
		return string(b)
	case reflect.Struct, reflect.Array, reflect.Func, reflect.Chan:
		if v.IsZero() {
			return ""
		}
	default:
	}

	return fmt.Sprintf("%v", v.Interface())
}

// plainScalar reports whether a collection element renders faithfully via
// JSON: an unnamed basic type. Named types are excluded — time.Duration
// would marshal as nanoseconds, not "30s".
func plainScalar(t reflect.Type) bool {
	if t.PkgPath() != "" {
		return false
	}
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

// childPath appends a key to a dotted path; an empty path (not
// env-addressable) stays empty.
func childPath(path, key string) string {
	if path == "" {
		return ""
	}
	return path + "." + key
}

// envVarName builds the environment variable that sets a dotted config key:
//
//	modules.grpc.server.<name>.port -> LAKTA_MODULES__GRPC__SERVER__<NAME>__PORT
//
// Path segments are joined with a double underscore; a snake_case key keeps
// its single underscores, matching the loader's envKeyTransform convention.
func envVarName(path string) string {
	if path == "" {
		return ""
	}
	return envPrefix + strings.ToUpper(strings.ReplaceAll(path, ".", "__"))
}

// inferCategoryAndType extracts category and type from a package path like
// "github.com/Vilsol/lakta/pkg/grpc/server" -> ("grpc", "server")
// "github.com/Vilsol/lakta/pkg/db/drivers/pgx" -> ("db", "pgx")
// "github.com/Vilsol/lakta/pkg/otel" -> ("otel", "otel")
func inferCategoryAndType(pkgPath string) (string, string) {
	_, rest, found := strings.Cut(pkgPath, "/pkg/")
	if !found {
		return pkgPath, pkgPath
	}
	parts := strings.Split(rest, "/")
	if len(parts) == 1 {
		return parts[0], parts[0]
	}
	return parts[0], parts[len(parts)-1]
}

func formatType(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + formatType(t.Elem())
	case reflect.Slice:
		return "[]" + formatType(t.Elem())
	case reflect.Map:
		return "map[" + formatType(t.Key()) + "]" + formatType(t.Elem())
	case reflect.Interface:
		if t.NumMethod() == 0 {
			return goTypeAny
		}
		name := t.Name()
		if name == "" {
			return "interface{}"
		}
		pkg := t.PkgPath()
		if pkg != "" {
			return pkgAlias(pkg) + "." + name
		}
		return name
	default:
		name := t.Name()
		if name == "" {
			// unnamed func, chan, array or struct types have no name to qualify
			return t.String()
		}
		pkg := t.PkgPath()
		if pkg != "" && !isBuiltin(name) {
			return pkgAlias(pkg) + "." + name
		}
		return name
	}
}

// pkgAlias returns a human-friendly package alias, skipping version suffixes
// like "v3" or "v2" to use the actual package name instead.
// For hyphenated names like "health-go", returns the part before the hyphen.
func pkgAlias(pkg string) string {
	parts := strings.Split(pkg, "/")
	last := parts[len(parts)-1]
	if len(parts) >= 2 && len(last) >= 2 && last[0] == 'v' && last[1] >= '0' && last[1] <= '9' {
		last = parts[len(parts)-2]
	}
	if idx := strings.Index(last, "-"); idx > 0 {
		last = last[:idx]
	}
	return last
}

func isBuiltin(name string) bool {
	switch name {
	case goTypeBool, goTypeString,
		"complex64", "complex128", "error":
		return true
	}
	return isIntType(name) || isFloatType(name)
}
