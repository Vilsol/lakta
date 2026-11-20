package spiffe

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/hellofresh/health-go/v5"
	"github.com/samber/oops"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

// Module provides a *Source at modules.auth.spiffe.<instance>.
type Module struct {
	config.Base[Config]

	config Config
	source *Source
	cancel context.CancelFunc
}

// NewModule creates a new SPIFFE module.
func NewModule(options ...Option) *Module {
	m := &Module{config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryAuth, "spiffe", m.config.Name, &m.config)

	return m
}

// Source returns the module's SVID source (nil before Init).
func (m *Module) Source() *Source { return m.source }

// Init validates config, provides the *Source and starts connecting to the
// agent in the background.
func (m *Module) Init(ctx context.Context, profile lakta.Optional[config.Profile], h lakta.Optional[*health.Health]) (*Source, error) {
	if m.config.SocketPath == "" {
		return nil, oops.Errorf("spiffe: socket_path is required")
	}
	td, err := spiffeid.TrustDomainFromString(m.config.TrustDomain)
	if err != nil {
		return nil, oops.Wrapf(err, "spiffe: invalid trust_domain %q", m.config.TrustDomain)
	}
	if active := activeProfile(profile); active.IsProduction() && strings.HasSuffix(td.Name(), ".local") {
		return nil, oops.Errorf("spiffe: trust domain %q is a development domain; refused under production profile %q", td.Name(), active)
	}

	m.source = &Source{trustDomain: td}

	if registry, ok := h.Get(); ok {
		if rerr := registry.Register(health.Config{Name: "spiffe-" + m.config.Name, Check: m.source.Ready}); rerr != nil {
			return nil, oops.Wrapf(rerr, "spiffe: failed to register readiness check")
		}
	}

	bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m.cancel = cancel
	go m.source.connect(bg, m.config.SocketPath, func(err error) {
		slox.Warn(bg, "spiffe: Workload API not available, retrying", slog.Any("error", err))
	})

	return m.source, nil
}

func activeProfile(profile lakta.Optional[config.Profile]) config.Profile {
	if p, ok := profile.Get(); ok {
		return p
	}
	return config.Profile(os.Getenv("LAKTA_PROFILE"))
}

// Shutdown stops the background connection.
func (m *Module) Shutdown(_ context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}
