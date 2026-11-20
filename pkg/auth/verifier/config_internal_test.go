package verifier

import (
	"context"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
	"github.com/knadh/koanf/v2"
)

const (
	modulePath   = "modules.auth.verifier.default"
	issuerKey    = "issuer"
	issuersKey   = "issuers"
	staticKeyKey = "static_key"
	clockSkewKey = "clock_skew"
	httpJWKSURL  = "http://127.0.0.1:1/jwks"
	audienceOne  = "one"
)

func moduleKoanf(t *testing.T, data map[string]any) *koanf.Koanf {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(testkit.MapProvider(map[string]any{
		"modules": map[string]any{"auth": map[string]any{"verifier": map[string]any{"default": data}}},
	}), nil))

	return k
}

func loadedModule(t *testing.T, data map[string]any) (*Module, error) {
	t.Helper()

	m := NewModule()

	return m, m.LoadConfig(moduleKoanf(t, data)) //nolint:wrapcheck // tests assert on the module's own error
}

func defaultProfiles() []string {
	return []string{"dev", "local", "test"}
}

func validIssuer() map[string]any {
	return map[string]any{issuerKey: testIssuer, "audience": []any{testAudience}, "algorithms": []any{algRS256}}
}

func TestLoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()

	_, err := loadedModule(t, map[string]any{"scope_claims": "scp"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), modulePath+".scope_claims")
}

func TestValidate_IssuerRequiredFields(t *testing.T) {
	t.Parallel()

	for _, key := range []string{issuerKey, "audience", "algorithms"} {
		issuer := validIssuer()
		delete(issuer, key)

		m, err := loadedModule(t, map[string]any{issuersKey: []any{issuer}})
		testza.AssertNoError(t, err)

		err = m.ValidateConfig()
		testza.AssertNotNil(t, err, key)
		testza.AssertContains(t, err.Error(), modulePath+".issuers.0."+key+" is required")
	}

	m, err := loadedModule(t, map[string]any{issuersKey: []any{validIssuer()}})
	testza.AssertNoError(t, err)
	testza.AssertNoError(t, m.ValidateConfig())
}

func TestValidate_ClockSkewRange(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{"-1s": false, "0s": true, "5m": true, "10m": false}
	for skew, valid := range tests {
		issuer := validIssuer()
		issuer[clockSkewKey] = skew

		for name, data := range map[string]map[string]any{
			issuerKey:    {issuersKey: []any{issuer}},
			staticKeyKey: {staticKeyKey: map[string]any{clockSkewKey: skew}},
		} {
			m, err := loadedModule(t, data)
			testza.AssertNoError(t, err)
			testza.AssertEqual(t, valid, m.ValidateConfig() == nil, name+" "+skew)
		}
	}
}

func TestValidate_StaticKeyAlgorithmEnum(t *testing.T) {
	t.Parallel()

	m, err := loadedModule(t, map[string]any{staticKeyKey: map[string]any{"algorithm": "RS256"}})
	testza.AssertNoError(t, err)

	err = m.ValidateConfig()
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), modulePath+".static_key.algorithm must be one of HS256")
}

func TestNewDefaultConfig_StaticKeyDefaultsAndOverrides(t *testing.T) {
	t.Parallel()

	cfg := NewDefaultConfig()
	testza.AssertEqual(t, staticAlgorithm, cfg.StaticKey.Algorithm)
	testza.AssertEqual(t, defaultProfiles(), cfg.StaticKey.Profiles)
	testza.AssertEqual(t, time.Minute, cfg.StaticKey.ClockSkew)
	testza.AssertFalse(t, cfg.StaticKey.active())

	m, err := loadedModule(t, map[string]any{staticKeyKey: map[string]any{"profiles": []any{}, clockSkewKey: "0s"}})
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, 0, len(m.config.StaticKey.Profiles))
	testza.AssertEqual(t, time.Duration(0), m.config.StaticKey.ClockSkew)
	testza.AssertNoError(t, m.ValidateConfig())

	// The override must not write through to the defaults of other instances.
	testza.AssertEqual(t, defaultProfiles(), NewDefaultConfig().StaticKey.Profiles)
}

