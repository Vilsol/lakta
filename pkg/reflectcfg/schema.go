package reflectcfg

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	// SchemaDialect is the Draft 2020-12 meta-schema URI (the "$schema" value).
	SchemaDialect = "https://json-schema.org/draft/2020-12/schema"
	// durationPattern matches Go duration strings for time.Duration fields.
	durationPattern = "^([0-9]+(ns|us|µs|ms|s|m|h))+$"
	// instanceNamePattern matches config instance keys: modules.<cat>.<type>.<name>.
	instanceNamePattern = "^[A-Za-z0-9_-]+$"
	// schemaIndent is the JSON indentation for the emitted schema.
	schemaIndent = "  "
	// reloadableNote is the sentence a reloadable key's description ends with:
	// an editor shows descriptions on hover, a custom keyword it would not.
	reloadableNote = "Applied on config reload without a restart"
)

// JSON Schema primitive type names emitted in the "type" keyword.
const (
	jsTypeObject  = "object"
	jsTypeString  = "string"
	jsTypeInteger = "integer"
	jsTypeNumber  = "number"
	jsTypeBoolean = "boolean"
	jsTypeArray   = "array"
)

// Go type-name tokens the type-map switch keys off (as produced by formatType).
// Only the tokens that recur across the package are named; rarer scalar names
// stay inline in the classifier switches below.
const (
	goTypeDuration = "time.Duration"
	goTypeBool     = "bool"
	goTypeString   = "string"
	goTypeInt      = "int"
	goTypeInt32    = "int32"
	goTypeFloat64  = "float64"
	goTypeAny      = "any"
)

