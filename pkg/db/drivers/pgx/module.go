package pgx

import (
	"context"
	"database/sql"
	"log/slog"
	"reflect"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/hellofresh/health-go/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

// Module manages pgx connection pool lifecycle.
type Module struct {
	lakta.NamedBase

	config      Config
	poolConfig  *pgxpool.Config
	instance    *pgxpool.Pool
	stdInstance *sql.DB
}

// NewModule creates a new pgx database module with the given options.
func NewModule(options ...Option) *Module {
	cfg := NewConfig(options...)
	return &Module{
		NamedBase: lakta.NewNamedBase(cfg.Name),
		config:    cfg,
	}
}

// ConfigPath returns the koanf path for this module's configuration.
func (m *Module) ConfigPath() string {
	return config.ModulePath(config.CategoryDB, "pgx", m.config.Name)
}

// LoadConfig loads configuration from koanf.
func (m *Module) LoadConfig(k *koanf.Koanf) error {
	return m.config.LoadFromKoanf(k, m.ConfigPath())
}

// DescribeConfig returns the config loaded from k without changing the module.
func (m *Module) DescribeConfig(k *koanf.Koanf) (any, error) {
	cfg := m.config
	err := cfg.LoadFromKoanf(k, m.ConfigPath())
	return cfg, err
}

// Init prepares the pool config, creates the pool and registers it in DI so
// dependents can hold it from their own Init. Connecting is left to StartAsync.
func (m *Module) Init(ctx context.Context) error {
	// Parse the log level string
	m.config.logLevelParsed = m.config.ParseLogLevel()

	poolConfig, err := m.config.NewPoolConfig()
	if err != nil {
		return err
	}
	m.poolConfig = poolConfig

	// NewWithConfig does not dial: pgxpool opens connections in the background
	// and on first use, so this is safe in Init with the database down. The pool
	// outlives Init, so its background dialing must not inherit Init's cancellation.
	conn, err := pgxpool.NewWithConfig(context.WithoutCancel(ctx), m.poolConfig)
	if err != nil {
		// Attach host/database only — the raw DSN embeds the password.
		return oops.
			With("host", m.poolConfig.ConnConfig.Host).
			With("database", m.poolConfig.ConnConfig.Database).
			Wrapf(err, "failed to create connection pool")
	}

	m.instance = conn
	m.stdInstance = stdlib.OpenDBFromPool(m.instance)

	// Guarded for bare test contexts that carry no injector.
	if lakta.HasInjector(ctx) {
		lakta.ProvideValue(ctx, m.instance)
		lakta.ProvideValue(ctx, m.stdInstance)
	}

	return nil
}

// StartAsync connects to the database, runs migrations and registers the health check.
func (m *Module) StartAsync(ctx context.Context) error {
	var version string
	if err := m.instance.QueryRow(ctx, "SELECT version()").Scan(&version); err != nil {
		return oops.
			With("host", m.poolConfig.ConnConfig.Host).
			With("database", m.poolConfig.ConnConfig.Database).
			Wrapf(err, "failed to connect to database")
	}

	slox.Info(
		ctx,
		"connected to postgres database via pgx",
		slog.String("version", version),
		slog.String("host", m.poolConfig.ConnConfig.Host),
		slog.String("database", m.poolConfig.ConnConfig.Database),
	)

	// Run migrations before health registration so an unmigrated schema never
	// reports ready. The advisory session locker makes this replica-safe:
	// concurrent instances serialize on a Postgres advisory lock and apply each
	// migration exactly once.
	if m.config.Migrations.RunOnStart && m.config.migrationsFS != nil {
		if err := runMigrations(ctx, &m.config, m.stdInstance, m.config.migrationsFS); err != nil {
			return err
		}
	}

	if m.config.HealthCheck {
		h, err := lakta.Invoke[*health.Health](ctx)
		if err != nil {
			return oops.Wrapf(err, "failed to get health instance")
		}
		if err := h.Register(health.Config{
			Name:    "postgres",
			Timeout: 2 * time.Second, //nolint:mnd
			Check: func(ctx context.Context) error {
				return m.instance.Ping(ctx)
			},
		}); err != nil {
			return oops.Wrapf(err, "failed to register postgres health check")
		}
	}

	return nil
}

// Provides returns the types this module registers in DI.
func (m *Module) Provides() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[*pgxpool.Pool](),
		reflect.TypeFor[*sql.DB](),
	}
}

// Dependencies declares the optional types this module needs from DI before Init.
func (m *Module) Dependencies() ([]reflect.Type, []reflect.Type) {
	return nil, []reflect.Type{
		reflect.TypeFor[*koanf.Koanf](),
	}
}

// Shutdown closes the database connection.
func (m *Module) Shutdown(_ context.Context) error {
	if m.instance == nil {
		return nil
	}

	m.instance.Close()
	return nil
}
