package authconnect

import (
	"context"

	connectmod "github.com/Vilsol/lakta/pkg/http/connect"
)

// Authorizer supplies the authz slot and learns the mounted services. An
// authorizer that also has IsPublic(procedure string) bool marks procedures
// that accept calls without a token.
type Authorizer interface {
	// Slot returns what goes into the authz slot, as for connectmod.WithSlot:
	// a connect.Interceptor, or a constructor returning one whose parameters
	// are resolved from DI at Init. It must wrap streaming handlers too.
	Slot() any
	Mounted(ctx context.Context, services []connectmod.MountedService) error
}

type publicProcedures interface {
	IsPublic(procedure string) bool
}

// WithAuthorizer appends New(opts...) to SlotAuth, with WithPublic(a.IsPublic)
// first when a has IsPublic so opts can override it, appends a.Slot() to
// SlotAuthz and adds a.Mounted as a mounted hook; what those slots already
// hold stays and runs first. A nil a adds nothing; combine with
// connectmod.WithRequiredSlots so a missing authorizer fails Init.
func WithAuthorizer(a Authorizer, opts ...Option) connectmod.Option {
	return func(c *connectmod.Config) {
		if a == nil {
			return
		}
		if p, ok := a.(publicProcedures); ok {
			opts = append([]Option{WithPublic(p.IsPublic)}, opts...)
		}
		connectmod.WithSlot(connectmod.SlotAuth, New(opts...))(c)
		connectmod.WithSlot(connectmod.SlotAuthz, a.Slot())(c)
		connectmod.WithMountedHook(a.Mounted)(c)
	}
}
