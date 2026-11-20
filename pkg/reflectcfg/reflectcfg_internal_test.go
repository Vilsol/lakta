package reflectcfg

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
)

func TestInferCategoryAndType(t *testing.T) {
	t.Parallel()

	cat, typ := inferCategoryAndType("github.com/Vilsol/lakta/pkg/grpc/server")
	testza.AssertEqual(t, "grpc", cat)
	testza.AssertEqual(t, "server", typ)

	cat, typ = inferCategoryAndType("github.com/Vilsol/lakta/pkg/db/drivers/pgx")
	testza.AssertEqual(t, "db", cat)
	testza.AssertEqual(t, "pgx", typ)

	// single segment under pkg: category == type
	cat, typ = inferCategoryAndType("github.com/Vilsol/lakta/pkg/otel")
	testza.AssertEqual(t, "otel", cat)
	testza.AssertEqual(t, "otel", typ)

	// no /pkg/ segment: returns path for both
	cat, typ = inferCategoryAndType("example.com/standalone")
	testza.AssertEqual(t, "example.com/standalone", cat)
	testza.AssertEqual(t, "example.com/standalone", typ)
}

func TestConfigPath(t *testing.T) {
	t.Parallel()

	const pkgServer = "github.com/Vilsol/lakta/pkg/grpc/server"

	// a module path keeps its category and type; the instance becomes <name>
	cat, typ, path := reflector{}.configPath("modules.custom.widget.default", "example.com/svc/internal/widget")
	testza.AssertEqual(t, "custom", cat)
	testza.AssertEqual(t, "widget", typ)
	testza.AssertEqual(t, "modules.custom.widget.<name>", path)

	// describe mode keeps the instance it was given
	_, _, path = reflector{concrete: true}.configPath("modules.custom.widget.default", "")
	testza.AssertEqual(t, "modules.custom.widget.default", path)

	// any other path is a bound one and is documented as given
	cat, typ, path = reflector{}.configPath(fixtureBoundPath, pkgServer)
	testza.AssertEqual(t, "", cat)
	testza.AssertEqual(t, "", typ)
	testza.AssertEqual(t, fixtureBoundPath, path)

	// an empty path falls back to package-path inference
	cat, typ, path = reflector{}.configPath("", pkgServer)
	testza.AssertEqual(t, "grpc", cat)
	testza.AssertEqual(t, "server", typ)
	testza.AssertEqual(t, "modules.grpc.server.<name>", path)
}

func TestPackageDirs(t *testing.T) {
	t.Parallel()

	// own package resolves to the current directory; unknown packages are
	// skipped (-e) instead of failing the batch.
	dirs, err := packageDirs([]string{"github.com/Vilsol/lakta/pkg/reflectcfg", "example.com/does/not/exist"})
	testza.AssertNoError(t, err)

	wd, err := os.Getwd()
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, wd, dirs["github.com/Vilsol/lakta/pkg/reflectcfg"])

	_, ok := dirs["example.com/does/not/exist"]
	testza.AssertFalse(t, ok)
}

func TestEnvVarName(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "LAKTA_MODULES__GRPC__SERVER__<NAME>__PORT", envVarName("modules.grpc.server.<name>.port"))
	// a bound path has no modules prefix or instance; snake_case keys keep single underscores
	testza.AssertEqual(t, "LAKTA_APP__MAX_ITEMS", envVarName("app.max_items"))
	// an empty path marks a key no env var can reach
	testza.AssertEqual(t, "", envVarName(""))
}

func TestPkgAlias(t *testing.T) {
	t.Parallel()

	// version suffix is skipped in favor of the real package name
	testza.AssertEqual(t, "fiber", pkgAlias("github.com/gofiber/fiber/v3"))
	testza.AssertEqual(t, "koanf", pkgAlias("github.com/knadh/koanf/v2"))
	// hyphenated names keep only the part before the hyphen
	testza.AssertEqual(t, "health", pkgAlias("github.com/hellofresh/health-go/v5"))
	// plain name passes through
	testza.AssertEqual(t, "slog", pkgAlias("log/slog"))
}

func TestIsBuiltin(t *testing.T) {
	t.Parallel()

	testza.AssertTrue(t, isBuiltin("string"))
	testza.AssertTrue(t, isBuiltin("int"))
	testza.AssertTrue(t, isBuiltin("error"))
	testza.AssertTrue(t, isBuiltin("uintptr"))
	testza.AssertFalse(t, isBuiltin("Config"))
	testza.AssertFalse(t, isBuiltin("Duration"))
}

