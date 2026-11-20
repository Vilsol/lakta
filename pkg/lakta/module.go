package lakta

import (
	"context"
	"reflect"
)

// Module is the base interface for all lakta modules.
//
// A module also has an Init method, which the runtime finds by name because
// its signature is the module's dependency declaration, exactly like an app
// constructor: parameters are resolved from DI (context.Context is passed
// through, Optional[T] and Instances[T] are allowed) and results, minus a
// trailing error, are registered for other modules under this module's
// instance name. The simplest form is still
//
//	func (m *Module) Init(ctx context.Context) error
//
// and a module that needs a health registry and provides a pool writes
//
//	func (m *Module) Init(ctx context.Context, h lakta.Optional[*health.Health]) (*pgxpool.Pool, error)
//
// A nil result is not registered, so a module can decline to provide a type.
type Module interface {
	Shutdown(ctx context.Context) error
}

// SyncModule extends Module with a blocking Start method for long-running services.
type SyncModule interface {
	Module
	Start(ctx context.Context) error
}

// AsyncModule extends Module with a non-blocking StartAsync method for background tasks.
type AsyncModule interface {
	Module
	StartAsync(ctx context.Context) error
}

// Provider declares types a module registers that its Init signature cannot
// express, such as types chosen by an option's type parameter.
type Provider interface {
	Provides() []reflect.Type
}

// Dependent declares dependencies a module's Init signature cannot express.
// Required types with no registered provider cause a startup error before any Init fires.
// Optional types with no registered provider are silently skipped.
type Dependent interface {
	Dependencies() (required, optional []reflect.Type)
}

// ConstructorHolder is implemented by modules whose options accept app
// constructors (routers, services, jobs). The runtime adds those
// constructors' dependencies to the module's own.
type ConstructorHolder interface {
	Constructors() []Constructor
}

// Disableable is implemented by modules that configuration can switch off.
// The runtime asks after loading the module's config: a disabled module is not
// initialized, started or shut down, and anything that requires a type it
// would have provided fails startup with an error naming it.
type Disableable interface {
	Enabled() bool
}
