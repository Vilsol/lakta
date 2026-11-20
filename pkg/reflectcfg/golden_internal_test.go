package reflectcfg

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/reflectcfg/testdata/widget"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	fixtureModulePath = "modules.demo.widget.default"
	fixtureBoundPath  = "app.limits"
)

// fixtureOutput reflects the testdata packages: a module config with a
// cross-package block, a pointer block, a map and a slice of structs, plus an
// app struct bound outside the modules tree.
func fixtureOutput() Output {
	return Reflect([]Entry{
		{Path: fixtureModulePath, Config: widget.NewDefaultConfig()},
		{Path: fixtureBoundPath, Config: widget.Limits{MaxItems: 100}},
	})
}

func assertGolden(t *testing.T, name string, got []byte) {
	t.Helper()

	goldenPath := filepath.Join("testdata", name)

	if *update {
		testza.AssertNoError(t, os.WriteFile(goldenPath, got, 0o600))
		return
	}

	want, err := os.ReadFile(goldenPath) //nolint:gosec // fixed test fixture path
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, string(want), string(got))
}

func TestFixtureYAMLGolden(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	testza.AssertNoError(t, EncodeYAML(&buf, fixtureOutput()))
	assertGolden(t, "fixture.golden.yaml", buf.Bytes())
}

func TestFixtureSchemaGolden(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	testza.AssertNoError(t, EncodeSchema(&buf, fixtureOutput(), testID))
	assertGolden(t, "fixture.golden.schema.json", buf.Bytes())
}

// TestFixtureSchemaEnforcesLoaderRules checks the schema rejects what the
// loader rejects: unknown keys at every level, a missing required key and a
// value outside an enum.
func TestFixtureSchemaEnforcesLoaderRules(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	testza.AssertNoError(t, EncodeSchema(&buf, fixtureOutput(), testID))

	schemaDoc, err := jsonschema.UnmarshalJSON(&buf)
	testza.AssertNoError(t, err)

	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	testza.AssertNoError(t, c.AddResource("mem://fixture.schema.json", schemaDoc))

	schema, err := c.Compile("mem://fixture.schema.json")
	testza.AssertNoError(t, err)

	// required keys every valid widget instance carries
	const required = `"port": 1, "upstreams": [{"url": "http://a"}]`
	instance := func(body string) string {
		return `{"modules": {"demo": {"widget": {"main": {` + body + `}}}}}`
	}
	with := func(extra string) string { return instance(required + ", " + extra) }

	valid := []string{
		instance(required),
		with(`"debug": false, "timeout": "0s", "level": "debug"`),
		with(`"level": ""`), // like the loader, an optional enum accepts the unset value
		with(`"tls": {"cert_file": "/c.pem", "min_version": "1.3"}`),
		with(`"retry": {"attempts": 3, "backoff": "1s"}`),
		with(`"caches": {"users": {"max_size": 10, "ttl": "5m"}}`),
		instance(`"port": 2, "upstreams": [{"url": "http://b", "weight": 2, "tls": {"insecure": true}}]`),
		with(`"native": {"workers": 8, "idle_timeout": "30s", "mode": 1, "queues": ["a"], "labels": {"k": "v"}, "verbose": true}`),
		with(`"native": {"max_jobs": 10, "pool": {"min_idle": 2, "warm": false}}`),
		`{"app": {"limits": {"max_items": 5, "burst": {"attempts": 1}}}}`,
		// the root and the path to a bound struct stay open
		`{"app": {"other": true}, "service": {"name": "x"}}`,
	}
	for _, doc := range valid {
		testza.AssertNoError(t, schema.Validate(mustJSON(t, doc)), doc)
	}

	invalid := []string{
		`{"modules": {"demoo": {}}}`,                                               // unknown category
		`{"modules": {"demo": {"widgte": {}}}}`,                                    // unknown type
		with(`"hots": "x"`),                                                        // unknown key
		instance(`"upstreams": [{"url": "http://c"}]`),                             // port is required
		instance(`"port": 3`),                                                      // upstreams is required
		with(`"level": "loud"`),                                                    // outside enum
		with(`"tls": "on"`),                                                        // a nested block is an object
		with(`"tls": {"cert": "/c.pem"}`),                                          // unknown key in a cross-package block
		with(`"tls": {"min_version": "1.0"}`),                                      // enum in a nested block
		with(`"retry": {"backoff": "1s"}`),                                         // required in a pointer block
		with(`"caches": {"users": {"size": 10}}`),                                  // unknown key in a map element
		with(`"caches": {"max_size": 10}`),                                         // the map element level is not optional
		instance(`"port": 4, "upstreams": [{"weight": 2}]`),                        // required in a slice item
		instance(`"port": 5, "upstreams": {"url": "http://d"}`),                    // a slice is an array
		instance(`"port": 6, "upstreams": [{"url": "http://e", "tls": {"x": 1}}]`), // unknown key deep in a slice item
		`{"app": {"limits": {"max_itmes": 5}}}`,                                    // unknown key in a bound struct
		with(`"native": {"wokers": 8}`),                                            // unknown key in a native block
		with(`"native": {"on_error": "x"}`),                                        // a function field is not a key
		with(`"native": {"host": "x"}`),                                            // set through the config's own key
		with(`"native": {"workers": "many"}`),                                      // wrong type in a native block
		with(`"native": {"mode": "fast"}`),                                         // a named int is an integer
		with(`"native": {"pool": {"dial": "x"}}`),                                  // unknown key in a nested library struct
	}
	for _, doc := range invalid {
		testza.AssertNotNil(t, schema.Validate(mustJSON(t, doc)), doc)
	}
}

func mustJSON(t *testing.T, doc string) any {
	t.Helper()

	v, err := jsonschema.UnmarshalJSON(bytes.NewReader([]byte(doc)))
	testza.AssertNoError(t, err)
	return v
}
