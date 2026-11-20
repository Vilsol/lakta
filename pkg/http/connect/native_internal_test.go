package connect

import (
	"net/http"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const nativeMaxHeaderBytes = "max_header_bytes"

func connectKoanf(t *testing.T, values map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"http": map[string]any{"connect": map[string]any{config.DefaultInstanceName: values}}},
	}), nil))

	return k
}

func TestNative_ReachesHTTPServer(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(connectKoanf(t, map[string]any{
		nativeMaxHeaderBytes: 2048,
		config.NativeKey: map[string]any{
			"idle_timeout":                    "90s",
			"disable_general_options_handler": true,
			"http2":                           map[string]any{"max_concurrent_streams": 250, "ping_timeout": "15s"},
		},
	})))

	server := m.config.HTTPServer()
	testza.AssertEqual(t, 90*time.Second, server.IdleTimeout)
	testza.AssertTrue(t, server.DisableGeneralOptionsHandler)
	testza.AssertEqual(t, 250, server.HTTP2.MaxConcurrentStreams)
	testza.AssertEqual(t, 15*time.Second, server.HTTP2.PingTimeout)
	// The module's own keys are applied as well; what has no key keeps net/http's zero.
	testza.AssertEqual(t, 2048, server.MaxHeaderBytes)
	testza.AssertEqual(t, NewDefaultConfig().ReadHeaderTimeout, server.ReadHeaderTimeout)
	testza.AssertEqual(t, time.Duration(0), server.WriteTimeout)

	defaults := NewModule().config.HTTPServer()
	testza.AssertNil(t, defaults.HTTP2)
	testza.AssertEqual(t, http.DefaultMaxHeaderBytes, defaults.MaxHeaderBytes)
}

func TestNative_ReservedFieldsExistInHTTPServer(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	native := func(values map[string]any) error {
		return NewModule().LoadConfig(connectKoanf(t, map[string]any{config.NativeKey: values}))
	}

	err := native(map[string]any{"http2": map[string]any{"max_concurent_streams": 1}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(),
		`key modules.http.connect.default.native.http2.max_concurent_streams (did you mean "max_concurrent_streams"?)`)

	for key, owner := range map[string]string{"read_header_timeout": "read_header_timeout", nativeMaxHeaderBytes: nativeMaxHeaderBytes, "addr": "host"} {
		err = native(map[string]any{key: "1"})
		testza.AssertNotNil(t, err)
		testza.AssertContains(t, err.Error(), "use modules.http.connect.default."+owner)
	}

	err = native(map[string]any{"tls_config": map[string]any{"server_name": "x"}})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use modules.http.connect.default.tls")
}
