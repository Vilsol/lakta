package httpclient

import (
	"net/http"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

func clientKoanf(t *testing.T, values map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNil(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"http": map[string]any{"client": map[string]any{config.DefaultInstanceName: values}}},
	}), nil))

	return k
}

func TestNative_ReachesHTTPTransport(t *testing.T) {
	t.Parallel()

	m := NewModule()
	testza.AssertNil(t, m.LoadConfig(clientKoanf(t, map[string]any{
		config.NativeKey: map[string]any{
			"max_idle_conns":          7,
			"max_idle_conns_per_host": 5,
			"idle_conn_timeout":       "15s",
			"tls_client_config":       map[string]any{"server_name": "upstream.internal"},
		},
	})))

	transport := m.config.HTTPTransport()
	testza.AssertEqual(t, 7, transport.MaxIdleConns)
	testza.AssertEqual(t, 5, transport.MaxIdleConnsPerHost)
	testza.AssertEqual(t, 15*time.Second, transport.IdleConnTimeout)
	testza.AssertEqual(t, "upstream.internal", transport.TLSClientConfig.ServerName)

	// What has no key keeps the value of net/http's default transport.
	std, _ := http.DefaultTransport.(*http.Transport)
	testza.AssertEqual(t, std.TLSHandshakeTimeout, transport.TLSHandshakeTimeout)
	testza.AssertEqual(t, std.MaxIdleConns, NewModule().config.HTTPTransport().MaxIdleConns)
	testza.AssertNotNil(t, transport.Proxy)
}

func TestNative_ReservedFieldsExistInHTTPTransport(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(NewDefaultConfig()))
}

func TestNative_IsStrict(t *testing.T) {
	t.Parallel()

	err := NewModule().LoadConfig(clientKoanf(t, map[string]any{config.NativeKey: map[string]any{"max_idle_connections": 7}}))
	testza.AssertNotNil(t, err)
}

func TestDefaultConfigs_AreEqual(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, NewDefaultConfig(), NewDefaultConfig())
}
