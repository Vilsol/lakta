package httpclient

import (
	"context"
	"net/http"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
)

// Module provides a *http.Client, configured at modules.http.client.<instance>.
type Module struct {
	config.Base[Config]

	config    Config
	transport http.RoundTripper
}

// NewModule creates an HTTP client module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryHTTP, "client", m.config.Name, &m.config)

	return m
}

// Constructors returns the slot constructors, whose parameters are
// dependencies of the module.
func (m *Module) Constructors() []lakta.Constructor { return m.config.Slots.Constructors() }

// Init builds the transport and the pipeline around it, and provides the
// *http.Client.
func (m *Module) Init(ctx context.Context) (*http.Client, error) {
	m.transport = m.config.Transport
	if m.transport == nil {
		m.transport = m.config.HTTPTransport()
	}

	rt, err := m.config.pipeline(ctx, m.transport)
	if err != nil {
		return nil, err
	}

	if m.config.BaseURL != "" {
		base, err := m.config.ParsedBaseURL()
		if err != nil {
			return nil, err
		}
		rt = resolveBaseURL(base, rt)
	}

	return &http.Client{Transport: rt}, nil
}

// Shutdown closes idle connections.
func (m *Module) Shutdown(_ context.Context) error {
	// http.Client.CloseIdleConnections stops at the outermost pipeline entry,
	// which need not pass the call on.
	if closer, ok := m.transport.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}

	return nil
}
