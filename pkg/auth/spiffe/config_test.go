package spiffe_test

import (
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/auth/spiffe"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const (
	modulePath  = "modules.auth.spiffe.default"
	agentSocket = "unix:///agent.sock"
)

func loadedModule(t *testing.T, data map[string]any) (*spiffe.Module, error) {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"auth": map[string]any{"spiffe": map[string]any{"default": data}}},
	}), nil))

	m := spiffe.NewModule()

	return m, m.LoadConfig(k) //nolint:wrapcheck // tests assert on the module's own error
}

func TestLoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()

	_, err := loadedModule(t, map[string]any{"socket": agentSocket})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), modulePath+".socket")
}

func TestValidate_SocketPathAndTrustDomainRequired(t *testing.T) {
	t.Parallel()

	err := spiffe.NewModule().ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), modulePath+".socket_path is required")
	testza.AssertContains(t, err.Error(), modulePath+".trust_domain is required")

	m, err := loadedModule(t, map[string]any{"socket_path": agentSocket, "trust_domain": trustDomain})
	testza.AssertNoError(t, err)
	testza.AssertNoError(t, m.ValidateConfig())
}

func TestValidate_MalformedTrustDomain(t *testing.T) {
	t.Parallel()

	m, err := loadedModule(t, map[string]any{"socket_path": agentSocket, "trust_domain": "not a domain"})
	testza.AssertNoError(t, err)

	err = m.ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "invalid trust_domain")
}
