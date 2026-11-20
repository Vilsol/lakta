package reflectcfg_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/reflectcfg"
	"github.com/Vilsol/lakta/pkg/reflectcfg/testdata/widget"
)

const (
	svcPath    = "app.svc"
	originFile = "file"
)

type serverBlock struct {
	ReadTimeout time.Duration `koanf:"read_timeout"`
	KeepAlive   bool          `koanf:"keep_alive"`
}

type routeConfig struct {
	Path string `koanf:"path"`
}

type describedServer struct {
	Port         uint16                 `koanf:"port"`
	Hosts        []string               `koanf:"hosts"`
	Server       serverBlock            `koanf:"server"`
	Routes       []routeConfig          `koanf:"routes"`
	Pools        map[string]serverBlock `koanf:"pools"         reload:"true"`
	Mirrors      []routeConfig          `koanf:"mirrors"`
	ClientSecret string                 `koanf:"client_secret" secret:"true"`
	Hook         func()                 `koanf:"-"`
}

type boundApp struct {
	Greeting string `koanf:"greeting"`
}

const describeGolden = `entries:
  - key: modules.http.server.default.port
    type: uint16
    value: "8080"
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__PORT
    reloadable: false
    secret: false
  - key: modules.http.server.default.hosts
    type: '[]string'
    value: '["a","b"]'
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__HOSTS
    reloadable: false
    secret: false
  - key: modules.http.server.default.server.read_timeout
    type: time.Duration
    value: 5s
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__SERVER__READ_TIMEOUT
    reloadable: false
    secret: false
  - key: modules.http.server.default.server.keep_alive
    type: bool
    value: "false"
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__SERVER__KEEP_ALIVE
    reloadable: false
    secret: false
  - key: modules.http.server.default.routes.0.path
    type: string
    value: /a
    env: ""
    reloadable: false
    secret: false
  - key: modules.http.server.default.routes.1.path
    type: string
    value: /b
    env: ""
    reloadable: false
    secret: false
  - key: modules.http.server.default.pools.api.read_timeout
    type: time.Duration
    value: 0s
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__POOLS__API__READ_TIMEOUT
    reloadable: true
    secret: false
  - key: modules.http.server.default.pools.api.keep_alive
    type: bool
    value: "false"
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__POOLS__API__KEEP_ALIVE
    reloadable: true
    secret: false
  - key: modules.http.server.default.pools.bulk.read_timeout
    type: time.Duration
    value: 1m0s
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__POOLS__BULK__READ_TIMEOUT
    reloadable: true
    secret: false
  - key: modules.http.server.default.pools.bulk.keep_alive
    type: bool
    value: "true"
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__POOLS__BULK__KEEP_ALIVE
    reloadable: true
    secret: false
  - key: modules.http.server.default.mirrors
    type: '[]reflectcfg_test.routeConfig'
    value: ""
    env: ""
    reloadable: false
    secret: false
  - key: modules.http.server.default.client_secret
    type: string
    value: <redacted>
    env: LAKTA_MODULES__HTTP__SERVER__DEFAULT__CLIENT_SECRET
    reloadable: false
    secret: true
  - key: app.svc.greeting
    type: string
    value: hi
    env: LAKTA_APP__SVC__GREETING
    reloadable: false
    secret: false
`

func TestDescribe_ExactPaths(t *testing.T) {
	t.Parallel()

	entries := []lakta.DescribedConfig{
		{Path: "modules.http.server.default", Value: describedServer{
			Port:         8080,
			Hosts:        []string{"a", "b"},
			Server:       serverBlock{ReadTimeout: 5 * time.Second},
			Routes:       []routeConfig{{Path: "/a"}, {Path: "/b"}},
			Pools:        map[string]serverBlock{"bulk": {ReadTimeout: time.Minute, KeepAlive: true}, "api": {}},
			ClientSecret: "s3cret",
		}},
		{Path: svcPath, Value: &boundApp{Greeting: "hi"}},
	}

	var buf bytes.Buffer
	testza.AssertNil(t, reflectcfg.Describe(&buf, entries))
	testza.AssertEqual(t, describeGolden, buf.String())
	testza.AssertNotContains(t, buf.String(), "s3cret")
}

