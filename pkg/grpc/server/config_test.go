package grpcserver_test

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/testkit"
)

func TestConfig_UnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{"grpc": map[string]any{"server": map[string]any{
		"default": map[string]any{"keepalive": map[string]any{"tiem": "1m"}}, //nolint:misspell // deliberate typo: the test checks unknown keys are rejected
	}}}}

	err := testkit.NewSlice(t, grpcserver.NewModule()).WithConfig(data).Start().Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.grpc.server.default.keepalive.tiem")
}

func TestConfig_KeepaliveDefaults(t *testing.T) {
	t.Parallel()

	c := grpcserver.NewDefaultConfig()

	testza.AssertEqual(t, grpcserver.Keepalive{
		MaxConnectionIdle:   5 * time.Minute,
		Time:                2 * time.Hour,
		Timeout:             20 * time.Second,
		MinTime:             30 * time.Second,
		PermitWithoutStream: true,
	}, c.Keepalive)
	testza.AssertNil(t, c.Keepalive.Validate())
}

func TestConfig_KeepaliveReachesGRPC(t *testing.T) {
	t.Parallel()

	c := grpcserver.NewConfig(func(c *grpcserver.Config) {
		c.Keepalive.MaxConnectionIdle = 0
		c.Keepalive.Time = time.Minute
		c.Keepalive.MinTime = 10 * time.Second
		c.Keepalive.PermitWithoutStream = false
	})
	testza.AssertNil(t, c.Keepalive.Validate())

	params := c.KeepaliveServerParameters()
	testza.AssertEqual(t, time.Duration(0), params.MaxConnectionIdle)
	testza.AssertEqual(t, time.Minute, params.Time)
	testza.AssertEqual(t, 20*time.Second, params.Timeout)

	policy := c.KeepaliveEnforcementPolicy()
	testza.AssertEqual(t, 10*time.Second, policy.MinTime)
	testza.AssertFalse(t, policy.PermitWithoutStream)
}

func TestConfig_Validate(t *testing.T) {
	t.Parallel()

	for want, option := range map[string]grpcserver.Option{
		"host":                         func(c *grpcserver.Config) { c.Host = "localhost" },
		"keepalive: max_connection_id": func(c *grpcserver.Config) { c.Keepalive.MaxConnectionIdle = -time.Second },
		"keepalive: time":              func(c *grpcserver.Config) { c.Keepalive.Time = 0 },
		"keepalive: timeout":           func(c *grpcserver.Config) { c.Keepalive.Timeout = 0 },
		"keepalive: min_time":          func(c *grpcserver.Config) { c.Keepalive.MinTime = 0 },
	} {
		err := grpcserver.NewModule(option).ValidateConfig()
		testza.AssertNotNil(t, err, want)
		testza.AssertContains(t, err.Error(), want)
	}
}