func TestIssuerConfig_WithDefaults(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, time.Minute, IssuerConfig{}.WithDefaults().ClockSkew)
	testza.AssertEqual(t, 10*time.Second, IssuerConfig{ClockSkew: 10 * time.Second}.WithDefaults().ClockSkew)

	testza.AssertNotNil(t, config.Validate(&IssuerConfig{
		Issuer: testIssuer, Audience: []string{testAudience}, Algorithms: []string{algRS256}, ClockSkew: maxClockSkew + time.Second,
	}, issuerKey))
}

func TestOnReload_InvalidConfigLeavesLiveVerifiersUntouched(t *testing.T) {
	t.Parallel()

	issuer := func(audience, skew string) map[string]any {
		entry := validIssuer()
		entry["jwks_url"] = httpJWKSURL
		entry["audience"] = []any{audience}
		entry[clockSkewKey] = skew

		return map[string]any{issuersKey: []any{entry}}
	}

	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), testProfile)

	m, err := loadedModule(t, issuer(audienceOne, "1m"))
	testza.AssertNoError(t, err)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	live := func() []string { return m.registry.state.Load().issuers[testIssuer].audience }

	m.OnReload(moduleKoanf(t, issuer("two", "10m")))
	testza.AssertEqual(t, []string{audienceOne}, live())
	testza.AssertEqual(t, []string{audienceOne}, m.config.Issuers[0].Audience)

	m.OnReload(moduleKoanf(t, issuer("two", "1m")))
	testza.AssertEqual(t, []string{"two"}, live())
}

func TestOnReload_RemovedKeysFallBackToWhatCodeSet(t *testing.T) {
	t.Parallel()

	const (
		rolesClaimKey = "roles_claim"
		codeRoles     = "realm_access.roles"
	)

	entry := validIssuer()
	entry["jwks_url"] = httpJWKSURL

	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), testProfile)

	m := NewModule(func(c *Config) { c.RolesClaim = codeRoles })
	testza.AssertNoError(t, m.LoadConfig(moduleKoanf(t, map[string]any{issuersKey: []any{entry}})))
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	typed := validIssuer()
	typed["jwks_url"] = entry["jwks_url"]
	typed["token_type"] = "Bearer"

	m.OnReload(moduleKoanf(t, map[string]any{issuersKey: []any{typed}, rolesClaimKey: "groups", "scope_claim": "scp"}))

	state := m.registry.state.Load()
	testza.AssertEqual(t, "groups", state.rolesClaim)
	testza.AssertEqual(t, "scp", state.scopeClaim)
	testza.AssertEqual(t, "Bearer", state.issuers[testIssuer].tokenType)

	// Keys the config no longer sets go back to the code-set value or the default.
	m.OnReload(moduleKoanf(t, map[string]any{issuersKey: []any{entry}}))

	state = m.registry.state.Load()
	testza.AssertEqual(t, codeRoles, state.rolesClaim)
	testza.AssertEqual(t, defaultScopeClaim, state.scopeClaim)
	testza.AssertEqual(t, "", state.issuers[testIssuer].tokenType)
}

func TestOnReload_RefusesWhatTheProductionProfileForbids(t *testing.T) {
	t.Parallel()

	issuer := func(audience, jwksURL string) map[string]any {
		entry := validIssuer()
		entry["jwks_url"] = jwksURL
		entry["audience"] = []any{audience}

		return map[string]any{issuersKey: []any{entry}}
	}

	h := testkit.NewHarness(t)
	lakta.ProvideValue(h.Ctx(), config.Profile("prod"))

	m, err := loadedModule(t, issuer(audienceOne, "https://127.0.0.1:1/jwks"))
	testza.AssertNoError(t, err)
	testza.AssertNoError(t, lakta.InitModule(h.Ctx(), m))
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })

	live := func() []string { return m.registry.state.Load().issuers[testIssuer].audience }

	// Init would refuse a plain-http JWKS URL in production; so must a reload.
	m.OnReload(moduleKoanf(t, issuer("two", httpJWKSURL)))
	testza.AssertEqual(t, []string{audienceOne}, live())

	m.OnReload(moduleKoanf(t, issuer("two", "https://127.0.0.1:1/jwks")))
	testza.AssertEqual(t, []string{"two"}, live())
}
