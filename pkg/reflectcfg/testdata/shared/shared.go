// Package shared is a test fixture: a config struct that modules in other
// packages nest, like config.TLS.
package shared

import "time"

// TLS holds file-path based transport security settings.
type TLS struct {
	// CertFile is the path to the PEM certificate.
	CertFile string `koanf:"cert_file"`

	// MinVersion is the lowest protocol version accepted.
	MinVersion string `enum:"1.2,1.3" koanf:"min_version"`

	// Insecure skips peer verification.
	Insecure bool `koanf:"insecure"`
}

// EngineMode selects how an Engine schedules work.
type EngineMode int

// Engine is shaped like the config struct of a library a module wraps: its
// fields carry no tags and not all of them are plain data.
type Engine struct {
	EngineLimits

	// Workers is the number of goroutines.
	Workers int

	// IdleTimeout stops workers that have been idle this long.
	IdleTimeout time.Duration

	// Mode selects the scheduling mode.
	Mode EngineMode

	// Queues lists the queues to drain.
	Queues []string

	// Labels are attached to every job.
	Labels map[string]string

	// Verbose turns debug output on.
	Verbose *bool

	// Pool tunes the worker pool.
	Pool *EnginePool

	// Host is the address the engine binds.
	Host string

	// OnError is called for every failed job.
	OnError func(error)
}

// EngineLimits bounds what an Engine accepts.
type EngineLimits struct {
	// MaxJobs caps the queue length.
	MaxJobs int
}

// EnginePool sizes the worker pool of an Engine.
type EnginePool struct {
	// MinIdle is the number of workers kept warm.
	MinIdle int

	// Warm starts the workers before the first job.
	Warm bool

	// Dial opens a worker connection.
	Dial func() error
}
