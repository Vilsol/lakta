package management

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

func managementKoanf(t *testing.T, values map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"http": map[string]any{"management": map[string]any{config.DefaultInstanceName: values}}},
	}), nil))

	return k
}

func TestNative_ReachesHTTPServer(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(managementKoanf(t, map[string]any{
		"read_header_timeout": "2s",
		config.NativeKey: map[string]any{
			"idle_timeout":     "90s",
			"max_header_bytes": 4096,
			"http2":            map[string]any{"max_concurrent_streams": 50},
		},
	})))

	server := m.config.HTTPServer()
	testza.AssertEqual(t, 90*time.Second, server.IdleTimeout)
	testza.AssertEqual(t, 4096, server.MaxHeaderBytes)
	testza.AssertEqual(t, 50, server.HTTP2.MaxConcurrentStreams)
	// The module's own key is applied as well; what has no key keeps net/http's zero.
	testza.AssertEqual(t, 2*time.Second, server.ReadHeaderTimeout)
	testza.AssertEqual(t, time.Duration(0), server.WriteTimeout)

	testza.AssertNil(t, NewModule().config.HTTPServer().HTTP2)
}

func TestNative_ReservedFieldsExistInHTTPServer(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	native := func(values map[string]any) error {
		return NewModule().LoadConfig(managementKoanf(t, map[string]any{config.NativeKey: values}))
	}

	err := native(map[string]any{"idle_timout": "90s"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key modules.http.management.default.native.idle_timout (did you mean "idle_timeout"?)`)

	err = native(map[string]any{"read_header_timeout": "1s"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.http.management.default.read_header_timeout")

	err = native(map[string]any{"addr": ":1"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.http.management.default.host")

	// The server is plaintext: its TLS config is not configurable.
	err = native(map[string]any{"tls_config": map[string]any{"server_name": "x"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "key modules.http.management.default.native.tls_config cannot be set")
}
