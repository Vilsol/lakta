package reflectcfg

import (
	"io"
	"slices"
	"strings"

	"github.com/Vilsol/lakta/pkg/lakta"
)

const (
	// Redacted replaces the value of fields tagged secret:"true".
	Redacted = "<redacted>"
	// OriginDefault is the origin of a key no configuration source set: its
	// value is the one set in code.
	OriginDefault = "default"
)

// DescribedField is one concrete config key of a described runtime. Value is
// the effective value describe mode loaded (the code-level default overlaid by
// the configuration sources). Default is the value set in code (defaults plus
// options); it is nil when the module does not report its defaults or the key
// does not exist in them, as for an entry a config file adds to a map or list.
// Origin names the source that set Value, or OriginDefault; it is empty when
// the runtime's config loader does not report origins.
type DescribedField struct {
	Key         string  `yaml:"key"`
	Type        string  `yaml:"type"`
	Value       string  `yaml:"value"`
	Default     *string `yaml:"default,omitempty"`
	Origin      string  `yaml:"origin,omitempty"`
	Env         string  `yaml:"env"`
	Description string  `yaml:"description,omitempty"`
	Reloadable  bool    `yaml:"reloadable"`
	Secret      bool    `yaml:"secret"`
}

type describeOutput struct {
	Entries []DescribedField `yaml:"entries"`
}

// Describe is a lakta.Describer: it writes every config key of entries at its
// exact path, with its effective value, its code-level default, the source the
// value came from and the env var that sets it. It works from reflection
// alone, so it runs in a deployed binary and carries no descriptions; see
// DescribeWith for those.
func Describe(w io.Writer, entries []lakta.DescribedConfig) error {
	return DescribeWith(nil)(w, entries)
}

// DescribeWith is Describe plus the given field descriptions, e.g. ones a
// generator extracted with SourceDescriptions and the binary embeds. Keys
// without a description are still listed.
func DescribeWith(docs Descriptions) lakta.Describer {
	r := reflector{docs: docs, concrete: true}

	return func(w io.Writer, entries []lakta.DescribedConfig) error {
		out := describeOutput{Entries: []DescribedField{}}
		for _, e := range entries {
			out.Entries = append(out.Entries, r.describe(e)...)
		}

		return encodeYAML(w, out)
	}
}

// describe lists the keys of one config, each with the default and the origin
// the runtime could collect for it.
func (r reflector) describe(e lakta.DescribedConfig) []DescribedField {
	fields := flatten(nil, e.Path, r.module(Entry{Path: e.Path, Config: e.Value}).Fields)

	defaults := map[string]string{}
	if e.Default != nil {
		for _, f := range flatten(nil, e.Path, r.module(Entry{Path: e.Path, Config: e.Default}).Fields) {
			defaults[f.Key] = f.Value
		}
	}

	for i := range fields {
		if d, ok := defaults[fields[i].Key]; ok {
			fields[i].Default = &d
		}
		fields[i].Origin = originOf(e.Origins, fields[i].Key)
	}

	return fields
}

// flatten turns the tree into one entry per concrete key. Elements of a map
// or slice of structs are listed under their real name or index; an empty
// one stays a single entry.
func flatten(dst []DescribedField, prefix string, fields []FieldDoc) []DescribedField {
	for _, f := range fields {
		key := prefix + "." + f.Key
		if len(f.Fields) > 0 {
			dst = flatten(dst, key, f.Fields)
			continue
		}
		value := f.Default
		if f.Secret {
			value = Redacted
		}
		dst = append(dst, DescribedField{
			Key: key, Type: f.Type, Value: value, Env: f.EnvVar, Description: f.Description, Reloadable: f.Reloadable, Secret: f.Secret,
		})
	}
	return dst
}

// originOf resolves the origin of a described key from the origins of the
// loaded keys, which do not always line up with it: a list is loaded as one
// key above its items, a map of scalars as one key per entry below it. The
// entries of such a map can differ in origin; all of them are named, sorted.
func originOf(origins map[string]string, key string) string {
	if origins == nil {
		return ""
	}

	for at := key; at != ""; at = at[:max(strings.LastIndex(at, "."), 0)] {
		if origin, ok := origins[at]; ok {
			return origin
		}
	}

	var below []string
	for loaded, origin := range origins {
		if strings.HasPrefix(loaded, key+".") && !slices.Contains(below, origin) {
			below = append(below, origin)
		}
	}
	if len(below) == 0 {
		return OriginDefault
	}
	slices.Sort(below)

	return strings.Join(below, ",")
}
