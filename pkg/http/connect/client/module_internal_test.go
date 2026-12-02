package connectclient

import "github.com/Vilsol/lakta/pkg/lakta"

var (
	_ lakta.Module            = (*Module)(nil)
	_ lakta.Configurable      = (*Module)(nil)
	_ lakta.NamedModule       = (*Module)(nil)
	_ lakta.ConstructorHolder = (*Module)(nil)
)
