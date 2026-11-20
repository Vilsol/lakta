package reflectcfg_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/reflectcfg"
	"github.com/Vilsol/lakta/pkg/reflectcfg/testdata/widget"
)

const widgetPath = "modules.custom.widget.default"

// fakeModule mimics the ConfigPath half of the lakta.Configurable contract
// consumed by FromModule; config.Bind bindings satisfy it the same way.
type fakeModule struct{ path string }

func (m fakeModule) ConfigPath() string { return m.path }

type widgetConfig struct {
	Host string `koanf:"host"`
	Port int    `koanf:"port" required:"true"`
}

func fieldByKey(t *testing.T, fields []reflectcfg.FieldDoc, key string) reflectcfg.FieldDoc {
	t.Helper()

	for _, f := range fields {
		if f.Key == key {
			return f
		}
	}
	t.Fatalf("no field %q", key)
	return reflectcfg.FieldDoc{}
}

func TestReflectFromModule(t *testing.T) {
	t.Parallel()

	entries := []reflectcfg.Entry{
		reflectcfg.FromModule(fakeModule{path: widgetPath}, widgetConfig{Host: "0.0.0.0", Port: 8080}),
	}

	out := reflectcfg.Reflect(entries)

	testza.AssertEqual(t, 1, len(out.Modules))
	m := out.Modules[0]
	// category/type come from the module's declared ConfigPath, not the
	// (non-lakta) package path; the instance segment becomes <name>.
	testza.AssertEqual(t, "custom", m.Category)
	testza.AssertEqual(t, "widget", m.Type)
	testza.AssertEqual(t, "modules.custom.widget.<name>", m.ConfigPath)
	testza.AssertEqual(t, 2, len(m.Fields))
	testza.AssertEqual(t, "LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__PORT", m.Fields[1].EnvVar)
	testza.AssertEqual(t, "8080", m.Fields[1].Default)
	testza.AssertTrue(t, m.Fields[1].Required)
}

func TestReflectPointerConfig(t *testing.T) {
	t.Parallel()

	out := reflectcfg.Reflect([]reflectcfg.Entry{
		{Path: widgetPath, Config: &widgetConfig{Port: 9090}},
	})

	testza.AssertEqual(t, 1, len(out.Modules))
	testza.AssertEqual(t, "custom", out.Modules[0].Category)
	testza.AssertEqual(t, "9090", out.Modules[0].Fields[1].Default)
}

// A config.Bind binding documents at its bound path: no modules prefix, no
// instance placeholder, and descriptions although the struct is not "Config".
func TestReflectBoundPath(t *testing.T) {
	t.Parallel()

	out := reflectcfg.Reflect([]reflectcfg.Entry{
		reflectcfg.FromModule(fakeModule{path: "app"}, widget.Limits{MaxItems: 100}),
	})

	m := out.Modules[0]
	testza.AssertEqual(t, "", m.Category)
	testza.AssertEqual(t, "", m.Type)
	testza.AssertEqual(t, "app", m.ConfigPath)
	testza.AssertEqual(t, "App config bound outside the modules tree, as config.Bind does", m.Description)

	maxItems := fieldByKey(t, m.Fields, "max_items")
	testza.AssertEqual(t, "LAKTA_APP__MAX_ITEMS", maxItems.EnvVar)
	testza.AssertEqual(t, "100", maxItems.Default)
	testza.AssertEqual(t, "Caps the page size", maxItems.Description)

	attempts := fieldByKey(t, fieldByKey(t, m.Fields, "burst").Fields, "attempts")
	testza.AssertEqual(t, "LAKTA_APP__BURST__ATTEMPTS", attempts.EnvVar)
}

// A struct from another package is documented with its own keys, doc
// comments and env vars instead of as one opaque line.
func TestReflectCrossPackageBlock(t *testing.T) {
	t.Parallel()

	out := reflectcfg.Reflect([]reflectcfg.Entry{{Path: widgetPath, Config: widget.NewDefaultConfig()}})

	tls := fieldByKey(t, out.Modules[0].Fields, "tls")
	testza.AssertEqual(t, "shared.TLS", tls.Type)
	testza.AssertEqual(t, "Configures transport security", tls.Description)
	testza.AssertEqual(t, "", tls.EnvVar)
	testza.AssertEqual(t, 3, len(tls.Fields))

	cert := fieldByKey(t, tls.Fields, "cert_file")
	testza.AssertEqual(t, "The path to the PEM certificate", cert.Description)
	testza.AssertEqual(t, "LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__TLS__CERT_FILE", cert.EnvVar)
	testza.AssertEqual(t, "", cert.Default)

	testza.AssertEqual(t, "1.2,1.3", fieldByKey(t, tls.Fields, "min_version").Enum)
	// a zero default is a default
	testza.AssertEqual(t, "false", fieldByKey(t, tls.Fields, "insecure").Default)

	// the same struct behind a pointer inside a slice item: keys, no env vars
	item := fieldByKey(t, out.Modules[0].Fields, "upstreams").Fields[0]
	testza.AssertEqual(t, reflectcfg.SliceItemKey, item.Key)
	testza.AssertEqual(t, "One server to proxy to", item.Description)
	nested := fieldByKey(t, fieldByKey(t, item.Fields, "tls").Fields, "cert_file")
	testza.AssertEqual(t, "", nested.EnvVar)
	testza.AssertEqual(t, "The path to the PEM certificate", nested.Description)
}

