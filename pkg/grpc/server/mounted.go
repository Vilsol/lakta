package grpcserver

import (
	"context"
	"slices"
	"strings"

	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// MountedService describes a service the server serves.
type MountedService struct {
	Descriptor *grpc.ServiceDesc

	// Exempt marks the module's own health service (health_check): its calls
	// bypass the limits, deadline, auth and authz slots, so nothing in those
	// slots ever sees its procedures. A health service the application
	// registers with WithService is not exempt.
	Exempt bool
}

// Procedures lists the service's full method names, "/pkg.Service/Method" as
// info.FullMethod gives them: unary methods, then streams.
func (s MountedService) Procedures() []string {
	procedures := make([]string, 0, len(s.Descriptor.Methods)+len(s.Descriptor.Streams))
	for _, method := range s.Descriptor.Methods {
		procedures = append(procedures, "/"+s.Descriptor.ServiceName+"/"+method.MethodName)
	}
	for _, stream := range s.Descriptor.Streams {
		procedures = append(procedures, "/"+s.Descriptor.ServiceName+"/"+stream.StreamName)
	}

	return procedures
}

// MountedHook runs in Init once the pipeline is built and every service is
// registered, so what sits in a slot can check itself against what the server
// serves. An error fails Init.
type MountedHook func(ctx context.Context, services []MountedService) error

// WithMountedHook registers a hook that receives the served services, sorted
// by name (code-only).
func WithMountedHook(fn MountedHook) Option {
	return func(m *Config) { m.MountedHooks = append(m.MountedHooks, fn) }
}

func (c *Config) mounted() []MountedService {
	services := make([]MountedService, 0, len(c.Services)+len(c.serviceConstructors)+1)
	for descriptor := range c.Services {
		services = append(services, MountedService{Descriptor: descriptor})
	}
	for descriptor := range c.serviceConstructors {
		services = append(services, MountedService{Descriptor: descriptor})
	}
	if c.HealthCheck {
		services = append(services, MountedService{Descriptor: &healthpb.Health_ServiceDesc, Exempt: true})
	}

	slices.SortFunc(services, func(a, b MountedService) int {
		return strings.Compare(a.Descriptor.ServiceName, b.Descriptor.ServiceName)
	})

	return services
}
