package grpcclient

import (
	"context"
	"reflect"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
	"google.golang.org/grpc"
)

// Module manages a gRPC client connection lifecycle.
type Module struct {
	config.Base[Config]

	config Config
	conn   *grpc.ClientConn
}

// NewModule creates a new gRPC client module with the given options.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryGRPC, "client", m.config.Name, &m.config)

	return m
}

// Constructors returns the slot constructors, whose parameters the runtime
// resolves before Init.
func (m *Module) Constructors() []lakta.Constructor {
	return m.config.Slots.Constructors()
}

// Init creates the gRPC connection and registers typed clients.
func (m *Module) Init(ctx context.Context) error {
	// Create connection using config-provided options
	dialOptions, err := m.config.DialOptions()
	if err != nil {
		return oops.Wrapf(err, "failed to resolve dial options")
	}

	built, err := m.config.buildPipeline(ctx)
	if err != nil {
		return err
	}

	for _, handler := range built.stats {
		dialOptions = append(dialOptions, grpc.WithStatsHandler(handler))
	}

	dialOptions = append(dialOptions, grpc.WithChainUnaryInterceptor(built.unary...), grpc.WithChainStreamInterceptor(built.stream...))
	dialOptions = append(dialOptions, m.config.ExtraDialOptions...)

	conn, err := grpc.NewClient(m.config.Target, dialOptions...)
	if err != nil {
		return oops.Wrap(err)
	}
	m.conn = conn

	// Register typed clients from config
	for _, register := range m.config.ClientRegistrars {
		register(ctx, conn)
	}

	return nil
}

// Provides declares the typed clients registered through WithClient: their
// types come from the option's type parameter, which Init's signature cannot
// express.
func (m *Module) Provides() []reflect.Type {
	return m.config.clientTypes
}

// Shutdown closes the gRPC client connection.
func (m *Module) Shutdown(_ context.Context) error {
	return oops.Wrapf(m.conn.Close(), "failed to close gRPC client connection")
}
