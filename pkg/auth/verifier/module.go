package verifier

import (
	"context"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/hellofresh/health-go/v5"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// profileEnvVar is the fallback active-profile signal when no config module
// provides config.Profile in DI.
const profileEnvVar = "LAKTA_PROFILE"

// Module provides a *Registry at modules.auth.verifier.<instance> via DI.
type Module struct {
	config.Base[Config]

	config   Config
	registry *Registry
	profile  config.Profile

	cacheCancel context.CancelFunc
}

// NewModule creates a new auth verifier module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryAuth, "verifier", m.config.Name, &m.config)

	return m
}

// Init builds the Registry from config and provides it into DI. Under a
// production profile it refuses configurations that only make sense in
// development. When a *health.Health is in DI, it registers a readiness check
// that passes once every issuer's keys have loaded.
func (m *Module) Init(ctx context.Context, profile lakta.Optional[config.Profile], h lakta.Optional[*health.Health]) (*Registry, error) {
	m.profile = activeProfile(profile)

	if err := checkProduction(m.profile, m.config); err != nil {
		return nil, err
	}

	state, cancel, err := m.buildState(ctx, m.config)
	if err != nil {
		return nil, err
	}

	m.cacheCancel = cancel
	m.registry = &Registry{}
	m.registry.state.Store(state)

	if checks, ok := h.Get(); ok {
		if rerr := checks.Register(health.Config{Name: "auth-verifier-" + m.Name(), Check: m.registry.Ready}); rerr != nil {
			return nil, oops.Wrapf(rerr, "auth: failed to register readiness check")
		}
	}

	return m.registry, nil
}

// activeProfile prefers the config module's profile and falls back to the env var.
func activeProfile(profile lakta.Optional[config.Profile]) config.Profile {
	if p, ok := profile.Get(); ok {
		return p
	}
	return config.Profile(os.Getenv(profileEnvVar))
}

// checkProduction rejects development-only settings under a production profile.
func checkProduction(profile config.Profile, cfg Config) error {
	if !profile.IsProduction() {
		return nil
	}
	if len(cfg.Issuers) == 0 {
		return oops.Errorf("auth: no issuers configured under production profile %q", profile)
	}
	if cfg.StaticKey.active() {
		return oops.Errorf("auth: static_key is not permitted under production profile %q", profile)
	}
	for _, ic := range cfg.Issuers {
		if !strings.HasPrefix(ic.Issuer, "https://") {
			return oops.Errorf("auth: issuer %q must use https under production profile %q", ic.Issuer, profile)
		}
		if ic.JWKSURL != "" && !strings.HasPrefix(ic.JWKSURL, "https://") {
			return oops.Errorf("auth: jwks_url %q must use https under production profile %q", ic.JWKSURL, profile)
		}
	}
	return nil
}

// buildState constructs the verifier set (JWKS caches + static key) for cfg.
// The returned cancel stops the background JWKS refresh goroutines.
func (m *Module) buildState(ctx context.Context, cfg Config) (*registryState, context.CancelFunc, error) {
	// Detach from the request scope so background refresh outlives Init, but keep
	// the parent's values (logger, etc.).
	cacheCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	issuers := buildIssuers(cacheCtx, cfg.Issuers)

	static, err := m.buildStatic(ctx, cfg.StaticKey)
	if err != nil {
		cancel()
		return nil, nil, err
	}

	return &registryState{
		issuers:    issuers,
		staticKey:  static,
		scopeClaim: cfg.ScopeClaim,
		rolesClaim: cfg.RolesClaim,
	}, cancel, nil
}

// buildIssuers creates one lazily loaded keyset per issuer and starts its
// background loader on ctx. No network access happens here: discovery and the
// first fetch run in the background (or on first Verify), so the service
// starts while the identity provider is down.
func buildIssuers(ctx context.Context, configs []IssuerConfig) map[string]*issuerVerifier {
	issuers := make(map[string]*issuerVerifier, len(configs))
	for i := range configs {
		ic := configs[i].WithDefaults()

		keys := newLazyKeys(ic.Issuer, ic.JWKSURL)
		go keys.run(ctx)

		issuers[ic.Issuer] = &issuerVerifier{
			issuer:    ic.Issuer,
			audience:  ic.Audience,
			algs:      ic.Algorithms,
			keys:      keys,
			clockSkew: ic.ClockSkew,
			tokenType: ic.TokenType,
		}
	}

	return issuers
}

