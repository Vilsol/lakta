package scheduler

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/go-co-op/gocron/v2" // verified v2.21.2
	"github.com/samber/oops"
)

// OverlapPolicy controls what happens when a job's previous run is still in
// flight at its next fire. Maps to a gocron singleton mode.
type OverlapPolicy string

const (
	OverlapSkip  OverlapPolicy = "skip"  // drop the overlapping run (LimitModeReschedule)
	OverlapQueue OverlapPolicy = "queue" // serialize: run after the current one (LimitModeWait)
	OverlapAllow OverlapPolicy = "allow" // no singleton option; runs may overlap
)

// everyPrefix marks an interval schedule handled by gocron.DurationJob.
const everyPrefix = "@every"

// JobSpec declares one scheduled job. Handler is code-owned (never from YAML);
// every other field is config-overridable by job name. A config entry is laid
// over the code-registered job field by field, so an unset field carries no
// default of its own: it means "keep what the code set".
type JobSpec struct {
	Schedule string        `koanf:"schedule"` // 6-field cron (seconds) or "@every 5m"
	Timezone string        `koanf:"timezone"` // per-job override of Config.Timezone; "" inherits
	Jitter   time.Duration `koanf:"jitter"`   // 0 = none

	// Overlap left empty keeps the code-set policy; a job nothing sets one
	// for skips overlapping runs.
	Overlap OverlapPolicy `enum:"skip,queue,allow" koanf:"overlap"`

	// Enabled is a pointer so a config entry can switch off a job the code
	// registered: nil keeps it on, false means it is never registered.
	Enabled *bool `koanf:"enabled"`

	// Handler runs per fire. koanf:"-" keeps config from ever carrying a func;
	// it survives hot-reload because config only overlays the other fields.
	Handler func(ctx context.Context) error `koanf:"-"`
}

