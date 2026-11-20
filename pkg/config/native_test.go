package config_test

import (
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/lakta/pkg/testkit"
)

// The lib* types stand in for the config struct of a wrapped library.
type libMode int

type libTLS struct {
	ServerName string
	MinVersion uint16
	Verify     func() error
}

type libColors struct {
	Info string
	Warn string
}

type LibConn struct {
	Host           string
	ConnectTimeout time.Duration
	Dial           func()
}

type libItem struct {
	Name string
}

type libOptions struct {
	LibConn

	ReadTimeout        time.Duration
	BodyLimit          int
	CaseSensitive      bool
	ServerHeader       string
	EnableIPValidation bool
	Mode               libMode
	Ratio              float64
	Methods            []string
	Params             map[string]string
	Strict             *bool
	TLS                *libTLS
	Colors             libColors

	ErrorHandler func(error)
	Logger       io.Writer
	Events       chan int
	Items        []libItem
	Opaque       struct{ hidden int }
	hidden       string
}

type nativeConfig struct {
	ReadTimeout time.Duration             `koanf:"read_timeout" native:"ReadTimeout"`
	Host        string                    `koanf:"host"         native:"Host,TLS.ServerName"`
	Native      config.Native[libOptions] `koanf:"native"       native:"ServerHeader"`
}

type nativeParts struct {
	Client config.Native[libOptions] `koanf:"client"`
	Worker config.Native[libTLS]     `koanf:"worker" native:"MinVersion"`
}

type partsConfig struct {
	Target string      `koanf:"target" native:"client.Host"`
	Native nativeParts `koanf:"native"`
}

const (
	nativePath = "m"

	keyBodyLimit     = "body_limit"
	keyCaseSensitive = "case_sensitive"
	keyReadTimeout   = "read_timeout"
	keyServerName    = "server_name"
	keyParams        = "params"
	keyMethods       = "methods"
	keyClient        = "client"
	keyTLS           = "tls"
	keyHost          = "host"
	keyServerHeader  = "server_header"
	keyMinVersion    = "min_version"
	keyColors        = "colors"
	keyBodyLimitTypo = "body_limt"

	valueBase = "base"
	valueBlue = "blue"
)

func nativeKoanfSection(values map[string]any) map[string]any {
	return map[string]any{nativePath: map[string]any{config.NativeKey: values}}
}

func flatKeys(fields []config.NativeField, prefix string) []string {
	var keys []string
	for _, f := range fields {
		if len(f.Fields) > 0 {
			keys = append(keys, flatKeys(f.Fields, prefix+f.Key+".")...)
			continue
		}
		keys = append(keys, prefix+f.Key)
	}
	return keys
}

func TestNative_KeysAreSnakeCasePlainDataFields(t *testing.T) {
	t.Parallel()

	type unreserved struct {
		Native config.Native[libOptions] `koanf:"native"`
	}

	specs := config.NativeSpecs(reflect.TypeFor[unreserved]())
	testza.AssertLen(t, specs, 1)
	testza.AssertEqual(t, config.NativeKey, specs[0].Key)
	testza.AssertEqual(t, reflect.TypeFor[libOptions](), specs[0].Target)

	// Embedded fields are promoted; functions, interfaces, channels, slices
	// of structs and unexported fields are not keys.
	testza.AssertEqual(t, []string{
		keyHost, "connect_timeout",
		keyReadTimeout, keyBodyLimit, keyCaseSensitive, keyServerHeader, "enable_ip_validation", "mode", "ratio",
		keyMethods, keyParams, "strict",
		"tls.server_name", "tls.min_version",
		"colors.info", "colors.warn",
	}, flatKeys(specs[0].Fields, ""))

	// The embedded struct declares the promoted field: its doc comment lives there.
	testza.AssertEqual(t, reflect.TypeFor[LibConn](), specs[0].Fields[0].Owner)
	testza.AssertEqual(t, "Host", specs[0].Fields[0].Name)
}

func TestNative_ReservedFieldsAreNotKeys(t *testing.T) {
	t.Parallel()

	keys := flatKeys(config.NativeSpecs(reflect.TypeFor[nativeConfig]())[0].Fields, "")
	for _, reserved := range []string{keyReadTimeout, keyHost, keyServerHeader, "tls.server_name"} {
		testza.AssertNotContains(t, keys, reserved)
	}
	testza.AssertContains(t, keys, "tls.min_version")

	specs := config.NativeSpecs(reflect.TypeFor[partsConfig]())
	testza.AssertLen(t, specs, 2)
	testza.AssertEqual(t, "native.client", specs[0].Key)
	testza.AssertNotContains(t, flatKeys(specs[0].Fields, ""), keyHost)
	testza.AssertEqual(t, "native.worker", specs[1].Key)
	testza.AssertEqual(t, []string{keyServerName}, flatKeys(specs[1].Fields, ""))
}

