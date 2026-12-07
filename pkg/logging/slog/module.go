package slog

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/Vilsol/lakta/pkg/config"
	"github.com/Vilsol/lakta/pkg/lakta"
	"github.com/Vilsol/slox"
	"github.com/knadh/koanf/v2"
	"github.com/samber/oops"
	"go.opentelemetry.io/contrib/bridges/otelslog"
)

// Module configures and provides a slog.Logger with stack rewriting and per-package level filtering.
type Module struct {
	config.Base[Config]

	logger       *slog.Logger
	runtimeFrame runtime.Frame
	config       Config
	filter       *levelFilter

	// levelMu guards config mutation shared by SetLevel (LevelController) and
	// OnReload, which can run concurrently.
	levelMu sync.Mutex
}

const skippedFrames = 2

// NewModule creates a new slog module, capturing the caller's runtime frame.
func NewModule(options ...Option) *Module {
	// Resolve caller
	var pcs [32]uintptr
	runtime.Callers(skippedFrames, pcs[:])
	fs := runtime.CallersFrames(pcs[:])
	f, _ := fs.Next()

	// Bubble up to main
	for f.Function != "main.main" {
		next, more := fs.Next()
		if !more {
			break
		}
		f = next
	}

	m := &Module{runtimeFrame: f, config: NewConfig(options...)}
	m.Base = config.NewBase(config.CategoryLogging, "slog", m.config.Name, &m.config)

	return m
}

// Init creates the slog.Logger with stack rewriting and level filtering. The
// handler is optional in the signature because only an empty Format needs one.
//
//nolint:ireturn // LevelController is the type dependents ask for
func (m *Module) Init(ctx context.Context, provided lakta.Optional[slog.Handler]) (*slog.Logger, LevelController, error) {
	if err := m.claimGlobal(ctx); err != nil {
		return nil, nil, err
	}

	if err := m.config.ParseLevel(); err != nil {
		return nil, nil, err
	}
	if err := m.config.ParseLevels(); err != nil {
		return nil, nil, err
	}

	m.validateLevelPrefixes(ctx)

	handler, err := m.config.builtinHandler()
	if err != nil {
		return nil, nil, oops.Wrapf(err, "failed to build log handler")
	}
	if handler == nil {
		var ok bool
		if handler, ok = provided.Get(); !ok {
			return nil, nil, oops.Errorf(
				"no log format set and no slog.Handler provided: set format to %q or %q, or add a handler module such as logging/tint",
				FormatJSON, FormatText,
			)
		}
	}

	// Two destinations: the handler's output, with the trace and span IDs as
	// keys of the line, and the OTLP log pipeline, which takes them from the
	// context itself.
	fanout := slog.NewMultiHandler(
		traceHandler{next: handler, events: m.config.SpanEvents},
		otelslog.NewHandler(m.config.Name),
	)

	m.filter = newLevelFilter(fanout, m.config.levelParsed, m.config.levelsParsed)

	m.logger = slog.New(
		newStackRewriter(ctx, m.filter, m.runtimeFrame),
	)

	if m.config.Global {
		slog.SetDefault(m.logger)
	}

	return m.logger, m, nil
}

// globalClaim is registered in DI by the instance that owns the process-wide
// slog default. It stays undeclared and unexported: nothing may depend on it,
// it only lets a second claimant find the first.
type globalClaim struct{}

// claimGlobal fails when another instance already owns the slog default, which
// the later Init would otherwise silently replace.
func (m *Module) claimGlobal(ctx context.Context) error {
	if !m.config.Global || !lakta.HasInjector(ctx) {
		return nil
	}

	claims, err := lakta.Invoke[lakta.Instances[globalClaim]](ctx)
	if err != nil {
		return oops.Wrapf(err, "failed to look up the owner of the slog default")
	}

	if owners := claims.Names(); len(owners) > 0 {
		return oops.
			With("instance", m.Name()).
			With("claimed_by", owners[0]).
			Errorf(
				"slog instances %q and %q both claim the process-wide slog default: set `global: false` on one of them",
				owners[0], m.Name(),
			)
	}

	lakta.ProvideValue(ctx, globalClaim{})

	return nil
}

func (m *Module) OnReload(k *koanf.Koanf) {
	cfg := m.CodeConfig()
	path := m.ConfigPath()
	if k.Exists(path) {
		if err := config.UnmarshalKoanf(&cfg, k, path); err != nil {
			slog.Error("failed to reload logging config", slog.Any("error", err))
			return
		}
	}

	// A reload that names an unknown level keeps the levels in force.
	if err := errors.Join(cfg.ParseLevel(), cfg.ParseLevels()); err != nil {
		slog.Error("failed to reload logging config", slog.Any("error", err))
		return
	}

	m.levelMu.Lock()
	m.config = cfg
	m.filter.Update(cfg.levelParsed, cfg.levelsParsed)
	m.levelMu.Unlock()

	slog.Info("logging levels reloaded")
}

// validateLevelPrefixes warns if configured package prefixes don't match any known module.
func (m *Module) validateLevelPrefixes(ctx context.Context) {
	if len(m.config.Levels) == 0 {
		return
	}

	buildInfo, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}

	modulePaths := make([]string, 0, len(buildInfo.Deps)+1)
	if buildInfo.Main.Path != "" {
		modulePaths = append(modulePaths, buildInfo.Main.Path)
	}
	for _, dep := range buildInfo.Deps {
		modulePaths = append(modulePaths, dep.Path)
	}

	for prefix := range m.config.Levels {
		if !prefixMatchesAnyModule(prefix, modulePaths) {
			slox.Warn(ctx, "configured log level prefix does not match any known module",
				slog.String("prefix", prefix),
			)
		}
	}
}

// prefixMatchesAnyModule returns true if the prefix is a prefix of any module path,
// or if any module path is a prefix of the configured prefix (the prefix is a sub-package).
func prefixMatchesAnyModule(prefix string, modulePaths []string) bool {
	for _, mod := range modulePaths {
		if strings.HasPrefix(prefix, mod) || strings.HasPrefix(mod, prefix) {
			return true
		}
	}
	return false
}

// Shutdown is a no-op for this module.
func (m *Module) Shutdown(_ context.Context) error {
	return nil
}
