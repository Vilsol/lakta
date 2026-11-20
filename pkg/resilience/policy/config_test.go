package policy_test

import (
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/resilience/policy"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

const (
	retryMaxAttemptsKey = "p.retry.max_attempts"
	rateLimitMaxKey     = "p.rate_limit.max"
	bulkheadMaxKey      = "p.bulkhead.max_concurrent"
	isRequired          = " is required"
)

func loadedModule(t *testing.T, data map[string]any) (*policy.Module, error) {
	t.Helper()

	k := koanf.New(".")
	testza.AssertNoError(t, k.Load(confmap.Provider(prefixed(data), "."), nil))

	m := policy.NewModule()

	return m, m.LoadConfig(k) //nolint:wrapcheck // tests assert on the module's own error
}

func TestLoadConfig_UnknownKeyNamed(t *testing.T) {
	t.Parallel()

	_, err := loadedModule(t, map[string]any{"p.retry.max_attempt": 3})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), prefix+"p.retry.max_attempt")
}

func TestValidateConfig_ReportsOffendingKey(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		data map[string]any
		want string
	}{
		"no primitives":            {map[string]any{"p.timeout": "0s"}, prefix + "p: policy defines no primitives"},
		"retry attempts missing":   {map[string]any{"p.retry.delay": "1s"}, prefix + retryMaxAttemptsKey + isRequired},
		"retry attempts negative":  {map[string]any{retryMaxAttemptsKey: -1}, prefix + "p.retry: max_attempts must be at least 1"},
		"retry max_delay no delay": {map[string]any{retryMaxAttemptsKey: 2, "p.retry.max_delay": "1s"}, prefix + "p.retry: max_delay requires delay"},
		"breaker threshold":        {map[string]any{"p.circuit_breaker.delay": "1s"}, prefix + "p.circuit_breaker.failure_threshold is required"},
		"breaker negative":         {map[string]any{"p.circuit_breaker.failure_threshold": -1}, prefix + "p.circuit_breaker: failure_threshold"},
		"rate limit max":           {map[string]any{"p.rate_limit.bursty": true}, prefix + rateLimitMaxKey + isRequired},
		"rate limit max negative":  {map[string]any{rateLimitMaxKey: -1}, prefix + "p.rate_limit: max must be at least 1"},
		"rate limit period":        {map[string]any{rateLimitMaxKey: 1, "p.rate_limit.period": "-1s"}, prefix + "p.rate_limit: period must not be negative"},
		"hedge delay":              {map[string]any{hedgeMaxHedgesKey: 1}, prefix + hedgeDelayKey + isRequired},
		"hedge delay negative":     {map[string]any{hedgeDelayKey: "-1s"}, prefix + "p.hedge: delay must be greater than zero"},
		"hedge max_hedges":         {map[string]any{hedgeDelayKey: "1s", hedgeMaxHedgesKey: -1}, prefix + "p.hedge: max_hedges must not be negative"},
		"adaptive max":             {map[string]any{alMinKey: 0}, prefix + alMaxKey + isRequired},
		"adaptive order":           {map[string]any{alMinKey: 5, alMaxKey: 10, alInitialKey: 1}, prefix + "p.adaptive_limiter: require min <= initial <= max"},
		"queueing initial": {
			map[string]any{alMaxKey: 1, alInitialKey: 1, alQueueInitialFactor: 0.5, alQueueMaxFactor: 2},
			"initial_factor must be at least 1",
		},
		"queueing max": {
			map[string]any{alMaxKey: 1, alInitialKey: 1, alQueueInitialFactor: 3, alQueueMaxFactor: 2},
			"max_factor must be at least initial_factor",
		},
		"queueing missing":        {map[string]any{alMaxKey: 1, alInitialKey: 1, alQueueInitialFactor: 2}, prefix + alQueueMaxFactor + isRequired},
		"bulkhead max_concurrent": {map[string]any{"p.bulkhead.max_wait": "1s"}, prefix + bulkheadMaxKey + isRequired},
	}

	for name, tt := range tests {
		m, err := loadedModule(t, tt.data)
		testza.AssertNoError(t, err, name)

		err = m.ValidateConfig()
		testza.AssertNotNil(t, err, name)
		testza.AssertContains(t, err.Error(), tt.want, name)
	}
}

func TestValidateConfig_AcceptsEveryPrimitive(t *testing.T) {
	t.Parallel()

	m, err := loadedModule(t, map[string]any{
		"p.timeout":                           "1s",
		retryMaxAttemptsKey:                   3,
		"p.retry.delay":                       "10ms",
		"p.retry.max_delay":                   "1s",
		"p.circuit_breaker.failure_threshold": 5,
		rateLimitMaxKey:                       10,
		hedgeDelayKey:                         hedgeDelay,
		alMinKey:                              1,
		alMaxKey:                              200,
		alInitialKey:                          20,
		alQueueInitialFactor:                  2.0,
		alQueueMaxFactor:                      3.0,
		bulkheadMaxKey:                        500,
	})
	testza.AssertNoError(t, err)
	testza.AssertNoError(t, m.ValidateConfig())
}

func TestRateLimitConfig_WithDefaults(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, time.Second, policy.RateLimitConfig{}.WithDefaults().Period)
	testza.AssertEqual(t, time.Minute, policy.RateLimitConfig{Period: time.Minute}.WithDefaults().Period)
}
