package lakta

import (
	"context"
	"io"
	"os"

	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
)

const (
	// DescribeEnv switches Run into describe mode: print configuration, start nothing.
	DescribeEnv = "LAKTA_DESCRIBE"

	describeConfig = "config"
)

// ConfigDescriber reports a module's effective configuration from k without
// initializing the module or validating the result.
type ConfigDescriber interface {
	DescribeConfig(k *koanf.Koanf) (any, error)
}

// ConfigDefaulter is optionally implemented by a ConfigDescriber: it reports
// the module's configuration as set in code (defaults plus options), before
// any configuration source.
type ConfigDefaulter interface {
	DefaultConfig() any
}

// DescribeLoader loads the configuration describe mode reports: config files
// only, without environment, flags, profile overlay or secret files.
type DescribeLoader interface {
	LoadForDescribe() (*koanf.Koanf, error)
}

// OriginDescriber is optionally implemented by a DescribeLoader: it names the
// source (e.g. "file") of every key LoadForDescribe loads, by full dotted key.
type OriginDescriber interface {
	DescribeOrigins() (map[string]string, error)
}

// DescribedConfig is one module's configuration at its koanf path. Default is
// nil for a module that is no ConfigDefaulter. Origins is shared by all entries
// and nil when the loader is no OriginDescriber; a key missing from a non-nil
// Origins was set by no source.
type DescribedConfig struct {
	Path    string
	Value   any
	Default any
	Origins map[string]string
}

// Describer renders described configuration, e.g. reflectcfg.Describe.
type Describer func(w io.Writer, entries []DescribedConfig) error

// WithDescriber sets the renderer used when LAKTA_DESCRIBE=config.
func (r *Runtime) WithDescriber(fn Describer) *Runtime {
	r.describer = fn
	return r
}

func (r *Runtime) describe(_ context.Context, mode string) error {
	if mode != describeConfig {
		return oops.Errorf("unknown %s mode %q (want %q)", DescribeEnv, mode, describeConfig)
	}
	if r.describer == nil {
		return oops.Errorf("describe mode needs Runtime.WithDescriber")
	}

	sorted, _, err := sortModules(r.modules, nil)
	if err != nil {
		return err
	}

	k := koanf.New(".")
	var origins map[string]string
	for _, module := range sorted {
		if l, ok := module.(DescribeLoader); ok {
			if k, err = l.LoadForDescribe(); err != nil {
				return oops.Wrapf(err, "failed to load config for describe")
			}
			if o, reportsOrigins := module.(OriginDescriber); reportsOrigins {
				if origins, err = o.DescribeOrigins(); err != nil {
					return oops.Wrapf(err, "failed to resolve config origins for describe")
				}
			}
			break
		}
	}

	var entries []DescribedConfig
	for _, module := range sorted {
		d, ok := module.(ConfigDescriber)
		if !ok {
			continue
		}
		c, ok := module.(Configurable)
		if !ok {
			continue
		}
		value, err := d.DescribeConfig(k)
		if err != nil {
			return oops.With("path", c.ConfigPath()).Wrapf(err, "failed to describe config")
		}

		entry := DescribedConfig{Path: c.ConfigPath(), Value: value, Origins: origins}
		if def, ok := module.(ConfigDefaulter); ok {
			entry.Default = def.DefaultConfig()
		}
		entries = append(entries, entry)
	}

	return r.describer(os.Stdout, entries)
}
