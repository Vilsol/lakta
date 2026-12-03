package lakta

import (
	"runtime/debug"
	"testing"

	"github.com/MarvinJWendt/testza"
)

func TestVersionSkew(t *testing.T) {
	t.Parallel()

	const (
		fiberPath = coreModulePath + "/pkg/http/fiber"
		grpcPath  = coreModulePath + "/pkg/grpc"
		release   = "v0.6.0"
		previous  = "v0.5.1"
	)

	tests := map[string]struct {
		deps []*debug.Module
		want []string
	}{
		"all at the core's release": {
			deps: []*debug.Module{{Path: coreModulePath, Version: release}, {Path: fiberPath, Version: release}},
		},
		"one module left behind": {
			deps: []*debug.Module{
				{Path: coreModulePath, Version: release},
				{Path: fiberPath, Version: previous},
				{Path: grpcPath, Version: release},
				{Path: "github.com/Vilsol/slox", Version: "v0.3.0"},
			},
			want: []string{fiberPath + "@" + previous},
		},
		"commit pins of one commit, one module newer than the last tag": {
			deps: []*debug.Module{
				{Path: coreModulePath, Version: "v0.6.1-0.20261203101500-b5e6a46f00aa"},
				{Path: fiberPath, Version: "v0.0.0-20261203101500-b5e6a46f00aa"},
			},
		},
		"commit pins of different commits": {
			deps: []*debug.Module{
				{Path: coreModulePath, Version: "v0.6.1-0.20261203101500-b5e6a46f00aa"},
				{Path: fiberPath, Version: "v0.6.1-0.20261101090000-0e3c1cc00000"},
			},
			want: []string{fiberPath + "@v0.6.1-0.20261101090000-0e3c1cc00000"},
		},
		"a replaced or workspace module is not compared": {
			deps: []*debug.Module{
				{Path: coreModulePath, Version: release},
				{Path: fiberPath, Version: previous, Replace: &debug.Module{Path: "../fiber"}},
				{Path: grpcPath, Version: "(devel)"},
			},
		},
		"nothing to compare against when the core is replaced": {
			deps: []*debug.Module{
				{Path: coreModulePath, Version: release, Replace: &debug.Module{Path: "../.."}},
				{Path: fiberPath, Version: previous},
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, skewed := versionSkew(tt.deps)
			testza.AssertEqual(t, tt.want, skewed)
		})
	}
}