// Schema is a minimal Draft 2020-12 node — only the keywords the config surface
// needs. AdditionalProperties is `any` because it is either false (a closed
// object) or a nested *Schema (the element schema of a map).
type Schema struct {
	Schema               string             `json:"$schema,omitempty"`
	ID                   string             `json:"$id,omitempty"`
	Ref                  string             `json:"$ref,omitempty"`
	Type                 string             `json:"type,omitempty"`
	Description          string             `json:"description,omitempty"`
	Default              any                `json:"default,omitempty"`
	Pattern              string             `json:"pattern,omitempty"`
	Enum                 []string           `json:"enum,omitempty"`
	Properties           map[string]*Schema `json:"properties,omitempty"`
	PatternProperties    map[string]*Schema `json:"patternProperties,omitempty"`    //nolint:tagliatelle // JSON Schema keyword is camelCase
	AdditionalProperties any                `json:"additionalProperties,omitempty"` //nolint:tagliatelle // JSON Schema keyword is camelCase; value is bool | *Schema
	Required             []string           `json:"required,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	Defs                 map[string]*Schema `json:"$defs,omitempty"`
}

// BuildSchema assembles the root schema from the doc tree. id is the hosted
// "$id" URL. The schema says what the loader enforces: every object it knows
// is closed, so a misspelled category, type or key is flagged like the unknown
// key it would be at load time, and required/enum mirror the struct tags.
// Modules sit under modules.<category>.<type>.<instance>, each type a "$defs"
// entry shared by its instances; config bound at any other path sits at that
// path from the root, which stays open for whatever else an app keeps there.
func BuildSchema(out Output, id string) *Schema {
	root := &Schema{Schema: SchemaDialect, ID: id, Type: jsTypeObject, Properties: map[string]*Schema{}}
	defs := map[string]*Schema{}

	for _, m := range out.Modules {
		def := objectSchema(m.Fields)

		if m.Category == "" || m.Type == "" {
			placeBound(root, strings.Split(m.ConfigPath, "."), def)
			continue
		}

		defKey := m.Category + "_" + m.Type
		defs[defKey] = def

		category := closedChild(closedChild(root, modulesRoot), m.Category)
		category.Properties[m.Type] = &Schema{
			Type: jsTypeObject,
			PatternProperties: map[string]*Schema{
				instanceNamePattern: {Ref: "#/$defs/" + defKey},
			},
			AdditionalProperties: false,
		}
	}

	root.Defs = defs

	return root
}

// closedChild returns the object under parent's key, creating it closed.
func closedChild(parent *Schema, key string) *Schema {
	child, ok := parent.Properties[key]
	if !ok {
		child = &Schema{Type: jsTypeObject, Properties: map[string]*Schema{}, AdditionalProperties: false}
		parent.Properties[key] = child
	}
	return child
}

// placeBound nests a bound config's schema at its path under the root. Path
// segments it has to create stay open: nothing is known about their other keys.
func placeBound(root *Schema, path []string, def *Schema) {
	node := root
	for i, segment := range path {
		if node.Properties == nil {
			node.Properties = map[string]*Schema{}
		}
		if i == len(path)-1 {
			node.Properties[segment] = def
			return
		}

		child, ok := node.Properties[segment]
		if !ok {
			child = &Schema{Type: jsTypeObject}
			node.Properties[segment] = child
		}
		node = child
	}
}

// EncodeSchema writes BuildSchema's result as indented JSON.
func EncodeSchema(w io.Writer, out Output, id string) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", schemaIndent)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(BuildSchema(out, id)); err != nil {
		return fmt.Errorf("failed to encode schema: %w", err)
	}
	return nil
}

// fieldSchema maps one node of the doc tree to its schema: an object for a
// nested block, the element schema under additionalProperties / items for a
// map / slice of config structs, and the type-map switch for a scalar, keyed
// off the stringified Type that formatType produced.
func fieldSchema(f FieldDoc) *Schema {
	if len(f.Fields) > 0 {
		var s *Schema
		switch f.Fields[0].Key {
		case MapKeyPlaceholder:
			s = &Schema{Type: jsTypeObject, AdditionalProperties: fieldSchema(f.Fields[0])}
		case SliceItemKey:
			s = &Schema{Type: jsTypeArray, Items: fieldSchema(f.Fields[0])}
		default:
			s = objectSchema(f.Fields)
		}
		s.Description = schemaDescription(f)
		return s
	}

	t := strings.TrimPrefix(f.Type, "*")

	var s *Schema
	switch {
	case f.Enum != "":
		s = &Schema{Enum: strings.Split(f.Enum, ",")}
		if !f.Required {
			// the loader checks only a non-empty value against the enum
			s.Enum = append([]string{""}, s.Enum...)
		}
	case t == goTypeDuration:
		s = &Schema{Type: jsTypeString, Pattern: durationPattern}
	case strings.HasPrefix(t, "map["):
		s = &Schema{Type: jsTypeObject, AdditionalProperties: elemSchema(t)}
	case strings.HasPrefix(t, "[]"):
		s = &Schema{Type: jsTypeArray, Items: elemSchema(t)}
	case t == goTypeBool:
		s = &Schema{Type: jsTypeBoolean}
	case isIntType(t):
		s = &Schema{Type: jsTypeInteger}
	case isFloatType(t):
		s = &Schema{Type: jsTypeNumber}
	case t == goTypeAny:
		s = &Schema{} // any value is valid
	default:
		s = &Schema{Type: jsTypeString}
	}

	if f.Default != "" {
		s.Default = typedDefault(s.Type, f.Default)
	}
	s.Description = schemaDescription(f)

	return s
}

func schemaDescription(f FieldDoc) string {
	switch {
	case !f.Reloadable:
		return f.Description
	case f.Description == "":
		return reloadableNote
	default:
		return f.Description + ". " + reloadableNote
	}
}

// typedDefault converts the doc tree's string default to the schema node's
// JSON type, so editors surface `9090` rather than `"9090"`. Unparseable
// values keep the raw string.
func typedDefault(jsType, raw string) any {
	switch jsType {
	case jsTypeInteger:
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case jsTypeNumber:
		if fl, err := strconv.ParseFloat(raw, 64); err == nil {
			return fl
		}
	case jsTypeBoolean:
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	case jsTypeArray, jsTypeObject:
		// scalar-collection defaults are JSON-rendered by defaultValue
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err == nil {
			return v
		}
	}
	return raw
}

// objectSchema builds the closed object node for a struct's fields: a module's
// config, a nested block or a collection element. required mirrors the
// required:"true" tag the loader enforces, on pointer fields as well.
func objectSchema(fields []FieldDoc) *Schema {
	obj := &Schema{Type: jsTypeObject, Properties: map[string]*Schema{}, AdditionalProperties: false}
	for _, f := range fields {
		obj.Properties[f.Key] = fieldSchema(f)
		if f.Required {
			obj.Required = append(obj.Required, f.Key)
		}
	}
	return obj
}

// elemSchema recurses into the element type of a map[string]X or []X string.
func elemSchema(goType string) *Schema {
	var elem string
	switch {
	case strings.HasPrefix(goType, "map["):
		if _, after, found := strings.Cut(goType, "]"); found {
			elem = after
		}
	case strings.HasPrefix(goType, "[]"):
		elem = strings.TrimPrefix(goType, "[]")
	default:
		elem = goType
	}

	return fieldSchema(FieldDoc{Type: elem})
}

// isIntType classifies the scalar Go integer type names.
func isIntType(t string) bool {
	switch t {
	case goTypeInt, "int8", "int16", goTypeInt32, "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"byte", "rune", "uintptr":
		return true
	}
	return false
}

// isFloatType classifies the scalar Go float type names.
func isFloatType(t string) bool {
	return t == "float32" || t == goTypeFloat64
}