// reload:"true" marks the tagged key and everything under a tagged block;
// where the block's type is used untagged it stays unmarked.
func TestReflectReloadable(t *testing.T) {
	t.Parallel()

	out := reflectcfg.Reflect([]reflectcfg.Entry{
		{Path: widgetPath, Config: widget.NewDefaultConfig()},
		{Path: "app", Config: widget.Limits{}},
	})
	fields := out.Modules[0].Fields

	testza.AssertTrue(t, fieldByKey(t, fields, "level").Reloadable)
	testza.AssertFalse(t, fieldByKey(t, fields, "host").Reloadable)

	retry := fieldByKey(t, fields, "retry")
	testza.AssertTrue(t, retry.Reloadable)
	testza.AssertTrue(t, fieldByKey(t, retry.Fields, "attempts").Reloadable)
	testza.AssertTrue(t, fieldByKey(t, retry.Fields, "backoff").Reloadable)

	caches := fieldByKey(t, fields, "caches")
	testza.AssertTrue(t, caches.Reloadable)
	testza.AssertTrue(t, caches.Fields[0].Reloadable)
	testza.AssertTrue(t, fieldByKey(t, caches.Fields[0].Fields, "ttl").Reloadable)

	tls := fieldByKey(t, fields, "tls")
	testza.AssertFalse(t, tls.Reloadable)
	testza.AssertFalse(t, fieldByKey(t, tls.Fields, "insecure").Reloadable)

	burst := fieldByKey(t, out.Modules[1].Fields, "burst")
	testza.AssertFalse(t, burst.Reloadable)
	testza.AssertFalse(t, fieldByKey(t, burst.Fields, "attempts").Reloadable)
}

func TestReflectZeroDefaults(t *testing.T) {
	t.Parallel()

	fields := reflectcfg.Reflect([]reflectcfg.Entry{{Path: widgetPath, Config: widget.NewDefaultConfig()}}).Modules[0].Fields

	testza.AssertEqual(t, "false", fieldByKey(t, fields, "debug").Default)
	testza.AssertEqual(t, "0s", fieldByKey(t, fields, "timeout").Default)
	// an empty string is no default
	testza.AssertEqual(t, "", fieldByKey(t, fields, "token").Default)
	// a nil optional block documents its keys at their zero values
	testza.AssertEqual(t, "0s", fieldByKey(t, fieldByKey(t, fields, "retry").Fields, "backoff").Default)
	// a required key has no default while it is zero: the loader rejects that value
	testza.AssertEqual(t, "", fieldByKey(t, fieldByKey(t, fields, "retry").Fields, "attempts").Default)
}

// Only options that still exist in the package source are listed, typed by
// what the option takes rather than by the field that stores it.
func TestReflectCodeOnly(t *testing.T) {
	t.Parallel()

	m := reflectcfg.Reflect([]reflectcfg.Entry{{Path: widgetPath, Config: widget.NewDefaultConfig()}}).Modules[0]

	testza.AssertEqual(t, []reflectcfg.CodeOnlyDoc{
		{Option: "WithHook", Type: "func()", Description: "Adds a hook that runs after start"},
		// declared on an unexported field
		{Option: "WithMigrations", Type: "fs.FS, string", Description: "Sets the embedded migration files and the directory holding them"},
	}, m.CodeOnly)
}

// Without readable source nothing can be verified, so tagged options are
// kept, typed by their field.
func TestReflectCodeOnlyWithoutSource(t *testing.T) {
	t.Parallel()

	type config struct {
		Hooks  []func() `code_only:"WithHook" koanf:"-"`
		Logger any      `code_only:"true"     koanf:"-"`
	}

	m := reflectcfg.Reflect([]reflectcfg.Entry{{Path: widgetPath, Config: config{}}}).Modules[0]

	testza.AssertEqual(t, []reflectcfg.CodeOnlyDoc{
		{Option: "WithHook", Type: "[]func()"},
		{Option: "WithLogger", Type: "any"},
	}, m.CodeOnly)
}