func TestNative_ApplySetsOnlyPresentFields(t *testing.T) {
	t.Parallel()

	k := strictKoanf(t, nativeKoanfSection(map[string]any{
		keyBodyLimit:      "2048", // as an environment variable delivers it
		keyCaseSensitive:  "true",
		"connect_timeout": "5s",
		"mode":            2,
		keyMethods:        []any{"GET", "HEAD"},
		keyParams:         map[string]any{"b": "config"},
		"strict":          false,
		keyTLS:            map[string]any{keyMinVersion: 772},
	}))

	var c nativeConfig
	testza.AssertNil(t, config.UnmarshalKoanf(&c, k, nativePath))

	dst := libOptions{
		BodyLimit:    1,
		ServerHeader: "kept",
		Ratio:        0.5,
		Params:       map[string]string{"a": valueBase, "b": valueBase},
		Colors:       libColors{Info: valueBlue},
		hidden:       "kept",
	}
	base := dst.Params
	c.Native.Apply(&dst)

	testza.AssertEqual(t, 2048, dst.BodyLimit)
	testza.AssertTrue(t, dst.CaseSensitive)
	testza.AssertEqual(t, 5*time.Second, dst.ConnectTimeout)
	testza.AssertEqual(t, libMode(2), dst.Mode)
	testza.AssertEqual(t, []string{"GET", "HEAD"}, dst.Methods)
	testza.AssertEqual(t, map[string]string{"a": valueBase, "b": "config"}, dst.Params)
	testza.AssertFalse(t, *dst.Strict)
	testza.AssertEqual(t, uint16(772), dst.TLS.MinVersion)

	// Fields without a key keep what the caller had, and the caller's map is not written to.
	testza.AssertEqual(t, "kept", dst.ServerHeader)
	testza.AssertEqual(t, 0.5, dst.Ratio)
	testza.AssertEqual(t, valueBlue, dst.Colors.Info)
	testza.AssertEqual(t, "kept", dst.hidden)
	testza.AssertEqual(t, "", dst.TLS.ServerName)
	testza.AssertEqual(t, valueBase, base["b"])

	// An empty block changes nothing.
	untouched := libOptions{BodyLimit: 7}
	config.Native[libOptions]{}.Apply(&untouched)
	testza.AssertEqual(t, 7, untouched.BodyLimit)
	testza.AssertNil(t, untouched.TLS)
}

func TestNative_RejectsUnknownKeysWithSuggestion(t *testing.T) {
	t.Parallel()

	k := strictKoanf(t, map[string]any{nativePath: map[string]any{
		"hots": "x",
		config.NativeKey: map[string]any{
			"case_sensitve": true,
			"error_handler": "x",
			keyTLS:          map[string]any{"server_nam": "x", "min_versio": 1},
		},
	}})

	var c nativeConfig
	err := config.UnmarshalKoanf(&c, k, nativePath)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key m.hots (did you mean "host"?)`)
	testza.AssertContains(t, err.Error(), `key m.native.case_sensitve (did you mean "case_sensitive"?)`)
	testza.AssertContains(t, err.Error(), `key m.native.tls.min_versio (did you mean "min_version"?)`)
	// A function field is no key, and a reserved one is never suggested.
	testza.AssertContains(t, err.Error(), "key m.native.error_handler")
	testza.AssertContains(t, err.Error(), "key m.native.tls.server_nam")
	testza.AssertNotContains(t, err.Error(), "m.native.tls.server_nam (did you mean")

	parts := strictKoanf(t, nativeKoanfSection(map[string]any{
		"clinet":  map[string]any{},
		keyClient: map[string]any{keyBodyLimitTypo: 1},
	}))

	var p partsConfig
	err = config.UnmarshalKoanf(&p, parts, nativePath)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key m.native.clinet (did you mean "client"?)`)
	testza.AssertContains(t, err.Error(), `key m.native.client.body_limt (did you mean "body_limit"?)`)
}

