package grpcclient

import (
	"context"
	"reflect"
	"slices"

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

// Constructors returns the interceptor constructors, whose parameters the
// runtime resolves before Init.
func (m *Module) Constructors() []lakta.Constructor {
	return append(slices.Clone(m.config.UnaryInterceptors), m.config.StreamInterceptors...)
}

// Init creates the gRPC connection and registers typed clients.
func (m *Module) Init(ctx context.Context) error {
	// Create connection using config-provided options
	dialOptions, err := m.config.DialOptions()
	if err != nil {
		return oops.Wrapf(err, "failed to resolve dial options")
	}

	unary, err := constructInterceptors[grpc.UnaryClientInterceptor](ctx, m.config.UnaryInterceptors)
	if err != nil {
		return err
	}

	stream, err := constructInterceptors[grpc.StreamClientInterceptor](ctx, m.config.StreamInterceptors)
	if err != nil {
		return err
	}

	if m.config.PropagateRequestID {
		unary = append([]grpc.UnaryClientInterceptor{requestIDUnaryInterceptor}, unary...)
		stream = append([]grpc.StreamClientInterceptor{requestIDStreamInterceptor}, stream...)
	}

	dialOptions = append(dialOptions, grpc.WithChainUnaryInterceptor(unary...), grpc.WithChainStreamInterceptor(stream...))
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

// constructInterceptors builds the interceptors from DI, in registration order.
// A constructor that returns nil contributes none.
func constructInterceptors[T any](ctx context.Context, constructors []lakta.Constructor) ([]T, error) {
	interceptors := make([]T, 0, len(constructors))

	for _, constructor := range constructors {
		values, err := constructor.Call(ctx)
		if err != nil {
			return nil, oops.Wrapf(err, "failed to construct grpc client interceptor")
		}

		if len(values) == 0 || reflect.ValueOf(values[0]).IsNil() {
			continue
		}

		// The option already checked the first result converts to T.
		if interceptor, ok := lakta.As[T](values[0]); ok {
			interceptors = append(interceptors, interceptor)
		}
	}

	return interceptors, nil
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
