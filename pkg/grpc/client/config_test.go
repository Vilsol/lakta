package grpcclient_test

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	"github.com/Vilsol/lakta/pkg/testkit"
)

func TestConfig_UnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{"grpc": map[string]any{"client": map[string]any{
		"default": map[string]any{"targte": "localhost:1"},
	}}}}

	err := testkit.NewSlice(t, grpcclient.NewModule()).WithConfig(data).Start().Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.grpc.client.default.targte")
}

func TestConfig_KeepaliveDefaults(t *testing.T) {
	t.Parallel()

	c := grpcclient.NewDefaultConfig()

	testza.AssertEqual(t, grpcclient.Keepalive{Time: 30 * time.Second, Timeout: 20 * time.Second}, c.Keepalive)
	testza.AssertNil(t, c.Keepalive.Validate())
}

func TestConfig_KeepaliveReachesGRPC(t *testing.T) {
	t.Parallel()

	c := grpcclient.NewConfig(func(c *grpcclient.Config) {
		c.Keepalive.Time = time.Minute
		c.Keepalive.Timeout = time.Second
		c.Keepalive.PermitWithoutStream = true
	})

	params := c.KeepaliveParams()
	testza.AssertEqual(t, time.Minute, params.Time)
	testza.AssertEqual(t, time.Second, params.Timeout)
	testza.AssertTrue(t, params.PermitWithoutStream)
}

func TestConfig_Validate(t *testing.T) {
	t.Parallel()

	for want, option := range map[string]grpcclient.Option{
		"target is required": func(c *grpcclient.Config) { c.Target = "" },
		"keepalive: time":    func(c *grpcclient.Config) { c.Keepalive.Time = 5 * time.Second },
		"keepalive: timeout": func(c *grpcclient.Config) { c.Keepalive.Timeout = 0 },
	} {
		err := grpcclient.NewModule(option).ValidateConfig()
		testza.AssertNotNil(t, err, want)
		testza.AssertContains(t, err.Error(), want)
	}
}