func TestFormatType(t *testing.T) {
	t.Parallel()

	testza.AssertEqual(t, "string", formatType(reflect.TypeFor[string]()))
	testza.AssertEqual(t, "int", formatType(reflect.TypeFor[int]()))
	testza.AssertEqual(t, "[]string", formatType(reflect.TypeFor[[]string]()))
	testza.AssertEqual(t, "*int", formatType(reflect.TypeFor[*int]()))
	testza.AssertEqual(t, "map[string]int", formatType(reflect.TypeFor[map[string]int]()))
	// empty interface renders as any
	testza.AssertEqual(t, "any", formatType(reflect.TypeFor[any]()))
	// unnamed composite types render their Go syntax instead of an empty name
	testza.AssertEqual(t, "func(string) error", formatType(reflect.TypeFor[func(string) error]()))
	testza.AssertEqual(t, "[]func()", formatType(reflect.TypeFor[[]func()]()))
}

func TestDefaultValue(t *testing.T) {
	t.Parallel()

	// scalar zero values are real defaults and render
	testza.AssertEqual(t, "0", defaultValue(reflect.ValueOf(0)))
	testza.AssertEqual(t, "false", defaultValue(reflect.ValueOf(false)))
	testza.AssertEqual(t, "0s", defaultValue(reflect.ValueOf(time.Duration(0))))
	testza.AssertEqual(t, "0", defaultValue(reflect.ValueOf(0.0)))
	// an empty string and nil or empty pointers, maps and slices have no default
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf("")))
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf((*int)(nil))))
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf([]string(nil))))
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf([]string{})))
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf(map[string]int(nil))))
	// a set pointer renders what it points to
	testza.AssertEqual(t, "0", defaultValue(reflect.ValueOf(new(int))))
	// non-zero values render via %v
	testza.AssertEqual(t, "50051", defaultValue(reflect.ValueOf(50051)))
	testza.AssertEqual(t, "0.0.0.0", defaultValue(reflect.ValueOf("0.0.0.0")))
	testza.AssertEqual(t, "true", defaultValue(reflect.ValueOf(true)))
	testza.AssertEqual(t, "5s", defaultValue(reflect.ValueOf(5*time.Second)))

	// slices/maps of plain scalars render as JSON, not Go syntax ([a b])
	testza.AssertEqual(t, `["a","b"]`, defaultValue(reflect.ValueOf([]string{"a", "b"})))
	testza.AssertEqual(t, `{"a":1,"b":2}`, defaultValue(reflect.ValueOf(map[string]int{"b": 2, "a": 1})))
	// named element types (time.Duration would render as nanoseconds) and
	// struct elements are omitted rather than rendered unfaithfully
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf([]time.Duration{time.Second})))
	testza.AssertEqual(t, "", defaultValue(reflect.ValueOf([]struct{ X int }{{1}})))
}

func TestCleanComment(t *testing.T) {
	t.Parallel()

	// the leading name of what is documented is dropped, the rest capitalized
	testza.AssertEqual(t, "Sets the port number", cleanComment("WithPort sets the port number.", "WithPort"))
	testza.AssertEqual(t, "Holds the settings", cleanComment("Config holds the settings.", "Config"))
	testza.AssertEqual(t, "Closes a connection that sat idle", cleanComment("MaxConnectionIdle closes a connection that sat idle.", "MaxConnectionIdle"))
	testza.AssertEqual(t, "The JWKS endpoint", cleanComment("JWKSURL is the JWKS endpoint.", "JWKSURL"))
	testza.AssertEqual(t, "Extra headers sent with each export", cleanComment("Headers are extra headers sent with each export.", "Headers"))
	// only the documented name is a subject: another leading word stays
	testza.AssertEqual(t, "MaxIdle closes idle connections", cleanComment("MaxIdle closes idle connections.", "MaxConnectionIdle"))
	testza.AssertEqual(t, "Hostname, when set, wins", cleanComment("Hostname, when set, wins.", "Host"))
	// a name heading a noun phrase is kept: dropping it would leave a fragment
	testza.AssertEqual(t, "Host to bind", cleanComment("Host to bind.", "Host"))
	testza.AssertEqual(t, "BaseURL of the downstream service", cleanComment("BaseURL of the downstream service", "BaseURL"))
	// the first paragraph is kept whole, joined onto one line
	testza.AssertEqual(t, "First line second line", cleanComment("first line\nsecond line", "X"))
	// later paragraphs are dropped
	testza.AssertEqual(t, "First paragraph", cleanComment("first paragraph\n\nsecond paragraph", "X"))
	// a comment that opens with a plain word starts with a capital
	testza.AssertEqual(t, "Host to bind", cleanComment("host to bind", "X"))
	testza.AssertEqual(t, "Per-job override", cleanComment("per-job override", "X"))
	testza.AssertEqual(t, "Note: unused", cleanComment("note: unused", "X"))
	// an opening identifier, acronym or number is left as written
	testza.AssertEqual(t, "gRPC keepalive period", cleanComment("gRPC keepalive period.", "X"))
	testza.AssertEqual(t, "max_conns of the pool", cleanComment("max_conns of the pool", "X"))
	testza.AssertEqual(t, "TTL bounds entry lifetime", cleanComment("TTL bounds entry lifetime.", "X"))
	testza.AssertEqual(t, "0 = none", cleanComment("0 = none", "X"))
	testza.AssertEqual(t, "", cleanComment("", "X"))
}

