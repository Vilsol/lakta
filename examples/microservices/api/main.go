// api microservice
//   - Connects to the data and orchestrator microservices.
//   - Exposes a HTTP server that serves the API.
//   - Exposes a HTTP server that serves health checks.
//   - Exposes a management server that serves /health, /ready and /metrics.
package main

import (
	"os"
	"time"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	"github.com/Vilsol/lakta/pkg/config"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	"github.com/Vilsol/lakta/pkg/health"
	fiberserver "github.com/Vilsol/lakta/pkg/http/fiber"
	"github.com/Vilsol/lakta/pkg/http/management"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/logging/slog"
	"github.com/Vilsol/lakta/pkg/logging/tint"
	"github.com/Vilsol/lakta/pkg/otel"
)

func main() {
	runtime := lakta.NewRuntime(
		config.NewModule(
			config.WithConfigDirs(".", "./config"),
			config.WithArgs(os.Args[1:]),
		),

		tint.NewModule(),
		slog.NewModule(),
		otel.NewModule(),
		health.NewModule(),
		// Named after the service: the three share one config file, and each
		// needs a management port of its own.
		management.NewModule(management.WithName("api")),
		grpcclient.NewModule(
			grpcclient.WithName("data"),
			grpcclient.WithClient(v1.NewDataServiceClient),
		),
		grpcclient.NewModule(
			grpcclient.WithName("orchestrator"),
			grpcclient.WithClient(v1.NewWorkflowServiceClient),
		),
		lakta.Provide(newHandlers),
		fiberserver.NewModule(
			func(c *fiberserver.Config) {
				c.ReadTimeout = 30 * time.Second  //nolint:mnd
				c.WriteTimeout = 30 * time.Second //nolint:mnd
			},
			fiberserver.WithRouter(registerRoutes),
		),
	)

	if err := runtime.Run(); err != nil {
		os.Exit(1)
		return
	}
}
