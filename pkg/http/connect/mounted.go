package connect

import (
	"context"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// MountedService describes a protobuf service mounted on the server.
type MountedService struct {
	Path       string
	Descriptor protoreflect.ServiceDescriptor
	// Chained reports whether the interceptor slots run for the service's
	// RPCs: true for a WithService registrar that used the handler options it
	// was given, false for a WithHandler or WithUnprotectedHandler mount.
	Chained bool
}

// MountedHook runs in Init after every service is mounted (interceptors are
// built before registrars run, so slot owners learn the services here). An
// error fails Init.
type MountedHook func(ctx context.Context, services []MountedService) error

// WithMountedHook registers a hook that receives the mounted services.
func WithMountedHook(fn MountedHook) Option {
	return func(m *Config) { m.MountedHooks = append(m.MountedHooks, fn) }
}

// resolveMounted maps mux paths ("/pkg.Service/") to service descriptors from
// the global registry; paths that are not protobuf services are returned as
// unresolved. chained holds the paths whose handlers took the slot chain.
func resolveMounted(paths []string, chained map[string]bool) ([]MountedService, []string) {
	services := make([]MountedService, 0, len(paths))
	var unresolved []string
	for _, path := range paths {
		name := protoreflect.FullName(strings.Trim(path, "/"))
		if !name.IsValid() {
			unresolved = append(unresolved, path)
			continue
		}
		d, err := protoregistry.GlobalFiles.FindDescriptorByName(name)
		if err != nil {
			unresolved = append(unresolved, path)
			continue
		}
		sd, ok := d.(protoreflect.ServiceDescriptor)
		if !ok {
			unresolved = append(unresolved, path)
			continue
		}
		services = append(services, MountedService{Path: path, Descriptor: sd, Chained: chained[path]})
	}
	return services, unresolved
}

// procedures maps every "/pkg.Service/Method" path to whether the RPC is unary.
func procedures(services []MountedService) map[string]bool {
	result := make(map[string]bool)
	for _, s := range services {
		methods := s.Descriptor.Methods()
		for i := range methods.Len() {
			md := methods.Get(i)
			result["/"+string(s.Descriptor.FullName())+"/"+string(md.Name())] = !md.IsStreamingClient() && !md.IsStreamingServer()
		}
	}
	return result
}
