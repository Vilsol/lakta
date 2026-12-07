package config

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/posflag"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"github.com/spf13/pflag"
)

// IsConfigModule is a marker method to identify this module as the config module.
func (m *Module) IsConfigModule() {}

// Module is the configuration module that loads and provides configuration.
type Module struct {
	Base[Config]

	config         Config
	koanf          *koanf.Koanf
	mu             sync.RWMutex
	configFiles    []configFile
	flagSet        *pflag.FlagSet
	onReload       []func(k *koanf.Koanf)
	onValidate     []func(k *koanf.Koanf) error
	watcherFactory func() (fileWatcher, error)
}

// NewModule creates a new config module.
func NewModule(options ...Option) *Module {
	m := &Module{
		config:         NewConfig(options...),
		koanf:          koanf.New("."),
		watcherFactory: defaultWatcherFactory,
	}
	m.Base = NewBase(CategoryConfig, moduleType, DefaultInstanceName, &m.config)

	return m
}

// ConfigPath is the section the module reads its own settings from. Base
// already supplies it; it is spelled out because cmd/genmodules lists a
// package in the generated reference by finding this method on Module (or an
// embedded config.Base, which inside this package is written Base).
func (m *Module) ConfigPath() string {
	return m.Base.ConfigPath()
}

// Init initializes the config module, loading configuration from files, env vars, and CLI flags.
// It also provides the drain delay the runtime waits out after a shutdown signal.
//
//nolint:ireturn // ReloadNotifier is the type dependents ask for
func (m *Module) Init(ctx context.Context) (*koanf.Koanf, ReloadNotifier, *Module, Profile, lakta.DrainDelay, error) {
	if err := m.load(); err != nil {
		return nil, nil, nil, "", 0, err
	}

	m.startWatcher(ctx)

	if m.config.Strict && lakta.HasInjector(ctx) {
		lakta.ProvideValue(ctx, lakta.StrictConfig(true))
	}

	return m.koanf, m, m, m.Profile(), m.drainDelay(), nil
}

func (m *Module) load() error {
	if err := m.loadConfigFiles(m.koanf); err != nil {
		return oops.Wrapf(err, "failed to load config files")
	}

	if err := m.loadEnvVars(); err != nil {
		return oops.Wrapf(err, "failed to load environment variables")
	}

	if err := m.loadCLIFlags(); err != nil {
		return oops.Wrapf(err, "failed to load CLI flags")
	}

	if err := m.applyValues(m.koanf); err != nil {
		return oops.Wrapf(err, "failed to apply override values")
	}

	// The runtime loads a module's section before its Init, from the koanf
	// this module is only now able to provide: it reads its own.
	if m.koanf.Exists(m.ConfigPath()) {
		if err := m.LoadConfig(m.koanf); err != nil {
			return err
		}
	}

	return m.ValidateConfig()
}

// drainDelay is the configured delay, except that the dev and test profiles
// default to none: a local restart or a test run has no load balancer to wait for.
func (m *Module) drainDelay() lakta.DrainDelay {
	chosen := m.config.drainDelaySet || m.koanf.Exists(m.ConfigPath()+"."+keyDrainDelay)
	if !chosen && !m.Profile().IsProduction() {
		return 0
	}

	return lakta.DrainDelay(m.config.DrainDelay)
}

// envKeyTransform maps an environment variable name to a koanf path. A double
// underscore separates path segments; a single underscore is literal, so
// snake_case config keys survive intact:
//
//	LAKTA_MODULES__GRPC__SERVER__DEFAULT__PORT      -> modules.grpc.server.default.port
//	LAKTA_MODULES__DB__PGX__DEFAULT__MAX_OPEN_CONNS -> modules.db.pgx.default.max_open_conns
func envKeyTransform(prefix, s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(s, prefix), "__", "."))
}

func (m *Module) loadEnvVars() error {
	prefix := m.config.EnvPrefix
	err := m.koanf.Load(env.Provider(".", env.Opt{
		Prefix: prefix,
		TransformFunc: func(k, v string) (string, any) {
			return envKeyTransform(prefix, k), v
		},
	}), nil)
	if err != nil {
		return oops.Wrapf(err, "failed to load env vars")
	}
	return nil
}