func TestAddStructs(t *testing.T) {
	t.Parallel()

	src := `package p
// Config holds the module settings.
type Config struct {
	// Host is the bind address.
	Host string ` + "`koanf:\"host\"`" + `
	Port int ` + "`koanf:\"port\"`" + ` // Port is the listen port.
	unexported string
}
// Limits caps what one caller may use.
type Limits struct {
	// MaxItems caps the page size.
	MaxItems int
}`

	docs := Descriptions{}
	for _, decl := range parseDecls(t, src) {
		if gd, ok := decl.(*ast.GenDecl); ok {
			docs.addStructs("example.com/p", gd)
		}
	}

	// the leading type name is stripped whatever the struct is called
	testza.AssertEqual(t, "Holds the module settings", docs["example.com/p.Config"])
	testza.AssertEqual(t, "Caps what one caller may use", docs["example.com/p.Limits"])
	// so is the leading field name
	testza.AssertEqual(t, "The bind address", docs["example.com/p.Config.Host"])
	// inline comment fallback
	testza.AssertEqual(t, "The listen port", docs["example.com/p.Config.Port"])
	// fields of a struct not named Config are documented too
	testza.AssertEqual(t, "Caps the page size", docs["example.com/p.Limits.MaxItems"])
	// unexported fields are not recorded
	_, ok := docs["example.com/p.Config.unexported"]
	testza.AssertFalse(t, ok)
}

func TestAddOption(t *testing.T) {
	t.Parallel()

	src := `package p
// WithPort sets the listen port.
func WithPort(p int) Option { return nil }
func WithRange(from, to int, labels ...string) Option { return nil }
func WithProvider(fn func(ctx context.Context) (*tls.Config, error)) Option { return nil }
func WithCache(name string, spec Spec, extra ...*Spec) Option { return nil }
func WithClient[T any](ctor func(grpc.ClientConnInterface) T, hooks map[string][]Hook) Option { return nil }
func (m *Module) WithMethod(p int) {}`

	options := map[string]optionFunc{}
	for _, decl := range parseDecls(t, src) {
		if fd, ok := decl.(*ast.FuncDecl); ok {
			addOption(options, "p", fd)
		}
	}

	testza.AssertEqual(t, optionFunc{doc: "Sets the listen port", params: goTypeInt}, options["WithPort"])
	// undocumented options are still known to exist, with one type per parameter
	testza.AssertEqual(t, optionFunc{params: "int, int, ...string"}, options["WithRange"]) //nolint:dupword // grouped parameters expand to one type each
	testza.AssertEqual(t, "func(ctx context.Context) (*tls.Config, error)", options["WithProvider"].params)
	// the package's own types are qualified as a caller writes them
	testza.AssertEqual(t, "string, p.Spec, ...*p.Spec", options["WithCache"].params)
	// type parameters and imported types are left as they are
	testza.AssertEqual(t, "func(grpc.ClientConnInterface) T, map[string][]p.Hook", options["WithClient"].params)
	// methods are not options
	_, ok := options["WithMethod"]
	testza.AssertFalse(t, ok)
}

func parseDecls(t *testing.T, src string) []ast.Decl {
	t.Helper()

	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, parser.ParseComments)
	testza.AssertNoError(t, err)

	return f.Decls
}
