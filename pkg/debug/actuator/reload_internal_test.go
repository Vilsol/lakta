package actuator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
)

func writeConfigFile(t *testing.T, path, greeting string) {
	t.Helper()
	testza.AssertNoError(t, os.WriteFile(path, []byte("app:\n  greeting: "+greeting+"\n"), 0o600))
}

func configGreeting(t *testing.T, act *Module) any {
	t.Helper()

	resp, err := act.app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/config", nil))
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, http.StatusOK, resp.StatusCode)

	app, _ := decodeJSON[ConfigResponse](t, resp).Values["app"].(map[string]any)
	return app["greeting"]
}

// A reload makes the config module swap in a new koanf instance, so the
// endpoint must not keep serving the one captured at Init.
func TestConfigEndpointServesReloadedConfig(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "lakta.yaml")
	writeConfigFile(t, path, "before")

	// Cancelling stops the config module's file watcher.
	ctx, cancel := context.WithCancel(lakta.NewContext(context.Background()))
	t.Cleanup(cancel)

	cfg := config.NewModule(
		config.WithConfigDirs(filepath.Dir(path)),
		config.WithEnvPrefix("LAKTA_ACTUATOR_RELOAD_TEST_"),
		config.WithDebounceDelay(10*time.Millisecond),
		config.WithProfile(""),
	)
	testza.AssertNoError(t, lakta.InitModule(ctx, cfg))

	act := NewModule(func(c *Config) { c.Enabled = true })
	testza.AssertNoError(t, lakta.InitModule(ctx, act))
	testza.AssertNotNil(t, act.configModule)
	testza.AssertEqual(t, "before", configGreeting(t, act))

	writeConfigFile(t, path, "after")

	deadline := time.Now().Add(5 * time.Second)
	for configGreeting(t, act) != "after" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	testza.AssertEqual(t, "after", configGreeting(t, act))
	testza.AssertFalse(t, act.koanf == cfg.Koanf(), "the reload must have replaced the instance captured at Init")
}
