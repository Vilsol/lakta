package config

import (
	"context"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
)

const (
	profileTest = "test"
	profileProd = "prod"
	// Read from the environment by t.Setenv tests only: no test shares it.
	drainEnvPrefix = "LAKTA_DRAIN_TEST_"
)

// providedDrainDelay initializes a config module that finds no config file and
// returns the delay it hands the runtime.
func providedDrainDelay(t *testing.T, options ...Option) time.Duration {
	t.Helper()

	ctx := setupModuleCtx(t)
	m := NewModule(append([]Option{WithConfigDirs("/nonexistent"), WithEnvPrefix(drainEnvPrefix)}, options...)...)
	testza.AssertNil(t, lakta.InitModule(ctx, m))

	delay, err := lakta.Invoke[lakta.DrainDelay](ctx)
	testza.AssertNil(t, err)

	return time.Duration(delay)
}

func drainDelayKey(value any) Option {
	return WithValues(map[string]any{"modules.config.config.default.drain_delay": value})
}

func TestDrainDelay_DefaultsByProfile(t *testing.T) {
	t.Parallel()

	for profile, want := range map[string]time.Duration{
		"":          defaultDrainDelay,
		profileProd: defaultDrainDelay,
		"staging":   defaultDrainDelay,
		"dev":       0,
		profileTest: 0,
	} {
		testza.AssertEqual(t, want, providedDrainDelay(t, WithProfile(profile)), "profile %q", profile)
	}

	testza.AssertEqual(t, 5*time.Second, defaultDrainDelay)
}

func TestDrainDelay_ConfiguredValueAppliesUnderEveryProfile(t *testing.T) {
	t.Parallel()

	for _, profile := range []string{profileProd, profileTest} {
		testza.AssertEqual(t, 2*time.Second, providedDrainDelay(t, WithProfile(profile), drainDelayKey("2s")), "key under %q", profile)
		testza.AssertEqual(t, time.Second, providedDrainDelay(t, WithProfile(profile), WithDrainDelay(time.Second)), "option under %q", profile)
		testza.AssertEqual(t, time.Duration(0), providedDrainDelay(t, WithProfile(profile), drainDelayKey("0s")), "zero key under %q", profile)
	}

	// Like every option, WithDrainDelay is a default the configuration overrides.
	testza.AssertEqual(t, 2*time.Second, providedDrainDelay(t, WithProfile(profileTest), WithDrainDelay(time.Second), drainDelayKey("2s")))
}

func TestDrainDelay_EnvironmentOverride(t *testing.T) {
	// Not parallel — uses t.Setenv.
	t.Setenv(drainEnvPrefix+"MODULES__CONFIG__CONFIG__DEFAULT__DRAIN_DELAY", "1500ms")

	testza.AssertEqual(t, 1500*time.Millisecond, providedDrainDelay(t, WithProfile(profileTest)))
}

func TestDrainDelay_InvalidSectionFailsInit(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		values map[string]any
		want   string
	}{
		"negative":    {values: map[string]any{"modules.config.config.default.drain_delay": "-1s"}, want: "drain_delay must not be negative"},
		"unknown key": {values: map[string]any{"modules.config.config.default.drain_dealy": "1s"}, want: "modules.config.config.default.drain_dealy"},
	} {
		m := NewModule(WithConfigDirs("/nonexistent"), WithEnvPrefix(drainEnvPrefix), WithValues(tc.values))

		err := lakta.InitModule(setupModuleCtx(t), m)
		testza.AssertNotNil(t, err, name)
		testza.AssertContains(t, err.Error(), tc.want, name)
	}
}

// The runtime reads the delay the config module provides, and the module's own
// section counts as read: strict mode does not report it.
func TestDrainDelay_RuntimeWaitsItOut(t *testing.T) {
	t.Parallel()

	const delay = 50 * time.Millisecond

	ctx, cancel := context.WithCancel(t.Context())

	var signalled time.Time

	rt := lakta.NewRuntime(
		NewModule(
			WithConfigDirs("/nonexistent"),
			WithEnvPrefix(drainEnvPrefix),
			WithProfile(profileProd),
			WithStrict(),
			drainDelayKey(delay.String()),
		),
		lakta.Provide(func() *struct{} {
			// Every module is initialized: the next thing the runtime does is wait for this.
			signalled = time.Now()
			cancel()

			return &struct{}{}
		}),
	)

	testza.AssertNil(t, rt.RunContext(ctx))
	testza.AssertTrue(t, time.Since(signalled) >= delay, "the runtime returned %s after the signal", time.Since(signalled))
}
