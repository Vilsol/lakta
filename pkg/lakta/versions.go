package lakta

import (
	"context"
	"log/slog"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/Vilsol/slox"
)

const coreModulePath = "github.com/Vilsol/lakta"

// pseudoVersion matches the tail of a version that pins a commit rather than a release.
var pseudoVersion = regexp.MustCompile(`\d{14}-([0-9a-f]{12})$`)

// warnOnVersionSkew logs the lakta modules built into the binary at a version
// other than the core's. They are released together and only tested
// together, and an upgrade that bumped some of them can still compile.
func warnOnVersionSkew(ctx context.Context) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}

	if core, skewed := versionSkew(info.Deps); len(skewed) > 0 {
		slox.Warn(ctx, "lakta modules are at different versions; they are released together, upgrade them together",
			slog.String("core", core), slog.Any("modules", skewed))
	}
}

// versionSkew returns the core's version and every other lakta module, as
// path@version, whose version differs from it. Modules without a version to
// compare (a workspace or a replace directive, as in the framework's own
// development) are left out, and so is everything when the core is one.
func versionSkew(deps []*debug.Module) (string, []string) {
	var core string
	for _, dep := range deps {
		if dep.Path == coreModulePath && hasVersion(dep) {
			core = dep.Version
		}
	}
	if core == "" {
		return "", nil
	}

	var skewed []string
	for _, dep := range deps {
		if strings.HasPrefix(dep.Path, coreModulePath+"/") && hasVersion(dep) && revision(dep.Version) != revision(core) {
			skewed = append(skewed, dep.Path+"@"+dep.Version)
		}
	}

	return core, skewed
}

func hasVersion(dep *debug.Module) bool {
	return dep.Replace == nil && strings.HasPrefix(dep.Version, "v")
}

// revision reduces a commit pin to its commit: a module added since the last
// release has a different base version at the same commit as the others.
func revision(version string) string {
	if m := pseudoVersion.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	return version
}
