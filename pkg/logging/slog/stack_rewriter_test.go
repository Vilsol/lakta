package slog

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
	"time"

	"github.com/MarvinJWendt/testza"
)

const (
	exampleModule  = "github.com/example/app"
	exampleVersion = "v1.0.0"

	exampleRuntimeModule = exampleModule + "@" + exampleVersion
)

// zeroFrame returns an empty frame used when no specific caller is needed.
func zeroFrame() runtime.Frame { return runtime.Frame{} }

func TestStackRewriter_Enabled(t *testing.T) {
	t.Parallel()

	upstream := &recordingHandler{}
	r := newStackRewriter(context.Background(), upstream, zeroFrame())

	testza.AssertTrue(t, r.Enabled(context.Background(), slog.LevelDebug))
	testza.AssertTrue(t, r.Enabled(context.Background(), slog.LevelError))
}

func TestStackRewriter_Handle_PassesRecordToUpstream(t *testing.T) {
	t.Parallel()

	upstream := &recordingHandler{}
	r := newStackRewriter(context.Background(), upstream, zeroFrame())

	var pcs [1]uintptr
	runtime.Callers(1, pcs[:])
	rec := slog.NewRecord(time.Now(), slog.LevelInfo, "hello from test", pcs[0])

	testza.AssertNil(t, r.Handle(context.Background(), rec))
	testza.AssertEqual(t, 1, len(upstream.records))
	testza.AssertEqual(t, "hello from test", upstream.records[0].Message)
}

func TestStackRewriter_WithAttrs_ReturnsStackRewriter(t *testing.T) {
	t.Parallel()

	upstream := &recordingHandler{}
	r := newStackRewriter(context.Background(), upstream, zeroFrame())

	h := r.WithAttrs([]slog.Attr{slog.String("k", "v")})
	_, ok := h.(stackRewriter)
	testza.AssertTrue(t, ok)
}

func TestStackRewriter_WithGroup_ReturnsStackRewriter(t *testing.T) {
	t.Parallel()

	upstream := &recordingHandler{}
	r := newStackRewriter(context.Background(), upstream, zeroFrame())

	h := r.WithGroup("grp")
	_, ok := h.(stackRewriter)
	testza.AssertTrue(t, ok)
}

func TestStackRewriter_WithAttrs_PreservesModuleFields(t *testing.T) {
	t.Parallel()

	r := stackRewriter{
		upstream:          &recordingHandler{},
		runtimeModule:     exampleRuntimeModule,
		allModules:        map[string]string{exampleModule: exampleVersion},
		mainModulePath:    exampleModule,
		mainModuleVersion: exampleVersion,
	}

	derived, ok := r.WithAttrs([]slog.Attr{slog.String("k", "v")}).(stackRewriter)
	testza.AssertTrue(t, ok)

	testza.AssertEqual(t, r.runtimeModule, derived.runtimeModule)
	testza.AssertEqual(t, r.mainModulePath, derived.mainModulePath)
	testza.AssertEqual(t, r.mainModuleVersion, derived.mainModuleVersion)
	testza.AssertEqual(t, r.allModules, derived.allModules)
}

func TestStackRewriter_WithGroup_PreservesModuleFields(t *testing.T) {
	t.Parallel()

	r := stackRewriter{
		upstream:          &recordingHandler{},
		runtimeModule:     exampleRuntimeModule,
		allModules:        map[string]string{exampleModule: exampleVersion},
		mainModulePath:    exampleModule,
		mainModuleVersion: exampleVersion,
	}

	derived, ok := r.WithGroup("grp").(stackRewriter)
	testza.AssertTrue(t, ok)

	testza.AssertEqual(t, r.runtimeModule, derived.runtimeModule)
	testza.AssertEqual(t, r.mainModulePath, derived.mainModulePath)
	testza.AssertEqual(t, r.mainModuleVersion, derived.mainModuleVersion)
	testza.AssertEqual(t, r.allModules, derived.allModules)
}

func TestDetermineModule_Std_Runtime(t *testing.T) {
	t.Parallel()

	result := determineModule("/usr/local/go/src/runtime/panic.go", "runtime.panic", "", "", nil)
	testza.AssertEqual(t, "std", result)
}

func TestDetermineModule_Std_GoSrc(t *testing.T) {
	t.Parallel()

	result := determineModule("/home/user/go/src/fmt/print.go", "fmt.Println", "", "", nil)
	testza.AssertEqual(t, "std", result)
}

