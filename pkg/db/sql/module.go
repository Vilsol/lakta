package sql

import (
	"context"
	"database/sql"
	"reflect"

	"github.com/Masterminds/squirrel"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/samber/oops"
)

// Module provides a squirrel query builder via DI.
type Module struct {
	lakta.NamedBase
}

// Option configures the Module.
type Option func(m *Module)

// WithName builds the query builder from the *sql.DB instance of the same name
// and registers it under that name. Without it the module takes the default
// (or only) *sql.DB.
func WithName(name string) Option {
	return func(m *Module) { m.NamedBase = lakta.NewNamedBase(name) }
}

// NewModule creates a new SQL query builder module.
func NewModule(options ...Option) *Module {
	m := &Module{}
	for _, option := range options {
		option(m)
	}

	return m
}

// Init provides a squirrel statement builder backed by this instance's *sql.DB.
func (m *Module) Init(_ context.Context, dbs lakta.Instances[*sql.DB]) (*squirrel.StatementBuilderType, error) {
	name := m.Name()
	if name == "" {
		// Unnamed: the same choice a plain *sql.DB parameter makes.
		name = lakta.DefaultInstance
		if names := dbs.Names(); len(names) == 1 {
			name = names[0]
		}
	}

	db, err := dbs.Get(name)
	if err != nil {
		return nil, oops.Wrapf(err, "failed to retrieve SQL runner")
	}

	cache := squirrel.NewStmtCache(db)
	instance := squirrel.StatementBuilder.
		PlaceholderFormat(squirrel.Dollar).
		RunWith(cache)

	return &instance, nil
}

// Dependencies keeps *sql.DB required: taking it through lakta.Instances, to
// pick one by name, only orders the module after its providers.
func (m *Module) Dependencies() ([]reflect.Type, []reflect.Type) {
	return []reflect.Type{
		reflect.TypeFor[*sql.DB](),
	}, nil
}

// Shutdown is a no-op for this module.
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
