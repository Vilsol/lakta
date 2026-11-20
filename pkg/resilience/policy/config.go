package policy

import (
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/failsafe-go/failsafe-go"
	"github.com/failsafe-go/failsafe-go/adaptivelimiter"
	"github.com/failsafe-go/failsafe-go/bulkhead"
	"github.com/failsafe-go/failsafe-go/circuitbreaker"
	"github.com/failsafe-go/failsafe-go/hedgepolicy"
	"github.com/failsafe-go/failsafe-go/ratelimiter"
	"github.com/failsafe-go/failsafe-go/retrypolicy"
	"github.com/failsafe-go/failsafe-go/timeout"
	"github.com/samber/oops"
)

// Config represents configuration for the resilience policy [Module]
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// Policies defines the named policies this module manages. Prefer
	// snake_case names; hyphens cannot be overridden via environment
	// variables.
	Policies map[string]PolicyConfig `koanf:"policies"`

	// CodePolicies holds policies registered via WithPolicy (code-only). A
	// config entry with the same name replaces it wholesale.
	CodePolicies map[string][]failsafe.Policy[any] `code_only:"WithPolicy" koanf:"-"`
}

// PolicyConfig defines one named policy chain. Primitives compose in a fixed
// order, outermost to innermost: hedge, retry, circuit breaker, rate limit,
// adaptive limiter, bulkhead, timeout.
type PolicyConfig struct {
	// Timeout bounds each execution attempt. Zero disables it.
	Timeout time.Duration `koanf:"timeout"`

	// Retry retries failed executions.
	Retry *RetryConfig `koanf:"retry"`

	// CircuitBreaker rejects executions while failures exceed a threshold.
	CircuitBreaker *BreakerConfig `koanf:"circuit_breaker"`

	// RateLimit bounds the execution rate.
	RateLimit *RateLimitConfig `koanf:"rate_limit"`

	// Hedge starts redundant attempts after a delay to trim tail latency.
	Hedge *HedgeConfig `koanf:"hedge"`

	// AdaptiveLimiter sheds load by self-tuning a concurrency limit.
	AdaptiveLimiter *AdaptiveLimiterConfig `koanf:"adaptive_limiter"`

	// Bulkhead caps concurrency with a hard ceiling nearest the call.
	Bulkhead *BulkheadConfig `koanf:"bulkhead"`
}

// Validate checks the rules tags cannot express. Policies are map entries,
// which are validated by value, so PolicyConfig methods take value receivers.
func (pc PolicyConfig) Validate() error {
	if pc.Timeout <= 0 && pc.Retry == nil && pc.CircuitBreaker == nil && pc.RateLimit == nil &&
		pc.Hedge == nil && pc.AdaptiveLimiter == nil && pc.Bulkhead == nil {
		return oops.Errorf("policy defines no primitives")
	}
	return nil
}

// RetryConfig configures the retry primitive.
type RetryConfig struct {
	// MaxAttempts is the total number of attempts, including the first.
	MaxAttempts int `koanf:"max_attempts" required:"true"`

	// Delay is the base delay between attempts. Zero means immediate retry.
	Delay time.Duration `koanf:"delay"`

	// MaxDelay caps exponential backoff; requires Delay. Zero keeps the
	// delay fixed.
	MaxDelay time.Duration `koanf:"max_delay"`

	// Jitter randomizes each delay by up to this duration.
	Jitter time.Duration `koanf:"jitter"`
}

// Validate checks the rules tags cannot express.
func (c *RetryConfig) Validate() error {
	if c.MaxAttempts < 0 {
		return oops.Errorf("max_attempts must be at least 1")
	}
	if c.MaxDelay > 0 && c.Delay <= 0 {
		return oops.Errorf("max_delay requires delay")
	}
	return nil
}

// BreakerConfig configures the circuit breaker primitive.
type BreakerConfig struct {
	// FailureThreshold is the number of failures that opens the breaker.
	FailureThreshold int `koanf:"failure_threshold" required:"true"`

	// SuccessThreshold is the number of half-open successes that close it.
	SuccessThreshold int `koanf:"success_threshold"`

	// Delay is how long the breaker stays open before half-opening.
	Delay time.Duration `koanf:"delay"`
}

// Validate checks the rules tags cannot express.
func (c *BreakerConfig) Validate() error {
	if c.FailureThreshold < 0 {
		return oops.Errorf("failure_threshold must be at least 1")
	}
	return nil
}

// RateLimitConfig configures the rate limiter primitive.
type RateLimitConfig struct {
	// Max is the number of executions allowed per period.
	Max int `koanf:"max" required:"true"`

	// Period is the window Max applies to. Zero means one second: policies
	// are map entries, so WithDefaults fills it instead of NewDefaultConfig.
	Period time.Duration `koanf:"period"`

	// Bursty allows Max executions at once instead of smoothing them
	// evenly across the period.
	Bursty bool `koanf:"bursty"`

	// MaxWait is how long an execution may wait for a permit before being
	// rejected. Zero rejects immediately.
	MaxWait time.Duration `koanf:"max_wait"`
}

