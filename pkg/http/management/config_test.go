package management_test

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/http/management"
	"github.com/Vilsol/lakta/pkg/testkit"
)

func TestConfig_UnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{"http": map[string]any{"management": map[string]any{
		"default": map[string]any{"prot": 9000},
	}}}}

	err := testkit.NewSlice(t, management.NewModule()).WithConfig(data).Start().Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.http.management.default.prot")
}

func TestConfig_ReadHeaderTimeoutDefault(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, 5*time.Second, management.NewDefaultConfig().ReadHeaderTimeout)

	// Zero switches the timeout off instead of restoring the default.
	testza.AssertNil(t, management.NewModule(func(c *management.Config) { c.ReadHeaderTimeout = 0 }).ValidateConfig())
}

func TestConfig_HostMustBeAnIPAddress(t *testing.T) {
	t.Parallel()

	err := management.NewModule(func(c *management.Config) { c.Host = "localhost" }).ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "host")
}
