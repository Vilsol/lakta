package connect_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
	"github.com/Vilsol/lakta/pkg/testkit"
)

func TestConfig_UnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{"http": map[string]any{"connect": map[string]any{
		"default": map[string]any{"read_timout": "5s"},
	}}}}

	err := testkit.NewSlice(t, connectmod.NewModule()).WithConfig(data).Start().Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.http.connect.default.read_timout")
}

func TestConfig_DefaultsAreOnNewDefaultConfig(t *testing.T) {
	t.Parallel()

	c := connectmod.NewDefaultConfig()

	testza.AssertEqual(t, http.DefaultMaxHeaderBytes, c.MaxHeaderBytes)
	testza.AssertEqual(t, 10*time.Second, c.ReadHeaderTimeout)
	testza.AssertEqual(t, time.Duration(0), c.ReadTimeout)
	testza.AssertEqual(t, 0, c.ReadMaxBytes)
	testza.AssertNil(t, c.Validate())
}

func TestConfig_Validate(t *testing.T) {
	t.Parallel()

	for want, option := range map[string]connectmod.Option{
		"host":             func(c *connectmod.Config) { c.Host = "localhost" },
		"max_header_bytes": func(c *connectmod.Config) { c.MaxHeaderBytes = 0 },
	} {
		err := connectmod.NewModule(option).ValidateConfig()
		testza.AssertNotNil(t, err, want)
		testza.AssertContains(t, err.Error(), want)
	}

	// Zero switches the header timeout off instead of restoring the default.
	testza.AssertNil(t, connectmod.NewModule(func(c *connectmod.Config) { c.ReadHeaderTimeout = 0 }).ValidateConfig())
}