// WithDefaults returns rl with what a rate_limit block leaves unset filled in.
func (rl RateLimitConfig) WithDefaults() RateLimitConfig {
	if rl.Period == 0 {
		rl.Period = time.Second
	}
	return rl
}

// Validate checks the rules tags cannot express.
func (rl RateLimitConfig) Validate() error {
	if rl.Max < 0 {
		return oops.Errorf("max must be at least 1")
	}
	if rl.Period < 0 {
		return oops.Errorf("period must not be negative")
	}
	return nil
}

// HedgeConfig configures the hedge primitive.
type HedgeConfig struct {
	// Delay before starting a hedged attempt.
	Delay time.Duration `koanf:"delay" required:"true"`

	// MaxHedges is the max number of hedged attempts. 0 = library default (1).
	MaxHedges int `koanf:"max_hedges"`
}

// Validate checks the rules tags cannot express.
func (hc *HedgeConfig) Validate() error {
	if hc.Delay < 0 {
		return oops.Errorf("delay must be greater than zero")
	}
	if hc.MaxHedges < 0 {
		return oops.Errorf("max_hedges must not be negative")
	}
	return nil
}

// AdaptiveLimiterConfig configures the adaptive concurrency limiter (soft shed point).
type AdaptiveLimiterConfig struct {
	// Min is the minimum concurrency limit.
	Min uint `koanf:"min"`

	// Max is the maximum concurrency limit.
	Max uint `koanf:"max" required:"true"`

	// Initial is the starting limit, between Min and Max.
	Initial uint `koanf:"initial"`

	// MaxWait is how long to wait for a permit before rejecting. Zero rejects
	// immediately.
	MaxWait time.Duration `koanf:"max_wait"`

	// Queueing enables absorbing short spikes before rejecting. Nil disables it.
	Queueing *QueueingConfig `koanf:"queueing"`
}

// Validate checks the rules tags cannot express.
func (ac *AdaptiveLimiterConfig) Validate() error {
	// A zero max is reported by its required tag.
	if ac.Max > 0 && (ac.Min > ac.Initial || ac.Initial > ac.Max) {
		return oops.Errorf("require min <= initial <= max (min=%d initial=%d max=%d)", ac.Min, ac.Initial, ac.Max)
	}
	return nil
}

// QueueingConfig maps to adaptivelimiter Builder.WithQueueing(initial, max) rejection factors.
type QueueingConfig struct {
	// InitialFactor is the queue depth (times the limit) before rejections
	// begin, at least 1.
	InitialFactor float64 `koanf:"initial_factor" required:"true"`

	// MaxFactor is the queue depth (times the limit) at which all excess is
	// rejected, at least InitialFactor.
	MaxFactor float64 `koanf:"max_factor" required:"true"`
}

// Validate checks the rules tags cannot express.
func (qc *QueueingConfig) Validate() error {
	if qc.InitialFactor != 0 && qc.InitialFactor < 1 {
		return oops.Errorf("initial_factor must be at least 1")
	}
	if qc.MaxFactor != 0 && qc.MaxFactor < qc.InitialFactor {
		return oops.Errorf("max_factor must be at least initial_factor")
	}
	return nil
}

// BulkheadConfig configures the bulkhead (hard concurrency ceiling nearest the call).
type BulkheadConfig struct {
	// MaxConcurrent is the hard concurrency ceiling.
	MaxConcurrent uint `koanf:"max_concurrent" required:"true"`

	// MaxWait is how long to wait for a slot before rejecting. Zero rejects
	// immediately.
	MaxWait time.Duration `koanf:"max_wait"`
}

// Build produces the failsafe policy chain, ordered outermost to innermost:
// hedge, retry, circuit breaker, rate limit, adaptive limiter, bulkhead, timeout.
func (pc PolicyConfig) Build() ([]failsafe.Policy[any], error) {
	policies, _, err := pc.buildWithMetrics("", nil)
	return policies, err
}