func TestDetermineModule_PkgMod(t *testing.T) {
	t.Parallel()

	result := determineModule(
		"/home/user/go/pkg/mod/github.com/samber/do/v2@v2.0.0/injector.go",
		"github.com/samber/do/v2.(*Injector).Invoke",
		"", "", nil,
	)
	testza.AssertEqual(t, "github.com/samber/do/v2@v2.0.0", result)
}

func TestDetermineModule_MainPackage(t *testing.T) {
	t.Parallel()

	modules := map[string]string{exampleModule: exampleVersion}
	result := determineModule("/app/main.go", "main.main", exampleModule, exampleVersion, modules)
	testza.AssertEqual(t, exampleRuntimeModule, result)
}

func TestDetermineModule_KnownModule(t *testing.T) {
	t.Parallel()

	modules := map[string]string{
		exampleModule:                exampleVersion,
		"github.com/example/app/pkg": exampleVersion,
	}
	result := determineModule(
		"/workspace/pkg/handler.go",
		"github.com/example/app/pkg.(*Handler).Handle",
		exampleModule, exampleVersion, modules,
	)
	testza.AssertEqual(t, "github.com/example/app/pkg@v1.0.0", result)
}

func TestDetermineModule_Unknown_NoMatch(t *testing.T) {
	t.Parallel()

	result := determineModule("/tmp/foo.go", "some.Func", "", "", map[string]string{})
	testza.AssertEqual(t, unknownModule, result)
}

func TestDetermineModule_Unknown_NoLastDot(t *testing.T) {
	t.Parallel()

	result := determineModule("/tmp/foo.go", "nodotfuncname", "", "", map[string]string{})
	testza.AssertEqual(t, unknownModule, result)
}

func TestExtractModuleFromPkgMod_Valid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path string
		want string
	}{
		{
			"/home/user/go/pkg/mod/github.com/samber/do/v2@v2.0.0/file.go",
			"github.com/samber/do/v2@v2.0.0",
		},
		{
			"/root/go/pkg/mod/github.com/foo/bar@v1.2.3/pkg/x.go",
			"github.com/foo/bar@v1.2.3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			testza.AssertEqual(t, tc.want, extractModuleFromPkgMod(tc.path))
		})
	}
}

func TestExtractModuleFromPkgMod_NoAtSign(t *testing.T) {
	t.Parallel()

	result := extractModuleFromPkgMod("/home/user/go/pkg/mod/github.com/foo/bar/pkg/x.go")
	testza.AssertEqual(t, unknownModule, result)
}

func TestExtractModuleFromPkgMod_InsufficientParts(t *testing.T) {
	t.Parallel()

	result := extractModuleFromPkgMod("/no/pkg/mod/separator/here.go")
	testza.AssertEqual(t, unknownModule, result)
}

// logThroughWrapper stands in for slox.Info: small enough to be inlined, so the
// PC its record carries is an inline mark in the caller, not a call instruction.
func logThroughWrapper(h slog.Handler) {
	emitFromWrapper(h)
}

//go:noinline
func emitFromWrapper(h slog.Handler) {
	const skipToWrapperCaller = 3 // runtime.Callers, emitFromWrapper, logThroughWrapper

	var pcs [1]uintptr
	runtime.Callers(skipToWrapperCaller, pcs[:])
	_ = h.Handle(context.Background(), slog.NewRecord(time.Now(), slog.LevelInfo, "from a wrapper", pcs[0]))
}

func TestStackRewriter_Handle_KeepsCallSiteWithoutRuntimeModuleFrame(t *testing.T) {
	t.Parallel()

	upstream := &recordingHandler{}
	r := stackRewriter{
		upstream:          upstream,
		runtimeModule:     exampleRuntimeModule,
		allModules:        map[string]string{exampleModule: exampleVersion},
		mainModulePath:    exampleModule,
		mainModuleVersion: exampleVersion,
	}

	_, _, line, _ := runtime.Caller(0)
	logThroughWrapper(r) // must stay on the line after runtime.Caller

	testza.AssertEqual(t, 1, len(upstream.records))

	// Resolved the way a handler with AddSource does it.
	frame, _ := runtime.CallersFrames([]uintptr{upstream.records[0].PC}).Next()
	testza.AssertEqual(t, line+1, frame.Line)
	testza.AssertContains(t, frame.Function, "TestStackRewriter_Handle_KeepsCallSiteWithoutRuntimeModuleFrame")
}
