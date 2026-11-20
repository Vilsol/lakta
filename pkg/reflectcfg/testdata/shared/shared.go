// Package shared is a test fixture: a config struct that modules in other
// packages nest, like config.TLS.
package shared

// TLS holds file-path based transport security settings.
type TLS struct {
	// CertFile is the path to the PEM certificate.
	CertFile string `koanf:"cert_file"`

	// MinVersion is the lowest protocol version accepted.
	MinVersion string `enum:"1.2,1.3" koanf:"min_version"`

	// Insecure skips peer verification.
	Insecure bool `koanf:"insecure"`
}