func (m *Module) loadCLIFlags() error {
	if m.config.Args == nil {
		return nil
	}

	m.flagSet = pflag.NewFlagSet("config", pflag.ContinueOnError)
	m.flagSet.ParseErrorsAllowlist.UnknownFlags = true

	// Pre-populate flags from existing koanf keys so posflag can override them
	for _, key := range m.koanf.Keys() {
		val := m.koanf.Get(key)
		switch v := val.(type) {
		case string:
			m.flagSet.String(key, v, "")
		case int:
			m.flagSet.Int(key, v, "")
		case int64:
			m.flagSet.Int64(key, v, "")
		case float64:
			m.flagSet.Float64(key, v, "")
		case bool:
			m.flagSet.Bool(key, v, "")
		default:
			m.flagSet.String(key, "", "")
		}
	}

	if err := m.flagSet.Parse(m.config.Args); err != nil {
		return oops.Wrapf(err, "failed to parse CLI flags")
	}

	if err := m.koanf.Load(posflag.Provider(m.flagSet, ".", m.koanf), nil); err != nil {
		return oops.Wrapf(err, "failed to load CLI flags into koanf")
	}

	// Unknown flags end up in Args() — parse them as --key=value pairs
	for _, arg := range m.flagSet.Args() {
		if k, v, ok := parseFlag(arg); ok {
			if err := m.koanf.Set(k, v); err != nil {
				return oops.Wrapf(err, "failed to set CLI flag %q", k)
			}
		}
	}

	return nil
}

func (m *Module) applyValues(k *koanf.Koanf) error {
	for key, val := range m.config.Values {
		if err := k.Set(key, val); err != nil {
			return oops.Wrapf(err, "failed to set override %q", key)
		}
	}
	return nil
}

// Profile returns the active config profile.
func (m *Module) Profile() Profile {
	return Profile(m.config.Profile)
}

func parseFlag(arg string) (string, string, bool) {
	raw, ok := strings.CutPrefix(arg, "--")
	if !ok {
		return "", "", false
	}
	if k, v, ok := strings.Cut(raw, "="); ok {
		return k, v, true
	}
	return "", "", false
}

// Shutdown gracefully shuts down the config module.
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}

// Koanf returns the koanf instance (thread-safe for hot-reload).
func (m *Module) Koanf() *koanf.Koanf {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.koanf
}

// OnReload registers a callback that is invoked after config is successfully reloaded.
// Callbacks run under the module's write lock, so they must not call back into the config module.
func (m *Module) OnReload(fn func(k *koanf.Koanf)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onReload = append(m.onReload, fn)
}

// OnValidate registers a validator invoked on the candidate koanf before a
// reload is committed. A non-nil error aborts the reload.
// Validators run under the module's write lock, so they must not call back into the config module.
func (m *Module) OnValidate(fn func(k *koanf.Koanf) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onValidate = append(m.onValidate, fn)
}

func (m *Module) reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	newKoanf := koanf.New(".")

	for _, cf := range m.configFiles {
		if err := newKoanf.Load(file.Provider(cf.path), cf.parser); err != nil {
			return oops.Wrapf(err, "failed to reload config file: %s", cf.path)
		}
	}

	if err := newKoanf.Load(env.Provider(".", env.Opt{
		Prefix: m.config.EnvPrefix,
		TransformFunc: func(k, v string) (string, any) {
			return envKeyTransform(m.config.EnvPrefix, k), v
		},
	}), nil); err != nil {
		return oops.Wrapf(err, "failed to reload env vars")
	}

	if m.flagSet != nil {
		if err := newKoanf.Load(posflag.Provider(m.flagSet, ".", newKoanf), nil); err != nil {
			return oops.Wrapf(err, "failed to reload CLI flags")
		}
	}

	if err := m.applyValues(newKoanf); err != nil {
		return oops.Wrapf(err, "failed to reapply override values")
	}

	for _, validate := range m.onValidate {
		if err := validate(newKoanf); err != nil {
			return oops.Wrapf(err, "config reload rejected by validator")
		}
	}

	m.koanf = newKoanf

	for _, fn := range m.onReload {
		m.safeCallback(fn, newKoanf)
	}

	return nil
}

// safeCallback runs a reload callback, isolating panics so one bad module does
// not crash the process or prevent other callbacks from running.
func (m *Module) safeCallback(fn func(k *koanf.Koanf), k *koanf.Koanf) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("config reload callback panicked", slog.Any("panic", r))
		}
	}()
	fn(k)
}