func TestNative_RejectsWrongTypeNamingTheKey(t *testing.T) {
	t.Parallel()

	for key, value := range map[string]any{
		keyBodyLimit:     "big",
		keyCaseSensitive: "maybe",
		keyReadTimeout:   "soon",
		keyMethods:       map[string]any{"a": 1},
		keyParams:        "x",
	} {
		k := strictKoanf(t, nativeKoanfSection(map[string]any{key: value}))

		var c struct {
			Native config.Native[libOptions] `koanf:"native"`
		}
		err := config.UnmarshalKoanf(&c, k, nativePath)
		testza.AssertNotNil(t, err, key)
		testza.AssertContains(t, err.Error(), "key m.native."+key+" must be of type")
	}

	k := strictKoanf(t, nativeKoanfSection(map[string]any{keyTLS: map[string]any{keyMinVersion: "new"}, keyColors: 1}))

	var c nativeConfig
	err := config.UnmarshalKoanf(&c, k, nativePath)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key m.native.tls.min_version must be of type uint16, got "new"`)
	testza.AssertContains(t, err.Error(), "key m.native.colors must hold keys of its own")

	scalar := strictKoanf(t, map[string]any{nativePath: map[string]any{config.NativeKey: "on"}})
	testza.AssertNotNil(t, config.UnmarshalKoanf(&c, scalar, nativePath))
}

func TestNative_RejectsReservedFieldNamingTheKeyToUse(t *testing.T) {
	t.Parallel()

	k := strictKoanf(t, nativeKoanfSection(map[string]any{
		keyReadTimeout:  "5s",
		keyServerHeader: "x",
		keyTLS:          map[string]any{keyServerName: "x"},
	}))

	var c nativeConfig
	err := config.UnmarshalKoanf(&c, k, nativePath)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "key m.native.read_timeout cannot be set in the native block: use m.read_timeout")
	testza.AssertContains(t, err.Error(), "key m.native.tls.server_name cannot be set in the native block: use m.host")
	testza.AssertContains(t, err.Error(), "key m.native.server_header cannot be set: the module sets that field itself")

	parts := strictKoanf(t, nativeKoanfSection(map[string]any{
		keyClient: map[string]any{keyHost: "x"},
		"worker":  map[string]any{keyMinVersion: 1},
	}))

	var p partsConfig
	err = config.UnmarshalKoanf(&p, parts, nativePath)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "key m.native.client.host cannot be set in the native block: use m.target")
	testza.AssertContains(t, err.Error(), "key m.native.worker.min_version cannot be set")
}

func TestNative_DefaultsAreOverlaidKeyByKey(t *testing.T) {
	t.Parallel()

	c := nativeConfig{Native: config.NewNative(libOptions{BodyLimit: 10, CaseSensitive: true, Colors: libColors{Info: valueBlue, Warn: "red"}})}
	testza.AssertEqual(t, map[string]any{
		keyBodyLimit: 10, keyCaseSensitive: true, keyColors: map[string]any{"info": valueBlue, "warn": "red"},
	}, c.Native.Values())

	defaults := c.Native

	k := strictKoanf(t, nativeKoanfSection(map[string]any{keyBodyLimit: 20, keyColors: map[string]any{"warn": "amber"}}))
	testza.AssertNil(t, config.UnmarshalKoanf(&c, k, nativePath))

	var dst libOptions
	c.Native.Apply(&dst)
	testza.AssertEqual(t, 20, dst.BodyLimit)
	testza.AssertTrue(t, dst.CaseSensitive)
	testza.AssertEqual(t, libColors{Info: valueBlue, Warn: "amber"}, dst.Colors)

	// Loading replaced the block; the copy taken before is unchanged.
	testza.AssertEqual(t, 10, defaults.Values()[keyBodyLimit])
}

func TestNative_LoadsThroughBase(t *testing.T) {
	t.Parallel()

	cfg := nativeConfig{Native: config.NewNative(libOptions{BodyLimit: 10})}
	base := config.NewBase(testCategory, testKind, "", &cfg)

	testza.AssertNil(t, base.LoadConfig(baseSection(t, map[string]any{config.NativeKey: map[string]any{keyCaseSensitive: true}})))

	var dst libOptions
	cfg.Native.Apply(&dst)
	testza.AssertTrue(t, dst.CaseSensitive)
	testza.AssertEqual(t, 10, dst.BodyLimit)

	// The recorded code defaults do not pick up what was loaded.
	code := base.CodeConfig()
	testza.AssertEqual(t, map[string]any{keyBodyLimit: 10}, code.Native.Values())

	err := base.LoadConfig(baseSection(t, map[string]any{config.NativeKey: map[string]any{"case_sensitiv": true}}))
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key modules.cat.kind.default.native.case_sensitiv (did you mean "case_sensitive"?)`)

	described, err := base.DescribeConfig(baseSection(t, map[string]any{config.NativeKey: map[string]any{keyBodyLimit: 30}}))
	testza.AssertNil(t, err)
	shown, ok := described.(nativeConfig)
	testza.AssertTrue(t, ok)
	testza.AssertEqual(t, 30, shown.Native.Values()[keyBodyLimit])

	// Nothing under native is applied by a reload.
	changes := base.ConfigChanges(
		baseSection(t, map[string]any{config.NativeKey: map[string]any{keyBodyLimit: 1}}),
		baseSection(t, map[string]any{config.NativeKey: map[string]any{keyBodyLimit: 2}}),
	)
	testza.AssertEqual(t, []lakta.ConfigChange{{Key: "modules.cat.kind.default.native.body_limit", Reloadable: false}}, changes)
}

