package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/health"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/reflectcfg"
)

const describedHealth = `entries:
  - key: modules.config.config.default.drain_delay
    type: time.Duration
    value: 5s
    default: 5s
    origin: default
    env: LAKTA_MODULES__CONFIG__CONFIG__DEFAULT__DRAIN_DELAY
    reloadable: false
    secret: false
  - key: modules.health.health.default.component_name
    type: string
    value: api
    default: ""
    origin: file
    env: LAKTA_MODULES__HEALTH__HEALTH__DEFAULT__COMPONENT_NAME
    reloadable: false
    secret: false
  - key: modules.health.health.default.component_version
    type: string
    value: v2
    default: ""
    origin: override
    env: LAKTA_MODULES__HEALTH__HEALTH__DEFAULT__COMPONENT_VERSION
    reloadable: false
    secret: false
  - key: modules.health.health.default.drain_check
    type: bool
    value: "true"
    default: "true"
    origin: default
    env: LAKTA_MODULES__HEALTH__HEALTH__DEFAULT__DRAIN_CHECK
    reloadable: false
    secret: false
  - key: modules.health.health.other.component_name
    type: string
    value: ""
    default: ""
    origin: default
    env: LAKTA_MODULES__HEALTH__HEALTH__OTHER__COMPONENT_NAME
    reloadable: false
    secret: false
  - key: modules.health.health.other.component_version
    type: string
    value: ""
    default: ""
    origin: default
    env: LAKTA_MODULES__HEALTH__HEALTH__OTHER__COMPONENT_VERSION
    reloadable: false
    secret: false
  - key: modules.health.health.other.drain_check
    type: bool
    value: "true"
    default: "true"
    origin: default
    env: LAKTA_MODULES__HEALTH__HEALTH__OTHER__DRAIN_CHECK
    reloadable: false
    secret: false
`

// The runtime hands the describer what only it can collect: each module's
// code-level default and, from the config module, the origin of every key.
func TestDescribeReportsDefaultsAndOrigins(t *testing.T) {
	dir := t.TempDir()
	file := "modules:\n  health:\n    health:\n      default:\n        component_name: api\n        component_version: v1\n" //nolint:dupword // the health module sits under the health category
	testza.AssertNoError(t, os.WriteFile(filepath.Join(dir, "lakta.yaml"), []byte(file), 0o600))

	t.Setenv(lakta.DescribeEnv, "config")

	var buf bytes.Buffer
	err := lakta.NewRuntime(
		config.NewModule(
			config.WithConfigDirs(dir),
			config.WithValues(map[string]any{"modules.health.health.default.component_version": "v2"}),
		),
		health.NewModule(),
		health.NewModule(health.WithName("other")),
	).WithDescriber(func(_ io.Writer, entries []lakta.DescribedConfig) error {
		return reflectcfg.Describe(&buf, entries)
	}).RunContext(t.Context())

	testza.AssertNoError(t, err)
	testza.AssertEqual(t, describedHealth, buf.String())
}
