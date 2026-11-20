package connectclient_test

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	connectclient "github.com/Vilsol/lakta/pkg/http/connect/client"
	"github.com/Vilsol/lakta/pkg/testkit"
)

const downstreamURL = "https://dbsvc.errs.svc:8080"

func TestConfig_UnknownKeyFailsLoading(t *testing.T) {
	t.Parallel()

	data := map[string]any{"modules": map[string]any{"http": map[string]any{"connect_client": map[string]any{
		"default": map[string]any{"base_url": downstreamURL, "max_deadlin": "5s"},
	}}}}

	err := testkit.NewSlice(t, connectclient.NewModule()).WithConfig(data).Start().Shutdown()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.http.connect_client.default.max_deadlin")
}

func TestConfig_BaseURLIsRequired(t *testing.T) {
	t.Parallel()

	err := connectclient.NewModule().ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "modules.http.connect_client.default.base_url is required")
}

func TestConfig_ClientCredentialsNeedEveryPart(t *testing.T) {
	t.Parallel()

	base := func(c *connectclient.Config) { c.BaseURL = downstreamURL }

	err := connectclient.NewModule(base, connectclient.WithClientCredentials("https://idp.test/token", "", "")).ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "client_id is required")
	testza.AssertContains(t, err.Error(), "client_secret_file is required")

	complete := connectclient.NewModule(base, connectclient.WithClientCredentials("https://idp.test/token", "svc", "/run/secrets/svc"))
	testza.AssertNil(t, complete.ValidateConfig())
}

func TestConfig_DefaultsAreOnNewDefaultConfig(t *testing.T) {
	t.Parallel()

	c := connectclient.NewDefaultConfig()
	testza.AssertEqual(t, 30*time.Second, c.MaxDeadline)
	testza.AssertEqual(t, 5*time.Second, c.TokenTimeout)

	// Zero means no cap and no token timeout, and is accepted as such.
	uncapped := connectclient.NewModule(func(c *connectclient.Config) {
		c.BaseURL = downstreamURL
		c.MaxDeadline = 0
		c.TokenTimeout = 0
	})
	testza.AssertNil(t, uncapped.ValidateConfig())
}
