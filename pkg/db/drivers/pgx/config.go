package pgx

import (
	"database/sql"
	"errors"
	"io/fs"
	"strconv"
	"time"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/telemetry"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/tracelog"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"github.com/samber/oops"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

const (
	defaultMaxOpenConns = 10
)

const (
	// lockAdvisory selects goose's Postgres advisory session locker, making
	// concurrent on-start runs across replicas serialize on a single lock so
	// each migration applies exactly once.
	lockAdvisory = "advisory"
)

const (
	defaultMaxConnIdleTime  = 30 * time.Minute
	defaultStatementTimeout = 30 * time.Second
)

// Config represents configuration for SQL Databse [Module].
type Config struct {
	// Instance name
	Name string `koanf:"-"`

	// DSN is the database connection string, as a URL or in keyword/value form.
	// Anything it leaves out, which is everything when it is empty, comes from
	// the standard PG* environment variables (PGHOST, PGUSER, PGDATABASE, ...)
	// and then from pgx's own defaults.
	DSN string `koanf:"dsn" native:"ConnConfig.Host,ConnConfig.Port,ConnConfig.Database,ConnConfig.User,ConnConfig.Password,ConnConfig.TLSConfig" secret:"true"`

	// MaxOpenConns specifies the maximum number of open connections to the database; at least 1.
	MaxOpenConns int32 `koanf:"max_open_conns" native:"MaxConns"`

	// LogLevel is the most verbose level of pgx's own events (queries, connects)
	// that is logged; "none" silences them and "warning" is the same as "warn".
	LogLevel string `enum:"trace,debug,info,warn,warning,error,none" koanf:"log_level"`

	// HealthCheck enables or disables the database health check mechanism.
	HealthCheck bool `koanf:"health_check"`

	// MinConns is the minimum number of idle connections kept in the pool.
	MinConns int32 `koanf:"min_conns" native:"MinConns"`

	// MaxConnLifetime is the maximum age of a connection before it is closed.
	MaxConnLifetime time.Duration `koanf:"max_conn_lifetime" native:"MaxConnLifetime"`

	// MaxConnIdleTime is the maximum idle time before a connection is closed.
	MaxConnIdleTime time.Duration `koanf:"max_conn_idle_time" native:"MaxConnIdleTime"`

	// HealthCheckPeriod is how often the pool checks idle connection health.
	HealthCheckPeriod time.Duration `koanf:"health_check_period" native:"HealthCheckPeriod"`

	// StatementTimeout sets the per-statement timeout (Postgres statement_timeout). Zero disables it.
	StatementTimeout time.Duration `koanf:"statement_timeout"`

	// Migrations configures goose-driven schema migrations for this instance.
	Migrations MigrationsConfig `koanf:"migrations"`

	// Native sets the pgxpool.Config fields this Config has no key of its own
	// for, by the snake_case name of the field, on top of what pgx parsed from
	// the DSN. A key left unset keeps what the DSN or pgx decided.
	Native config.Native[pgxpool.Config] `koanf:"native"`

	// logLevelParsed stores the parsed representation of the LogLevel field.
	logLevelParsed tracelog.LogLevel `koanf:"-"`

	// migrationsFS is the embedded migration set; set via WithMigrations. It is
	// code-only (an fs.FS cannot come from YAML), so it never reaches koanf.
	migrationsFS fs.FS `code_only:"WithMigrations" koanf:"-"`
}

// MigrationsConfig configures goose-driven schema migrations for this instance.
//
// RunOnStart defaults to false: production applies migrations out-of-band from
// an init-container/job via RunMigrations, keeping on-start migration a dev
// convenience. See RunMigrations for the non-transactional wedge risk.
type MigrationsConfig struct {
	// RunOnStart applies pending migrations during StartAsync. Leaving it off
	// and migrating out-of-band from an init-container is the prod-safe path.
	RunOnStart bool `koanf:"run_on_start"`

	// Table is the migration history table name. Empty uses goose's own
	// "goose_db_version".
	Table string `koanf:"table"`

	// Dir is the sub-path within the embedded FS that holds the .sql files
	// (the //go:embed migrations/*.sql idiom). Empty or "." means the FS root.
	Dir string `koanf:"dir"`

	// Lock selects the on-start locking strategy: "advisory" uses a Postgres
	// session advisory lock (replica-safe), "none" disables locking.
	Lock string `enum:"advisory,none" koanf:"lock"`

	// AllowMissing applies out-of-order (missing) migrations instead of erroring.
	AllowMissing bool `koanf:"allow_missing"`
}

// NewDefaultConfig returns default configuration.
func NewDefaultConfig() Config {
	return Config{
		Name:              config.DefaultInstanceName,
		DSN:               "",
		MaxOpenConns:      defaultMaxOpenConns,
		LogLevel:          "info",
		logLevelParsed:    tracelog.LogLevelInfo,
		MinConns:          0,
		MaxConnLifetime:   time.Hour,
		MaxConnIdleTime:   defaultMaxConnIdleTime,
		HealthCheckPeriod: time.Minute,
		StatementTimeout:  defaultStatementTimeout,
		Migrations: MigrationsConfig{
			RunOnStart:   false,
			Table:        "schema_migrations",
			Dir:          "migrations",
			Lock:         lockAdvisory,
			AllowMissing: false,
		},
	}
}

// NewConfig returns configuration with provided options based on defaults.
func NewConfig(options ...Option) Config {
	return config.Apply(NewDefaultConfig(), options...)
}

// Validate checks what the tags cannot: an empty log_level, which the enum lets
// through but names no level, and a pool size pgxpool would refuse.
func (c *Config) Validate() error {
	var problems []error

	if c.LogLevel == "" {
		problems = append(problems, oops.Errorf(`log_level must not be empty (use "none" to silence pgx logs)`))
	}

	if c.MaxOpenConns < 1 {
		problems = append(problems, oops.Errorf("max_open_conns must be at least 1, got %d", c.MaxOpenConns))
	}

	return errors.Join(problems...)
}

// Validate rejects an empty lock, which would silently run on-start migrations
// without the replica-safe advisory lock.
func (c *MigrationsConfig) Validate() error {
	if c.Lock == "" {
		return oops.Errorf(`lock must not be empty (use "none" to disable locking)`)
	}

	return nil
}

// ParseLogLevel parses the string log level into tracelog.LogLevel.
func (c *Config) ParseLogLevel() (tracelog.LogLevel, error) {
	switch c.LogLevel {
	case "trace":
		return tracelog.LogLevelTrace, nil
	case "debug":
		return tracelog.LogLevelDebug, nil
	case "info":
		return tracelog.LogLevelInfo, nil
	case "warn", "warning":
		return tracelog.LogLevelWarn, nil
	case "error":
		return tracelog.LogLevelError, nil
	case "none":
		return tracelog.LogLevelNone, nil
	default:
		return 0, oops.Errorf("unknown log_level %q", c.LogLevel)
	}
}

// GetLogLevel returns the parsed tracelog.LogLevel.
func (c *Config) GetLogLevel() tracelog.LogLevel {
	return c.logLevelParsed
}

// safeParseConfig wraps pgxpool.ParseConfig, converting a panic on malformed
// input (e.g. the DSN `="\`) into an error so a bad config never crashes.
func safeParseConfig(dsn string) (*pgxpool.Config, error) {
	var (
		cfg *pgxpool.Config
		err error
	)

	func() {
		defer func() {
			if r := recover(); r != nil {
				err = oops.Errorf("panic parsing DSN: %v", r)
			}
		}()
		cfg, err = pgxpool.ParseConfig(dsn)
	}()

	if err != nil {
		return nil, oops.Wrapf(err, "failed to parse database DSN")
	}
	return cfg, nil
}

// NewPoolConfig parses the DSN and configures the pool with settings from
// config. Its telemetry goes to the process-wide providers: only the module,
// which is given DI's, can report to the ones the otel module provides.
func (c *Config) NewPoolConfig() (*pgxpool.Config, error) {
	return c.newPoolConfig(telemetry.Providers{Tracer: otel.GetTracerProvider(), Meter: otel.GetMeterProvider()})
}

func (c *Config) newPoolConfig(providers telemetry.Providers) (*pgxpool.Config, error) {
	poolConfig, err := safeParseConfig(c.DSN)
	if err != nil {
		return nil, err
	}

	c.Native.Apply(poolConfig)

	poolConfig.MaxConns = c.MaxOpenConns
	poolConfig.MinConns = c.MinConns
	poolConfig.MaxConnLifetime = c.MaxConnLifetime
	poolConfig.MaxConnIdleTime = c.MaxConnIdleTime
	poolConfig.HealthCheckPeriod = c.HealthCheckPeriod

	if c.StatementTimeout > 0 {
		if poolConfig.ConnConfig.RuntimeParams == nil {
			poolConfig.ConnConfig.RuntimeParams = map[string]string{}
		}
		poolConfig.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(c.StatementTimeout.Milliseconds(), 10)
	}

	instance := attribute.String(lakta.InstanceAttribute, c.Name)
	poolConfig.ConnConfig.Tracer = multitracer.New(
		&tracelog.TraceLog{
			Logger:   newLogger(),
			LogLevel: c.logLevelParsed,
			Config:   tracelog.DefaultTraceLogConfig(),
		},
		otelpgx.NewTracer(
			otelpgx.WithTracerProvider(providers.Tracer),
			otelpgx.WithMeterProvider(providers.Meter),
			otelpgx.WithTracerAttributes(instance),
			otelpgx.WithMeterAttributes(instance),
			// A span name has to be bounded; the statement itself stays in db.query.text.
			otelpgx.WithTrimSQLInSpanName(),
			otelpgx.WithSpanNameFunc(queryName),
		),
		newQueryMetricsTracer(providers.Meter, c.Name, poolConfig.ConnConfig.Database),
	)

	return poolConfig, nil
}

// Option configures the Module.
type Option func(m *Config)

// WithName sets the instance name for this module.
func WithName(name string) Option {
	return func(m *Config) { m.Name = name }
}

// WithMigrations sets the embedded migration filesystem (code-only; not from
// YAML). The FS root is expected to contain the Dir sub-path (default
// "migrations"), matching the //go:embed migrations/*.sql idiom.
func WithMigrations(fsys fs.FS) Option {
	return func(m *Config) { m.migrationsFS = fsys }
}

// GooseProvider builds a goose provider over db + fsys with the configured
// table, advisory session locker, and out-of-order toggle. It is the single
// migration code path shared by StartAsync and RunMigrations. Returns
// (nil, nil) when fsys is nil (no WithMigrations) so callers skip cleanly.
func (c *Config) GooseProvider(db *sql.DB, fsys fs.FS) (*goose.Provider, error) {
	if fsys == nil {
		return nil, nil
	}

	if c.Migrations.Dir != "" && c.Migrations.Dir != "." {
		sub, err := fs.Sub(fsys, c.Migrations.Dir)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to open migrations dir %q in embedded FS", c.Migrations.Dir)
		}
		fsys = sub
	}

	var opts []goose.ProviderOption

	if c.Migrations.Lock == lockAdvisory {
		locker, err := lock.NewPostgresSessionLocker()
		if err != nil {
			return nil, oops.Wrapf(err, "failed to create postgres session locker")
		}
		opts = append(opts, goose.WithSessionLocker(locker))
	}

	if c.Migrations.Table != "" {
		opts = append(opts, goose.WithTableName(c.Migrations.Table))
	}

	if c.Migrations.AllowMissing {
		opts = append(opts, goose.WithAllowOutofOrder(true))
	}

	provider, err := goose.NewProvider(goose.DialectPostgres, db, fsys, opts...)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to build goose provider")
	}

	return provider, nil
}
