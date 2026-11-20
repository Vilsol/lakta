package verifier

import (
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/samber/oops"
)

// maxClockSkew is the largest clock_skew accepted: a wider window would let
// long-expired tokens through.
const maxClockSkew = 5 * time.Minute

// staticAlgorithm is the only algorithm the static-key dev path accepts.
const staticAlgorithm = "HS256"

// defaultScopeClaim is the OAuth scope claim path used when none is configured.
const defaultScopeClaim = "scope"

// Config is unmarshaled from modules.auth.verifier.<instance>.
type Config struct {
	Name    string         `koanf:"-"`
	Issuers []IssuerConfig `koanf:"issuers" reload:"true"`

	// StaticKey is the HS256 dev path; it is active only while Secret is set.
	StaticKey StaticKey `koanf:"static_key" reload:"true"`

	ScopeClaim string `koanf:"scope_claim" reload:"true"`
	RolesClaim string `koanf:"roles_claim" reload:"true"`
}

// IssuerConfig is one trusted JWKS/OIDC issuer.
type IssuerConfig struct {
	// Issuer is matched against the token iss exactly (no prefix/substring).
	Issuer string `koanf:"issuer" required:"true"`
	// Audience is the set the token aud must intersect.
	Audience []string `koanf:"audience" required:"true"`
	// JWKSURL is the JWKS endpoint; empty triggers OIDC discovery from Issuer.
	JWKSURL string `koanf:"jwks_url"`
	// Algorithms is a hard allowlist, e.g. [RS256, ES256]; alg:none is rejected.
	Algorithms []string `koanf:"algorithms" required:"true"`
	// ClockSkew is the tolerance on time claims, at most 5m. Zero means 1m:
	// issuers are list entries, so WithDefaults fills it instead of
	// NewDefaultConfig.
	ClockSkew time.Duration `koanf:"clock_skew"`

	// TokenType, when set, requires the payload claim "typ" to equal it
	// (Keycloak access tokens carry typ=Bearer; refresh/ID tokens do not).
	TokenType string `koanf:"token_type"`
}

// WithDefaults returns c with what an issuer entry leaves unset filled in.
func (c IssuerConfig) WithDefaults() IssuerConfig {
	if c.ClockSkew == 0 {
		c.ClockSkew = time.Minute
	}
	return c
}

// Validate checks the rules tags cannot express.
func (c IssuerConfig) Validate() error {
	return validateClockSkew(c.ClockSkew)
}

// StaticKey is the isolated HS256 dev path, allow-only under Profiles.
type StaticKey struct {
	Algorithm string `enum:"HS256" koanf:"algorithm"`
	// Secret enables the static key when set.
	Secret string `koanf:"secret" secret:"true"`
	// Profiles lists the runtime profiles the secret may load under; under any
	// other profile, or none, startup is refused.
	Profiles []string `koanf:"profiles"`
	// ClockSkew is the tolerance on time claims, at most 5m.
	ClockSkew time.Duration `koanf:"clock_skew"`
}

// Validate checks the rules tags cannot express.
func (c StaticKey) Validate() error {
	return validateClockSkew(c.ClockSkew)
}

func (c StaticKey) active() bool {
	return c.Secret != ""
}

func validateClockSkew(skew time.Duration) error {
	if skew < 0 || skew > maxClockSkew {
		return oops.Errorf("clock_skew must be between 0 and %s, got %s", maxClockSkew, skew)
	}
	return nil
}

// Option configures the Module.
type Option func(*Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(c *Config) { c.Name = name }
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name: config.DefaultInstanceName,
		StaticKey: StaticKey{
			Algorithm: staticAlgorithm,
			Profiles:  []string{"dev", "local", "test"},
			ClockSkew: time.Minute,
		},
		ScopeClaim: defaultScopeClaim,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}