// Config is the worker-scheduler module config. Mirrors pool.Config: a config
// map (Jobs) overlays a code-only map (CodeJobs) by name via MergedJobs.
type Config struct {
	// Instance name; DefaultInstanceName by default.
	Name string `koanf:"-"`

	// Timezone is the scheduler-wide default location (IANA name). Per-job
	// JobSpec.Timezone overrides it.
	Timezone string `koanf:"timezone"`

	// Jobs holds config-declared job overlays. Prefer snake_case names;
	// hyphens cannot be overridden via environment variables.
	Jobs map[string]JobSpec `koanf:"jobs" reload:"true"`

	// CodeJobs holds jobs registered via WithJob (code-only). A config entry
	// with the same name overlays it field-by-field (config wins per field);
	// the Handler always persists.
	CodeJobs map[string]JobSpec `code_only:"WithJob" koanf:"-"`

	// DefaultDeadline bounds how long a job run may take: its context is
	// cancelled after this long. Zero leaves runs without a deadline.
	DefaultDeadline time.Duration `koanf:"default_deadline"`

	// Slots is the pipeline around every job run: the built-in defaults plus
	// whatever WithSlot and ReplaceSlot put there.
	Slots lakta.Slots `code_only:"WithSlot" koanf:"-"`

	// jobBinders are WithJob functions that take DI dependencies; Init binds
	// each once and stores the resulting Handler in CodeJobs.
	jobBinders map[string]lakta.Constructor
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:     config.DefaultInstanceName,
		Timezone: "UTC",
		Slots:    defaultSlots(),
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// Validate checks the rules tags cannot express.
func (c *Config) Validate() error {
	if c.DefaultDeadline < 0 {
		return oops.Errorf("default_deadline must not be negative")
	}
	return validateTimezone(c.Timezone)
}

// Validate checks the rules tags cannot express. Jobs are map entries, which
// are validated by value.
func (s JobSpec) Validate() error {
	if s.Jitter < 0 {
		return oops.Errorf("jitter must not be negative")
	}
	return validateTimezone(s.Timezone)
}

func validateTimezone(tz string) error {
	_, err := time.LoadLocation(tz)
	return oops.Wrapf(err, "invalid timezone %q", tz)
}

// checkJobHandlers rejects config jobs that no WithJob registered: with no
// handler they could never run, which usually means a mistyped job name.
func (c *Config) checkJobHandlers() error {
	var orphans []string
	for _, name := range slices.Sorted(maps.Keys(c.Jobs)) {
		if _, ok := c.CodeJobs[name]; !ok {
			orphans = append(orphans, strconv.Quote(name))
		}
	}
	if len(orphans) == 0 {
		return nil
	}

	return oops.Errorf(
		"scheduler jobs configured without a handler registered in code via WithJob: %s (jobs with a handler: %v)",
		strings.Join(orphans, ", "), slices.Sorted(maps.Keys(c.CodeJobs)),
	)
}

// MergedJobs copies CodeJobs then overlays Jobs field-by-field per name; config
// wins per field while the code-owned Handler always persists (config never
// carries a func).
func (c *Config) MergedJobs() map[string]JobSpec {
	merged := make(map[string]JobSpec, len(c.CodeJobs)+len(c.Jobs))
	maps.Copy(merged, c.CodeJobs)
	for name, override := range c.Jobs {
		merged[name] = merged[name].overlaidWith(override)
	}
	return merged
}

// overlaidWith returns s with the non-zero fields of o applied, preserving
// s.Handler (config never carries a func).
func (s JobSpec) overlaidWith(o JobSpec) JobSpec {
	if o.Schedule != "" {
		s.Schedule = o.Schedule
	}
	if o.Timezone != "" {
		s.Timezone = o.Timezone
	}
	if o.Jitter != 0 {
		s.Jitter = o.Jitter
	}
	if o.Overlap != "" {
		s.Overlap = o.Overlap
	}
	if o.Enabled != nil {
		s.Enabled = o.Enabled
	}
	return s
}

// enabled reports whether the job should be registered (nil = true).
func (s JobSpec) enabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithJob registers a code-owned job. Seeds CodeJobs[name] with Schedule +
// Handler; the remaining JobSpec fields keep their zero defaults and config may
// override them by the same name.
//
// fn is func(ctx context.Context) error, optionally with further parameters
// that are resolved from DI once at Init (the context may then be omitted):
//
//	scheduler.WithJob("cleanup", "@every 1h", func(ctx context.Context, s *Store) error { return s.Cleanup(ctx) })
//
// It panics if fn is not such a function.
func WithJob(name, schedule string, fn any) Option {
	handler, plain := fn.(func(context.Context) error)

	var binder lakta.Constructor
	if !plain {
		binder = jobConstructor(name, fn)
	}

	return func(m *Config) {
		if m.CodeJobs == nil {
			m.CodeJobs = make(map[string]JobSpec)
		}
		if m.jobBinders == nil {
			m.jobBinders = make(map[string]lakta.Constructor)
		}

		m.CodeJobs[name] = JobSpec{Schedule: schedule, Handler: handler}

		delete(m.jobBinders, name)
		if !plain {
			m.jobBinders[name] = binder
		}
	}
}

// jobConstructor checks fn is a job function with DI dependencies and wraps it.
func jobConstructor(name string, fn any) lakta.Constructor {
	t := reflect.TypeOf(fn)
	if t == nil || t.Kind() != reflect.Func || t.IsVariadic() || t.NumOut() != 1 || t.Out(0) != reflect.TypeFor[error]() {
		panic(fmt.Sprintf("scheduler: job %q must be a func([context.Context, ]deps...) error, got %T", name, fn))
	}

	return lakta.NewConstructor(fn)
}

// gocronMode translates the overlap policy to the singleton job option. The
// bool is false for OverlapAllow (no option). An empty policy defaults to skip.
func (p OverlapPolicy) gocronMode() (gocron.JobOption, bool) {
	switch p {
	case OverlapAllow:
		return nil, false
	case OverlapQueue:
		return gocron.WithSingletonMode(gocron.LimitModeWait), true // verified v2.21.2
	case OverlapSkip:
		return gocron.WithSingletonMode(gocron.LimitModeReschedule), true // verified v2.21.2
	default:
		return gocron.WithSingletonMode(gocron.LimitModeReschedule), true
	}
}

// jobDefinition builds the gocron definition from Schedule: a DurationJob for
// "@every ..." intervals, otherwise a 6-field CronJob (with seconds). Per-job
// timezone is encoded on cron schedules via robfig's CRON_TZ token, since
// gocron has no per-job location option; DurationJob has no wall-clock TZ so
// Timezone is a no-op there.
func (s JobSpec) jobDefinition(defaultTZ string) (gocron.JobDefinition, error) { //nolint:ireturn // gocron.JobDefinition is the library interface
	if raw, ok := strings.CutPrefix(s.Schedule, everyPrefix); ok {
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil {
			return nil, oops.Wrapf(err, "invalid %q interval %q", everyPrefix, s.Schedule)
		}
		return gocron.DurationJob(d), nil
	}

	tz := s.Timezone
	if tz == "" {
		tz = defaultTZ
	}
	crontab := s.Schedule
	if tz != "" {
		crontab = "CRON_TZ=" + tz + " " + s.Schedule
	}
	return gocron.CronJob(crontab, true), nil // verified v2.21.2: CronJob(crontab, withSeconds)
}

// jobOptions assembles per-job options: gocron.WithName(name) plus the overlap
// singleton mode. Jitter is applied in Scheduler.wrap (gocron v2 has no
// jitter option), so no jitter option is emitted here.
func (s JobSpec) jobOptions(name string) []gocron.JobOption {
	opts := []gocron.JobOption{gocron.WithName(name)} // verified v2.21.2
	if mode, ok := s.Overlap.gocronMode(); ok {
		opts = append(opts, mode)
	}
	return opts
}
