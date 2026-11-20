package config

import "github.com/knadh/koanf/v2"

// Base carries what every configurable module would otherwise repeat: its
// instance name and the ConfigPath / LoadConfig / DescribeConfig trio. Embed it
// and point it at the module's own config struct:
//
//	type Module struct {
//		config.Base[Config]
//
//		config Config
//	}
//
//	func NewModule(options ...Option) *Module {
//		m := &Module{config: NewConfig(options...)}
//		m.Base = config.NewBase(config.CategoryDB, "pgx", m.config.Name, &m.config)
//		return m
//	}
type Base[C any] struct {
	name string
	path string
	cfg  *C
}

// NewBase binds a module instance to its config path
// (modules.<category>.<moduleType>.<name>) and to the config struct that path
// is loaded into.
func NewBase[C any](category, moduleType, name string, cfg *C) Base[C] {
	if name == "" {
		name = DefaultInstanceName
	}

	return Base[C]{name: name, path: ModulePath(category, moduleType, name), cfg: cfg}
}

// Name returns the instance name.
func (b Base[C]) Name() string { return b.name }

// ConfigPath returns the koanf path for this instance's configuration.
func (b Base[C]) ConfigPath() string { return b.path }

// LoadConfig unmarshals the instance's configuration over the module's config.
func (b Base[C]) LoadConfig(k *koanf.Koanf) error {
	return UnmarshalKoanf(b.cfg, k, b.path)
}

// DescribeConfig returns the config as it would be after loading from k,
// without changing the module.
func (b Base[C]) DescribeConfig(k *koanf.Koanf) (any, error) {
	cfg := *b.cfg
	err := UnmarshalKoanf(&cfg, k, b.path)
	return cfg, err
}
