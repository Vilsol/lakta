package reflectcfg_test

import (
	"bytes"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/reflectcfg"
	"github.com/Vilsol/lakta/pkg/reflectcfg/testdata/shared"
	"github.com/Vilsol/lakta/pkg/reflectcfg/testdata/widget"
)

const keyWorkers = "workers"

func TestReflectNativeBlock(t *testing.T) {
	t.Parallel()

	out := reflectcfg.Reflect([]reflectcfg.Entry{{Path: widgetPath, Config: widget.NewDefaultConfig()}})
	native := fieldByKey(t, out.Modules[0].Fields, config.NativeKey)

	testza.AssertTrue(t, native.Native)
	testza.AssertEqual(t, "shared.Engine", native.Type)
	testza.AssertContains(t, native.Description, "shared.Engine")
	testza.AssertEqual(t, "", native.EnvVar)

	keys := make([]string, len(native.Fields))
	for i, f := range native.Fields {
		keys[i] = f.Key
		testza.AssertFalse(t, f.Reloadable)
	}
	// host is the config's own key and on_error a function: neither is listed.
	testza.AssertEqual(t, []string{"max_jobs", keyWorkers, "idle_timeout", "mode", "queues", "labels", "verbose", "pool"}, keys)

	// A default is shown only where the config sets one; the rest is the library's.
	workers := fieldByKey(t, native.Fields, keyWorkers)
	testza.AssertEqual(t, "4", workers.Default)
	testza.AssertEqual(t, "int", workers.Type)
	testza.AssertEqual(t, "LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__NATIVE__WORKERS", workers.EnvVar)
	testza.AssertEqual(t, "The number of goroutines", workers.Description)

	idle := fieldByKey(t, native.Fields, "idle_timeout")
	testza.AssertEqual(t, "", idle.Default)
	testza.AssertEqual(t, "time.Duration", idle.Type)

	// A named type is documented as what is written for it; an embedded
	// struct's field takes its description from that struct.
	testza.AssertEqual(t, "int", fieldByKey(t, native.Fields, "mode").Type)
	testza.AssertEqual(t, "Caps the queue length", fieldByKey(t, native.Fields, "max_jobs").Description)

	pool := fieldByKey(t, native.Fields, "pool")
	testza.AssertEqual(t, "*shared.EnginePool", pool.Type)
	testza.AssertEqual(t, "true", fieldByKey(t, pool.Fields, "warm").Default)
	testza.AssertEqual(t, "", fieldByKey(t, pool.Fields, "min_idle").Default)
}

type nativeParts struct {
	Engine config.Native[shared.Engine]     `koanf:"engine"`
	Pool   config.Native[shared.EnginePool] `koanf:"pool"`
}

type partsConfig struct {
	Address string      `koanf:"address" native:"engine.Host"`
	Native  nativeParts `koanf:"native"  reload:"true"`
}

func TestReflectNativeParts(t *testing.T) {
	t.Parallel()

	out := reflectcfg.Reflect([]reflectcfg.Entry{{Path: widgetPath, Config: partsConfig{}}})
	native := fieldByKey(t, out.Modules[0].Fields, config.NativeKey)
	testza.AssertFalse(t, native.Native)

	engine := fieldByKey(t, native.Fields, "engine")
	testza.AssertTrue(t, engine.Native)
	testza.AssertContains(t, engine.Description, "shared.Engine")
	testza.AssertEqual(t, "LAKTA_MODULES__CUSTOM__WIDGET__<NAME>__NATIVE__ENGINE__WORKERS", fieldByKey(t, engine.Fields, keyWorkers).EnvVar)
	for _, f := range engine.Fields {
		testza.AssertNotEqual(t, "host", f.Key)
	}

	// Nothing under native is applied by a reload, whatever the block says.
	testza.AssertFalse(t, engine.Reloadable)
	testza.AssertFalse(t, fieldByKey(t, engine.Fields, keyWorkers).Reloadable)

	pool := fieldByKey(t, native.Fields, "pool")
	testza.AssertEqual(t, 2, len(pool.Fields))
}

// Describe mode reports values, so it lists the native keys that are set and
// none of the ones left to the library.
func TestDescribe_NativeListsSetKeys(t *testing.T) {
	t.Parallel()

	cfg := widget.NewDefaultConfig()

	var buf bytes.Buffer
	testza.AssertNil(t, reflectcfg.Describe(&buf, []lakta.DescribedConfig{{Path: widgetPath, Value: cfg, Default: cfg}}))

	testza.AssertContains(t, buf.String(), "key: modules.custom.widget.default.native.workers\n    type: int\n    value: \"4\"\n    default: \"4\"")
	testza.AssertContains(t, buf.String(), "key: modules.custom.widget.default.native.pool.warm")
	testza.AssertNotContains(t, buf.String(), "native.idle_timeout")
	testza.AssertNotContains(t, buf.String(), "native.pool.min_idle")

	var empty bytes.Buffer
	testza.AssertNil(t, reflectcfg.Describe(&empty, []lakta.DescribedConfig{{Path: widgetPath, Value: partsConfig{Address: "a"}}}))
	testza.AssertNotContains(t, empty.String(), "native")
}
