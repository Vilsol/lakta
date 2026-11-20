package fiberserver

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/gofiber/fiber/v3"
	"github.com/knadh/koanf/v2"
)

const nativeReadTimeout = "read_timeout"

func fiberKoanf(t *testing.T, values map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"http": map[string]any{"fiber": map[string]any{config.DefaultInstanceName: values}}},
	}), nil))

	return k
}

func TestNative_ReachesFiberConfig(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(fiberKoanf(t, map[string]any{config.NativeKey: map[string]any{
		"stream_request_body":        true,
		"case_sensitive":             "true",
		"concurrency":                1024,
		"request_methods":            []any{"GET", "PURGE"},
		"compressed_file_suffixes":   map[string]any{"zstd": ".zst"},
		"color_scheme":               map[string]any{"red": "x"},
		"disable_header_normalizing": true,
	}})))

	cfg := m.config.ToFiberConfig()
	testza.AssertTrue(t, cfg.StreamRequestBody)
	testza.AssertTrue(t, cfg.CaseSensitive)
	testza.AssertEqual(t, 1024, cfg.Concurrency)
	testza.AssertEqual(t, []string{"GET", "PURGE"}, cfg.RequestMethods)
	testza.AssertEqual(t, map[string]string{"zstd": ".zst"}, cfg.CompressedFileSuffixes)
	testza.AssertEqual(t, "x", cfg.ColorScheme.Red)
	testza.AssertTrue(t, cfg.DisableHeaderNormalizing)
	testza.AssertFalse(t, cfg.StrictRouting)
}

// Lowest first: WithDefaults, the native block, the module's own keys.
func TestNative_Precedence(t *testing.T) {
	t.Parallel()

	m := NewModule(WithDefaults(fiber.Config{ServerHeader: "code", StrictRouting: true, ReadTimeout: time.Second}))
	testza.AssertNil(t, m.LoadConfig(fiberKoanf(t, map[string]any{
		nativeReadTimeout: "7s",
		config.NativeKey:  map[string]any{"server_header": "native"},
	})))

	cfg := m.config.ToFiberConfig()
	testza.AssertEqual(t, "native", cfg.ServerHeader)
	testza.AssertTrue(t, cfg.StrictRouting)
	testza.AssertEqual(t, 7*time.Second, cfg.ReadTimeout)
	testza.AssertEqual(t, NewDefaultConfig().BodyLimit, cfg.BodyLimit)
}

func TestNative_ReservedFieldsExistInFiberConfig(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	native := func(values map[string]any) error {
		return NewModule().LoadConfig(fiberKoanf(t, map[string]any{config.NativeKey: values}))
	}

	err := native(map[string]any{"server_heder": "x"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key modules.http.fiber.default.native.server_heder (did you mean "server_header"?)`)

	// A function field is not a key.
	testza.AssertNotNil(t, native(map[string]any{"error_handler": "x"}))

	err = native(map[string]any{nativeReadTimeout: "5s"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.http.fiber.default.read_timeout")

	err = native(map[string]any{"concurrency": "many"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "key modules.http.fiber.default.native.concurrency must be of type int")
}