func TestDescribe_EmptyStructHasNoEntries(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	testza.AssertNil(t, reflectcfg.Describe(&buf, []lakta.DescribedConfig{{Path: svcPath, Value: &struct{}{}}}))
	testza.AssertEqual(t, "entries: []\n", buf.String())
}

// Descriptions are opt-in: Describe itself never reads source, DescribeWith
// annotates with what the caller extracted beforehand.
func TestDescribeWith_Descriptions(t *testing.T) {
	t.Parallel()

	entries := []lakta.DescribedConfig{{Path: "app.limits", Value: widget.Limits{MaxItems: 7}}}

	var plain bytes.Buffer
	testza.AssertNil(t, reflectcfg.Describe(&plain, entries))
	testza.AssertNotContains(t, plain.String(), "description")

	docs := reflectcfg.SourceDescriptions(widget.Limits{})
	testza.AssertEqual(t, "Caps the page size", docs["github.com/Vilsol/lakta/pkg/reflectcfg/testdata/widget.Limits.MaxItems"])
	// config structs nested in the given one are covered
	testza.AssertEqual(t, "The number of tries", docs["github.com/Vilsol/lakta/pkg/reflectcfg/testdata/widget.Retry.Attempts"])

	var described bytes.Buffer
	testza.AssertNil(t, reflectcfg.DescribeWith(docs)(&described, entries))
	testza.AssertContains(t, described.String(), `  - key: app.limits.max_items
    type: int
    value: "7"
    env: LAKTA_APP__LIMITS__MAX_ITEMS
    description: Caps the page size
`)
}

type originConfig struct {
	Port   int               `koanf:"port"`
	Host   string            `koanf:"host"`
	Labels map[string]string `koanf:"labels"`
	Routes []routeConfig     `koanf:"routes"`
	Token  string            `koanf:"token"  secret:"true"`
}

const originGolden = `entries:
  - key: app.svc.port
    type: int
    value: "9090"
    default: "8080"
    origin: file
    env: LAKTA_APP__SVC__PORT
    reloadable: false
    secret: false
  - key: app.svc.host
    type: string
    value: ""
    default: ""
    origin: default
    env: LAKTA_APP__SVC__HOST
    reloadable: false
    secret: false
  - key: app.svc.labels
    type: map[string]string
    value: '{"a":"1","b":"2"}'
    default: '{"a":"0"}'
    origin: file,override
    env: LAKTA_APP__SVC__LABELS
    reloadable: false
    secret: false
  - key: app.svc.routes.0.path
    type: string
    value: /a
    origin: file
    env: ""
    reloadable: false
    secret: false
  - key: app.svc.token
    type: string
    value: <redacted>
    default: <redacted>
    origin: override
    env: LAKTA_APP__SVC__TOKEN
    reloadable: false
    secret: true
`

// The default comes from the module's code-level config, the origin from the
// keys the loader read: a list is one loaded key above its items, a map of
// scalars one key per entry.
func TestDescribe_DefaultsAndOrigins(t *testing.T) {
	t.Parallel()

	entries := []lakta.DescribedConfig{{
		Path: svcPath,
		Value: originConfig{
			Port:   9090,
			Labels: map[string]string{"a": "1", "b": "2"},
			Routes: []routeConfig{{Path: "/a"}},
			Token:  "s3cret",
		},
		Default: &originConfig{Port: 8080, Labels: map[string]string{"a": "0"}, Token: "dev-only"},
		Origins: map[string]string{
			"app.svc.port":     originFile,
			"app.svc.labels.a": "override",
			"app.svc.labels.b": originFile,
			"app.svc.routes":   originFile,
			"app.svc.token":    "override",
			"app.other.host":   originFile,
		},
	}}

	var buf bytes.Buffer
	testza.AssertNil(t, reflectcfg.Describe(&buf, entries))
	testza.AssertEqual(t, originGolden, buf.String())
	testza.AssertNotContains(t, buf.String(), "dev-only")
}