// buildStatic enforces the profile allowlist and constructs the isolated HS256
// verifier, or returns nil when static_key has no secret.
func (m *Module) buildStatic(ctx context.Context, sk StaticKey) (*staticVerifier, error) {
	if !sk.active() {
		return nil, nil
	}

	active := string(m.profile)
	if active == "" {
		return nil, oops.Errorf("auth: static_key is configured but %s is unset; refusing to load the dev key (fail-safe)", profileEnvVar)
	}
	if !slices.Contains(sk.Profiles, active) {
		return nil, oops.Errorf("auth: static_key is not permitted under profile %q (allowed profiles: %v)", active, sk.Profiles)
	}

	slox.Warn(ctx, "auth: static_key HS256 dev secret is ENABLED — never enable this in production",
		slog.String("profile", active))

	return &staticVerifier{
		secret:    []byte(sk.Secret),
		clockSkew: sk.ClockSkew,
	}, nil
}

// discoverJWKS resolves an issuer's jwks_uri via OIDC discovery (discovery-only;
// no token verification happens here).
func discoverJWKS(ctx context.Context, issuer string) (string, error) {
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return "", oops.Wrapf(err, "auth: oidc discovery failed for issuer %q", issuer)
	}
	var claims struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err := provider.Claims(&claims); err != nil {
		return "", oops.Wrapf(err, "auth: failed to read oidc discovery document for %q", issuer)
	}
	if claims.JWKSURL == "" {
		return "", oops.Errorf("auth: oidc discovery for %q returned no jwks_uri", issuer)
	}
	return claims.JWKSURL, nil
}

// OnReload rebuilds the verifiers only when issuers/audience/static_key (or the
// claim paths) change; JWKS rotation is already automatic via the cache.
func (m *Module) OnReload(k *koanf.Koanf) {
	ctx := context.Background()

	// A fresh copy, not the current config: the live verifiers hold its lists,
	// which decoding would write into even when the reload is then rejected.
	newCfg := m.CodeConfig()
	if err := config.UnmarshalKoanf(&newCfg, k, m.ConfigPath()); err != nil {
		slox.Error(ctx, "auth: config reload failed to unmarshal; keeping previous verifiers", slog.Any("error", err))
		return
	}

	if err := config.Validate(&newCfg, m.ConfigPath()); err != nil {
		slox.Error(ctx, "auth: reloaded config is invalid; keeping previous verifiers", slog.Any("error", err))
		return
	}

	// The production rules Init enforces hold for every later config too.
	if err := checkProduction(m.profile, newCfg); err != nil {
		slox.Error(ctx, "auth: reloaded config is refused under this profile; keeping previous verifiers", slog.Any("error", err))
		return
	}

	if !relevantConfigChanged(m.config, newCfg) {
		return
	}

	state, cancel, err := m.buildState(ctx, newCfg)
	if err != nil {
		slox.Error(ctx, "auth: config reload failed to rebuild verifiers; keeping previous", slog.Any("error", err))
		return
	}

	m.config = newCfg
	m.registry.state.Store(state)
	if m.cacheCancel != nil {
		m.cacheCancel()
	}
	m.cacheCancel = cancel
}

// relevantConfigChanged reports whether a reload touches fields that require
// rebuilding the verifiers.
func relevantConfigChanged(oldCfg, newCfg Config) bool {
	return !reflect.DeepEqual(oldCfg.Issuers, newCfg.Issuers) ||
		!reflect.DeepEqual(oldCfg.StaticKey, newCfg.StaticKey) ||
		oldCfg.ScopeClaim != newCfg.ScopeClaim ||
		oldCfg.RolesClaim != newCfg.RolesClaim
}

// Shutdown stops the background JWKS refresh.
func (m *Module) Shutdown(_ context.Context) error {
	if m.cacheCancel != nil {
		m.cacheCancel()
	}
	return nil
}