func TestNative_ValidateReloadIsStrictWithoutTouchingLive(t *testing.T) {
	t.Parallel()

	section := func(values map[string]any) map[string]any { return map[string]any{config.NativeKey: values} }

	var cfg nativeConfig
	base := config.NewBase(testCategory, testKind, "", &cfg)

	testza.AssertNil(t, base.ValidateReload(baseSection(t, section(map[string]any{keyBodyLimit: 5}))))
	testza.AssertNotNil(t, base.ValidateReload(baseSection(t, section(map[string]any{keyBodyLimitTypo: 5}))))
	testza.AssertNotNil(t, base.ValidateReload(baseSection(t, section(map[string]any{keyBodyLimit: "big"}))))
	testza.AssertNotNil(t, base.ValidateReload(baseSection(t, section(map[string]any{keyReadTimeout: "5s"}))))

	testza.AssertNil(t, cfg.Native.Values())
}

func TestNative_LoadsThroughBind(t *testing.T) {
	t.Parallel()

	harness := func(values map[string]any) *testkit.Harness {
		return testkit.NewHarness(t).WithData(map[string]any{keyApp: map[string]any{config.NativeKey: values}})
	}
	bind := func(values map[string]any) error {
		return lakta.InitModule(harness(values).Ctx(), config.Bind[nativeConfig](keyApp))
	}

	h := harness(map[string]any{keyBodyLimit: 4096})
	testza.AssertNil(t, lakta.InitModule(h.Ctx(), config.Bind[nativeConfig](keyApp)))

	var dst libOptions
	config.Get[nativeConfig](h.Ctx()).Native.Apply(&dst)
	testza.AssertEqual(t, 4096, dst.BodyLimit)

	err := bind(map[string]any{keyBodyLimitTypo: 4096})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), `key app.native.body_limt (did you mean "body_limit"?)`)

	err = bind(map[string]any{keyReadTimeout: "5s"})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "use app.read_timeout")
}

func TestCheckNative(t *testing.T) {
	t.Parallel()

	testza.AssertNil(t, config.CheckNative(nativeConfig{}))
	testza.AssertNil(t, config.CheckNative(&partsConfig{}))

	// A reserved field the library no longer has.
	type stale struct {
		Port   int                       `koanf:"port"   native:"Port"`
		Native config.Native[libOptions] `koanf:"native" native:"TLS.Renamed"`
	}
	err := config.CheckNative(stale{})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "native tag names port")
	testza.AssertContains(t, err.Error(), "native tag names tls.renamed")

	// A default for a field the config sets through a key of its own.
	err = config.CheckNative(nativeConfig{Native: config.NewNative(libOptions{ReadTimeout: time.Second})})
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "native.read_timeout has a default but is reserved")

	// A block under any other key would never be loaded.
	type misplaced struct {
		Extra config.Native[libOptions] `koanf:"extra"`
	}
	testza.AssertNotNil(t, config.CheckNative(misplaced{}))

	k := strictKoanf(t, map[string]any{nativePath: map[string]any{"extra": map[string]any{keyBodyLimit: 1}}})
	testza.AssertNotNil(t, config.UnmarshalKoanf(&misplaced{}, k, nativePath))

	// The same goes for one nested in a block or a collection of the config.
	type nested struct {
		Pools map[string]nativeConfig `koanf:"pools"`
	}
	testza.AssertNotNil(t, config.CheckNative(nested{}))
	testza.AssertNotNil(t, config.UnmarshalKoanf(&nested{}, k, nativePath))

	type pointed struct {
		Native *nativeParts `koanf:"native"`
	}
	testza.AssertNotNil(t, config.CheckNative(pointed{}))
}
