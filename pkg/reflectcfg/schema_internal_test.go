package reflectcfg

import (
	"bytes"
	"flag"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

//nolint:gochecknoglobals // standard golden-file -update flag idiom
var update = flag.Bool("update", false, "update golden files")

// Repeated test-data tokens named to keep the emitter package goconst-clean.
const (
	catDemo     = "demo"
	typWidget   = "widget"
	typRaw      = "raw"
	keyHost     = "host"
	keyPort     = "port"
	inPtrInt    = "*int"
	inMapSS     = "map[string]string"
	inSliceS    = "[]string"
	keyTLS      = "tls"
	keyMaxItems = "max_items"
	testID      = "https://vilsol.github.io/lakta/lakta.schema.json"
)

// syntheticOutput exercises every row of the type map, nested blocks, both
// collection levels, a bound (non-module) path and code-only exclusion, so the
// golden freezes the emitter's full behavior.
func syntheticOutput() Output {
	endpoint := []FieldDoc{
		{Key: keyHost, Type: goTypeString, Required: true, Default: "localhost"},
		{Key: "weight", Type: goTypeInt, Default: "1"},
	}

	return Output{Modules: []ModuleDoc{
		{
			Category:    catDemo,
			Type:        typWidget,
			Package:     "github.com/Vilsol/lakta/pkg/demo/widget",
			ConfigPath:  "modules.demo.widget.<name>",
			Description: "demo widget module",
			Fields: []FieldDoc{
				{Key: keyHost, Type: goTypeString, Default: "0.0.0.0", EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__HOST", Description: "bind host"},
				{Key: keyPort, Type: inPtrInt, EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__PORT", Description: "listen port"},
				{Key: "timeout", Type: goTypeDuration, Default: "30s", Required: true, EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__TIMEOUT"},
				{Key: "level", Type: goTypeString, Enum: "debug,info,warn", EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__LEVEL"},
				{Key: "tags", Type: inMapSS, EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__TAGS"},
				{Key: "hosts", Type: inSliceS, EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__HOSTS"},
				{Key: "ratio", Type: goTypeFloat64, Default: "0", EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__RATIO"},
				{Key: "enabled", Type: goTypeBool, Default: "false", EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__ENABLED"},
				{Key: "extra", Type: "map[string]any", EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__EXTRA"},
				{Key: keyTLS, Type: "config.TLS", Description: "transport security", Fields: []FieldDoc{
					{Key: "cert_file", Type: goTypeString, EnvVar: "LAKTA_MODULES__DEMO__WIDGET__<NAME>__TLS__CERT_FILE"},
				}},
				{Key: "endpoints", Type: "[]widget.EndpointConfig", Required: true, Fields: []FieldDoc{
					{Key: SliceItemKey, Type: "widget.EndpointConfig", Fields: endpoint},
				}},
				{Key: "routes", Type: "map[string]widget.EndpointConfig", Fields: []FieldDoc{
					{Key: MapKeyPlaceholder, Type: "widget.EndpointConfig", Fields: endpoint},
				}},
			},
			CodeOnly: []CodeOnlyDoc{{Option: "WithLogger", Type: "*slog.Logger", Description: "sets the logger"}},
		},
		{
			Category:   catDemo,
			Type:       typRaw,
			Package:    "github.com/Vilsol/lakta/pkg/demo/raw",
			ConfigPath: "modules.demo.raw.<name>",
		},
		{
			Package:    "example.com/svc/internal/app",
			ConfigPath: fixtureBoundPath,
			Fields: []FieldDoc{
				{Key: keyMaxItems, Type: goTypeInt, Default: "0", Required: true, EnvVar: "LAKTA_APP__LIMITS__MAX_ITEMS"},
			},
		},
	}}
}

func TestSchemaGolden(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	testza.AssertNoError(t, EncodeSchema(&buf, syntheticOutput(), testID))

	assertGolden(t, "schema_synthetic.golden.json", buf.Bytes())
}

func TestSchemaDraft2020Valid(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	testza.AssertNoError(t, EncodeSchema(&buf, syntheticOutput(), testID))

	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(buf.Bytes()))
	testza.AssertNoError(t, err)

	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	testza.AssertNoError(t, c.AddResource("mem://lakta.schema.json", doc))

	// Compile validates the document against the Draft 2020-12 meta-schema.
	_, err = c.Compile("mem://lakta.schema.json")
	testza.AssertNoError(t, err)
}

func TestFieldSchemaTypeMap(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, jsTypeString, fieldSchema(FieldDoc{Type: goTypeString}).Type)
	testza.AssertEqual(t, jsTypeInteger, fieldSchema(FieldDoc{Type: goTypeInt32}).Type)
	testza.AssertEqual(t, jsTypeNumber, fieldSchema(FieldDoc{Type: goTypeFloat64}).Type)
	testza.AssertEqual(t, jsTypeBoolean, fieldSchema(FieldDoc{Type: goTypeBool}).Type)

	// pointer unwraps to its element type
	testza.AssertEqual(t, jsTypeInteger, fieldSchema(FieldDoc{Type: inPtrInt}).Type)

	dur := fieldSchema(FieldDoc{Type: goTypeDuration})
	testza.AssertEqual(t, jsTypeString, dur.Type)
	testza.AssertEqual(t, durationPattern, dur.Pattern)

	m := fieldSchema(FieldDoc{Type: inMapSS})
	testza.AssertEqual(t, jsTypeObject, m.Type)
	elem, ok := m.AdditionalProperties.(*Schema)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, jsTypeString, elem.Type)

	sl := fieldSchema(FieldDoc{Type: inSliceS})
	testza.AssertEqual(t, jsTypeArray, sl.Type)
	testza.AssertNotNil(t, sl.Items)
	testza.AssertEqual(t, jsTypeString, sl.Items.Type)

	// like the loader, an optional enum also accepts the empty (unset) value
	en := fieldSchema(FieldDoc{Type: goTypeString, Enum: "a,b,c"})
	testza.AssertEqual(t, []string{"", "a", "b", "c"}, en.Enum)
	testza.AssertEqual(t, "", en.Type)
	testza.AssertEqual(t, []string{"a", "b", "c"}, fieldSchema(FieldDoc{Type: goTypeString, Enum: "a,b,c", Required: true}).Enum)

	// an untyped value is left unconstrained rather than called a string
	testza.AssertEqual(t, "", fieldSchema(FieldDoc{Type: goTypeAny}).Type)

	dd := fieldSchema(FieldDoc{Type: goTypeString, Default: "x", Description: "d"})
	testza.AssertEqual(t, "x", dd.Default)
	testza.AssertEqual(t, "d", dd.Description)
}

func TestFieldSchemaReloadableNote(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "d. "+reloadableNote, fieldSchema(FieldDoc{Type: goTypeString, Description: "d", Reloadable: true}).Description)
	testza.AssertEqual(t, reloadableNote, fieldSchema(FieldDoc{Type: goTypeString, Reloadable: true}).Description)

	block := fieldSchema(FieldDoc{Type: "p.Block", Description: "b", Reloadable: true, Fields: []FieldDoc{{Key: keyHost, Type: goTypeString}}})
	testza.AssertEqual(t, "b. "+reloadableNote, block.Description)
	testza.AssertEqual(t, "", block.Properties[keyHost].Description)
}

func TestObjectSchemaRequiredAndClosed(t *testing.T) {
	t.Parallel()

	// required mirrors the tag the loader enforces, pointer fields included
	def := objectSchema([]FieldDoc{
		{Key: "dsn", Type: goTypeString, Required: true},
		{Key: keyPort, Type: inPtrInt, Required: true},
		{Key: keyHost, Type: goTypeString},
	})
	testza.AssertEqual(t, []string{"dsn", keyPort}, def.Required)
	testza.AssertEqual(t, false, def.AdditionalProperties)

	// a struct without config keys is still a closed object
	testza.AssertEqual(t, false, objectSchema(nil).AdditionalProperties)
}

func TestBuildSchemaShape(t *testing.T) {
	t.Parallel()

	s := BuildSchema(syntheticOutput(), testID)

	testza.AssertEqual(t, SchemaDialect, s.Schema)
	testza.AssertEqual(t, testID, s.ID)
	// the root stays open: an app keeps its own keys next to modules
	testza.AssertNil(t, s.AdditionalProperties)

	// modules and category levels are closed, so a misspelled one is flagged
	modules := s.Properties[modulesRoot]
	testza.AssertEqual(t, false, modules.AdditionalProperties)
	testza.AssertEqual(t, false, modules.Properties[catDemo].AdditionalProperties)

	// Instance level uses patternProperties + additionalProperties:false.
	widget := modules.Properties[catDemo].Properties[typWidget]
	testza.AssertEqual(t, false, widget.AdditionalProperties)
	ref := widget.PatternProperties[instanceNamePattern]
	testza.AssertEqual(t, "#/$defs/demo_widget", ref.Ref)

	// $def exists for each module type; code-only options stay out of it.
	def, ok := s.Defs["demo_widget"]
	testza.AssertTrue(t, ok)
	_, hasLogger := def.Properties["WithLogger"]
	testza.AssertFalse(t, hasLogger)
	_, ok = s.Defs["demo_raw"]
	testza.AssertTrue(t, ok)

	// a nested block is an object, not a string
	testza.AssertEqual(t, jsTypeObject, def.Properties[keyTLS].Type)
	testza.AssertEqual(t, false, def.Properties[keyTLS].AdditionalProperties)

	// a bound struct sits at its path from the root, under an open parent
	app := s.Properties["app"]
	testza.AssertNil(t, app.AdditionalProperties)
	limits := app.Properties["limits"]
	testza.AssertEqual(t, false, limits.AdditionalProperties)
	testza.AssertEqual(t, []string{keyMaxItems}, limits.Required)
	testza.AssertEqual(t, any(int64(0)), limits.Properties[keyMaxItems].Default)
}

func TestFieldSchemaTypedDefaults(t *testing.T) {
	t.Parallel()

	// defaults are emitted as their JSON Schema type, not strings
	testza.AssertEqual(t, any(int64(9090)), fieldSchema(FieldDoc{Type: goTypeInt, Default: "9090"}).Default)
	testza.AssertEqual(t, any(true), fieldSchema(FieldDoc{Type: goTypeBool, Default: "true"}).Default)
	testza.AssertEqual(t, any(0.5), fieldSchema(FieldDoc{Type: goTypeFloat64, Default: "0.5"}).Default)
	testza.AssertEqual(t, any("x"), fieldSchema(FieldDoc{Type: goTypeString, Default: "x"}).Default)
	// zero defaults are emitted, not dropped
	testza.AssertEqual(t, any(int64(0)), fieldSchema(FieldDoc{Type: goTypeInt, Default: "0"}).Default)
	testza.AssertEqual(t, any(false), fieldSchema(FieldDoc{Type: goTypeBool, Default: "false"}).Default)
	// duration fields are string-typed in the schema, so the default stays "30s"
	testza.AssertEqual(t, any("30s"), fieldSchema(FieldDoc{Type: goTypeDuration, Default: "30s"}).Default)
	// JSON-rendered collection defaults parse into real arrays
	testza.AssertEqual(t, any([]any{"a", "b"}), fieldSchema(FieldDoc{Type: inSliceS, Default: `["a","b"]`}).Default)
	// unparseable values fall back to the raw string rather than being dropped
	testza.AssertEqual(t, any("abc"), fieldSchema(FieldDoc{Type: goTypeInt, Default: "abc"}).Default)
}