// buildWithMetrics builds the chain and, when pm != nil, wires shed/hedge
// counter listeners for the named policy. It returns the adaptive limiter's
// Metrics (nil when no adaptive_limiter block) so the module can register the
// limit/inflight observable gauges. The append order encodes the composition
// order: hedge, retry, circuit breaker, rate limit, adaptive limiter, bulkhead,
// timeout (first appended = outermost).
//
//nolint:ireturn // returns the adaptivelimiter.Metrics interface so the module can read limit/inflight for gauges
func (pc PolicyConfig) buildWithMetrics(name string, pm *policyMetrics) ([]failsafe.Policy[any], adaptivelimiter.Metrics, error) {
	// Build is also callable without the runtime's pre-Init validation, and
	// the library panics on some out-of-range values.
	if err := config.Validate(pc, "policy"); err != nil {
		return nil, nil, err //nolint:wrapcheck // already names the offending key
	}

	var policies []failsafe.Policy[any]

	if pc.Hedge != nil {
		policies = append(policies, pc.Hedge.build(pm.onHedge(name)))
	}

	if pc.Retry != nil {
		b := retrypolicy.NewBuilder[any]().WithMaxAttempts(pc.Retry.MaxAttempts)
		switch {
		case pc.Retry.Delay > 0 && pc.Retry.MaxDelay > 0:
			b = b.WithBackoff(pc.Retry.Delay, pc.Retry.MaxDelay)
		case pc.Retry.Delay > 0:
			b = b.WithDelay(pc.Retry.Delay)
		}
		if pc.Retry.Jitter > 0 {
			b = b.WithJitter(pc.Retry.Jitter)
		}
		policies = append(policies, b.Build())
	}

	if pc.CircuitBreaker != nil {
		threshold := uint(pc.CircuitBreaker.FailureThreshold)
		b := circuitbreaker.NewBuilder[any]().WithFailureThreshold(threshold)
		if pc.CircuitBreaker.SuccessThreshold > 0 {
			b = b.WithSuccessThreshold(uint(pc.CircuitBreaker.SuccessThreshold))
		}
		if pc.CircuitBreaker.Delay > 0 {
			b = b.WithDelay(pc.CircuitBreaker.Delay)
		}
		policies = append(policies, b.Build())
	}

	if pc.RateLimit != nil {
		policies = append(policies, pc.RateLimit.build())
	}

	var limiterMetrics adaptivelimiter.Metrics
	if pc.AdaptiveLimiter != nil {
		limiter := pc.AdaptiveLimiter.build(pm.onShed(name, "adaptive_limiter"))
		limiterMetrics = limiter
		policies = append(policies, limiter)
	}

	if pc.Bulkhead != nil {
		policies = append(policies, pc.Bulkhead.build(pm.onShed(name, "bulkhead")))
	}

	if pc.Timeout > 0 {
		policies = append(policies, timeout.New[any](pc.Timeout))
	}

	return policies, limiterMetrics, nil
}

func (rl RateLimitConfig) build() failsafe.Policy[any] {
	limit := rl.WithDefaults()
	executions := uint(limit.Max)

	var b ratelimiter.Builder[any]
	if limit.Bursty {
		b = ratelimiter.NewBurstyBuilder[any](executions, limit.Period)
	} else {
		b = ratelimiter.NewSmoothBuilder[any](executions, limit.Period)
	}
	if limit.MaxWait > 0 {
		b = b.WithMaxWaitTime(limit.MaxWait)
	}
	return b.Build()
}

// build constructs the hedge policy. onHedge is nil when otel is absent.
func (hc *HedgeConfig) build(onHedge func(failsafe.ExecutionEvent[any])) failsafe.Policy[any] {
	b := hedgepolicy.NewBuilderWithDelay[any](hc.Delay)
	if onHedge != nil {
		b = b.OnHedge(onHedge)
	}
	if hc.MaxHedges > 0 {
		b = b.WithMaxHedges(hc.MaxHedges)
	}
	return b.Build()
}

// build constructs the adaptive limiter. onExceeded is nil when otel is
// absent. It returns the concrete limiter so the module can read its Metrics
// for gauges.
func (ac *AdaptiveLimiterConfig) build(onExceeded func(failsafe.ExecutionEvent[any])) adaptivelimiter.AdaptiveLimiter[any] {
	b := adaptivelimiter.NewBuilder[any]().WithLimits(ac.Min, ac.Max, ac.Initial)
	if onExceeded != nil {
		b = b.OnLimitExceeded(onExceeded)
	}
	if ac.Queueing != nil {
		b = b.WithQueueing(ac.Queueing.InitialFactor, ac.Queueing.MaxFactor)
	}
	if ac.MaxWait > 0 {
		b = b.WithMaxWaitTime(ac.MaxWait)
	}
	return b.Build()
}

// build constructs the bulkhead. onFull is nil when otel is absent.
func (bc *BulkheadConfig) build(onFull func(failsafe.ExecutionEvent[any])) bulkhead.Bulkhead[any] {
	b := bulkhead.NewBuilder[any](bc.MaxConcurrent)
	if onFull != nil {
		b = b.OnFull(onFull)
	}
	if bc.MaxWait > 0 {
		b = b.WithMaxWaitTime(bc.MaxWait)
	}
	return b.Build()
}

// NewDefaultConfig returns default configuration
func NewDefaultConfig() Config {
	return Config{
		Name: config.DefaultInstanceName,
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithPolicy registers a policy chain in code (code-only), ordered outermost
// first; config with the same name takes precedence. Use for primitives not
// expressible in config (fallback), or hand-built prioritized limiters.
func WithPolicy(name string, policies ...failsafe.Policy[any]) Option {
	return func(m *Config) {
		if m.CodePolicies == nil {
			m.CodePolicies = make(map[string][]failsafe.Policy[any])
		}
		m.CodePolicies[name] = policies
	}
}
