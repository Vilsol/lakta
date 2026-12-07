package pgx

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/Vilsol/slox"
	"github.com/hellofresh/health-go/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const moduleType = "pgx"

// Module manages pgx connection pool lifecycle.
type Module struct {
	config.Base[Config]

	config      Config
	poolConfig  *pgxpool.Config
	instance    *pgxpool.Pool
	stdInstance *sql.DB
	health      *health.Health
}

// NewModule creates a new pgx database module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryDB, moduleType, m.config.Name, &m.config)

	return m
}

// Init prepares the pool config, creates the pool and provides it so
// dependents can hold it from their own Init. Connecting is left to StartAsync.
// Telemetry goes to the providers in DI (the otel module) and to the
// process-wide ones without it.
func (m *Module) Init(
	ctx context.Context,
	h lakta.Optional[*health.Health],
	tp lakta.Optional[trace.TracerProvider],
	mp lakta.Optional[metric.MeterProvider],
) (*pgxpool.Pool, *sql.DB, error) {
	level, err := m.config.ParseLogLevel()
	if err != nil {
		return nil, nil, err
	}
	m.config.logLevelParsed = level

	registry, ok := h.Get()
	if m.config.HealthCheck && !ok {
		return nil, nil, oops.Errorf("health_check is enabled but nothing provides *health.Health: add the health module or disable health_check")
	}
	m.health = registry

	// A database driver propagates nothing, so it asks for no propagator.
	poolConfig, err := m.config.newPoolConfig(telemetry.ProvidersFrom(tp, mp, lakta.Optional[propagation.TextMapPropagator]{}))
	if err != nil {
		return nil, nil, err
	}
	m.poolConfig = poolConfig

	// NewWithConfig does not dial: pgxpool opens connections in the background
	// and on first use, so this is safe in Init with the database down. The pool
	// outlives Init, so its background dialing must not inherit Init's cancellation.
	conn, err := pgxpool.NewWithConfig(context.WithoutCancel(ctx), m.poolConfig)
	if err != nil {
		// Attach host/database only — the raw DSN embeds the password.
		return nil, nil, oops.
			With("host", m.poolConfig.ConnConfig.Host).
			With("database", m.poolConfig.ConnConfig.Database).
			Wrapf(err, "failed to create connection pool")
	}

	m.instance = conn
	m.stdInstance = stdlib.OpenDBFromPool(m.instance)

	return m.instance, m.stdInstance, nil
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
		if err := m.health.Register(health.Config{
			// Named per instance: the registry rejects a second check of the same name.
			Name:    "postgres-" + m.Name(),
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

// Shutdown closes the database connection.
func (m *Module) Shutdown(_ context.Context) error {
	if m.instance == nil {
		return nil
	}

	m.instance.Close()
	return nil
}
