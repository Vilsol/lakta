// data microservice
//   - Connects to a PostgreSQL database.
//   - Exposes a gRPC server that serves database entities.
//   - Exposes a gRPC server that serves health checks.
//   - Exposes a management server that serves /health, /ready and /metrics.
//
// A `migrate` subcommand applies the embedded schema migrations out-of-band
// (init-container / prod path) and exits, without starting the runtime.
package main

import (
	"context"
	stdsql "database/sql"
	"embed"
	"errors"
	"log/slog"
	"os"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/db/drivers/pgx"
	"github.com/Vilsol/lakta/pkg/db/sql"
	apperrors "github.com/Vilsol/lakta/pkg/errors"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/health"
	"github.com/Vilsol/lakta/pkg/http/management"
	"github.com/Vilsol/lakta/pkg/lakta"
	loggingslog "github.com/Vilsol/lakta/pkg/logging/slog"
	"github.com/Vilsol/lakta/pkg/logging/tint"
	"github.com/Vilsol/lakta/pkg/otel"
	"github.com/Vilsol/slox"
	"github.com/jackc/pgx/v5/pgconn"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const pgxInstance = "main"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := runMigrate(); err != nil {
			os.Exit(1)
		}
		return
	}

	runtime := lakta.NewRuntime(
		config.NewModule(
			config.WithConfigDirs(".", "./config"),
			config.WithArgs(os.Args[1:]),
		),

		tint.NewModule(),
		loggingslog.NewModule(),
		otel.NewModule(),
		health.NewModule(),
		// Named after the service: the three share one config file, and each
		// needs a management port of its own.
		management.NewModule(management.WithName("data")),
		pgx.NewModule(pgx.WithName(pgxInstance), pgx.WithMigrations(migrationsFS)),
		sql.NewModule(),
		lakta.Provide(newErrorMappers),
		grpcserver.NewModule(
			grpcserver.WithService(&v1.DataService_ServiceDesc, NewServer),
		),
	)

	if err := runtime.Run(); err != nil {
		os.Exit(1)
		return
	}
}

// foreignKeyViolation is the SQLSTATE Postgres reports for a reference to a row that does not exist.
const foreignKeyViolation = "23503"

// newErrorMappers says once what the driver's "no rows" means to a caller, so
// the handlers wrap a failed query the same way whether or not the row exists.
func newErrorMappers() *apperrors.Mappers {
	return apperrors.NewMappers(func(err error) (*apperrors.AppError, bool) {
		if errors.Is(err, stdsql.ErrNoRows) {
			return apperrors.NotFound("not found"), true
		}

		// An ID that names nothing: the client's mistake, not a broken query.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation {
			return apperrors.FailedPrecondition("a referenced record does not exist"), true
		}

		return nil, false
	})
}

// runMigrate loads this service's pgx config from the standard config sources
// and applies the embedded migrations via the same code path as StartAsync,
// then exits. This is the production/init-container migration entrypoint.
func runMigrate() error {
	ctx := lakta.NewContext(context.Background())

	cfgModule := config.NewModule(
		config.WithConfigDirs(".", "./config"),
		config.WithArgs(os.Args[2:]),
	)
	if err := lakta.InitModule(ctx, cfgModule); err != nil {
		slox.Error(ctx, "failed to load config", slog.Any("error", err))
		return err
	}

	cfg := pgx.NewConfig(pgx.WithName(pgxInstance))
	if err := config.UnmarshalKoanf(&cfg, cfgModule.Koanf(), config.ModulePath(config.CategoryDB, "pgx", pgxInstance)); err != nil {
		slox.Error(ctx, "failed to load pgx config", slog.Any("error", err))
		return err
	}

	if err := pgx.RunMigrations(ctx, &cfg, migrationsFS); err != nil {
		slox.Error(ctx, "failed to run migrations", slog.Any("error", err))
		return err
	}

	slox.Info(ctx, "migrations applied")
	return nil
}
