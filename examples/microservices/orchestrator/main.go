// orchestrator microservice
//   - Connects to the data microservice.
//   - Runs Temporal workflows that orchestrate order processing.
//   - Exposes a gRPC server that serves health checks.
//   - Exposes a management server that serves /health, /ready and /metrics.
package main

import (
	"os"

	v1 "github.com/Vilsol/lakta/examples/microservices/gen/go/example/v1"
	"github.com/Vilsol/lakta/pkg/config"
	grpcclient "github.com/Vilsol/lakta/pkg/grpc/client"
	grpcserver "github.com/Vilsol/lakta/pkg/grpc/server"
	"github.com/Vilsol/lakta/pkg/health"
	"github.com/Vilsol/lakta/pkg/http/management"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/logging/slog"
	"github.com/Vilsol/lakta/pkg/logging/tint"
	"github.com/Vilsol/lakta/pkg/otel"
	"github.com/Vilsol/lakta/pkg/workflows/temporal"
	"go.temporal.io/sdk/worker"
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
		management.NewModule(management.WithName("orchestrator")),
		grpcclient.NewModule(
			grpcclient.WithName("data"),
			grpcclient.WithClient(v1.NewDataServiceClient),
		),
		lakta.Provide(NewActivities),
		temporal.NewModule(
			temporal.WithRegistrar(func(w worker.Worker, activities *Activities) {
				w.RegisterWorkflow(SingleOrderWorkflow)
				w.RegisterActivity(activities)
			}),
		),
		grpcserver.NewModule(
			grpcserver.WithService(&v1.WorkflowService_ServiceDesc, NewServer),
		),
	)

	if err := runtime.Run(); err != nil {
		os.Exit(1)
		return
	}
}
