package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MarvinJWendt/testza"
)

const (
	dirPerm  = 0o750
	filePerm = 0o600

	apiFile    = "a/a.go"
	hiddenFile = "a/internal/hidden/hidden.go"
	mainSource = "package main\n\nfunc main() {}\n"

	releasedAPI = `package a

func Removed() {}

func Changed(n int) int { return n }

func Kept() {}

type Doer interface{ Do() }

type Runner interface {
	Doer
	Run()
}

type Worker struct{}

func (Worker) Do() {}

func (Worker) Run() {}
`

	currentAPI = `package a

func Changed(n string) int { return len(n) }

func Kept() {}

func Added() {}

type Doer interface {
	Do()
	Undo()
}

type Runner interface {
	Doer
	Run()
}

type Worker struct{}

func (Worker) Do() {}

func (Worker) Run() {}
`
)

// repo is a throwaway git repository holding a Go workspace.
type repo struct {
	t   *testing.T
	dir string
}

func (r repo) write(name, content string) {
	r.t.Helper()

	file := filepath.Join(r.dir, filepath.FromSlash(name))
	testza.AssertNoError(r.t, os.MkdirAll(filepath.Dir(file), dirPerm))
	testza.AssertNoError(r.t, os.WriteFile(file, []byte(content), filePerm))
}

func (r repo) remove(name string) {
	r.t.Helper()

	testza.AssertNoError(r.t, os.RemoveAll(filepath.Join(r.dir, filepath.FromSlash(name))))
}

func (r repo) git(args ...string) string {
	r.t.Helper()

	cmd := exec.CommandContext(r.t.Context(), "git", append([]string{"-C", r.dir}, args...)...) //nolint:gosec // fixed binary, fixture arguments
	// The developer's own git configuration (signing, hooks, templates) must not reach the fixture.
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.test",
	)

	out, err := cmd.CombinedOutput()
	testza.AssertNoError(r.t, err, string(out))

	return string(out)
}

func (r repo) module(name string) {
	r.t.Helper()

	r.write(name+"/go.mod", "module example.test/"+name+"\n\ngo 1.24\n")
}

// worktrees counts the checkouts of the repository, the main one included.
func (r repo) worktrees() int {
	r.t.Helper()

	return strings.Count(r.git(worktree, "list", "--porcelain"), worktree+" ")
}

func (r repo) commit(message string) {
	r.t.Helper()

	r.git("add", "--all")
	r.git("commit", "--quiet", "--message", message)
}

// releasedRepo has module a released twice, v0.9.0 then v0.10.0, and a tools module.
func releasedRepo(t *testing.T) repo {
	t.Helper()

	r := repo{t: t, dir: t.TempDir()}
	r.git("init", "--quiet")

	r.write("go.work", "go 1.24\n\nuse (\n\t./a\n\t./cmd\n)\n")
	r.module("a")
	r.write(apiFile, releasedAPI+"\nfunc Ancient() {}\n")
	r.write("a/gone/gone.go", "package gone\n\nfunc F() {}\n")
	r.write(hiddenFile, "package hidden\n\nfunc Hidden() {}\n")
	r.write("a/tool/main.go", mainSource)
	r.module("cmd")
	r.write("cmd/tool/main.go", mainSource)
	r.commit("first release")
	r.git("tag", "a/v0.9.0")

	// A string comparison would rank v0.9.0 above v0.10.0 and report Ancient as removed.
	r.write(apiFile, releasedAPI)
	r.commit("second release")
	r.git("tag", "a/v0.10.0")

	return r
}

func TestGenerate(t *testing.T) {
	t.Parallel()

	r := releasedRepo(t)

	// Left uncommitted: the report describes the working tree.
	r.write("go.work", "go 1.24\n\nuse (\n\t./a\n\t./b\n\t./cmd\n)\n")
	r.write(apiFile, currentAPI)
	r.write("a/fresh/fresh.go", "package fresh\n\nfunc F() {}\n")
	r.write(hiddenFile, "package hidden\n")
	r.remove("a/gone")
	r.remove("a/tool")
	r.module("b")
	r.write("b/b.go", "package b\n\nfunc F() {}\n")

	sections, err := generate(t.Context(), r.dir)
	testza.AssertNoError(t, err)

	want := header + `
a  (since v0.10.0)
  - Changed: changed from
      func(int) int
    to
      func(string) int
  - Doer.Undo: added
  - Removed: removed
  - Worker: no longer implements Doer
  - Worker: no longer implements Runner

a/gone  (since v0.10.0)
  - package removed

b  (new module)
`
	testza.AssertEqual(t, want, render(sections))

	again, err := generate(t.Context(), r.dir)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, render(sections), render(again))

	testza.AssertEqual(t, 1, r.worktrees(), "the temporary worktree is removed")
}

func TestGenerate_UnchangedListsNothing(t *testing.T) {
	t.Parallel()

	sections, err := generate(t.Context(), releasedRepo(t).dir)
	testza.AssertNoError(t, err)
	testza.AssertEqual(t, header, render(sections))
}

func TestGenerate_BrokenModuleFails(t *testing.T) {
	t.Parallel()

	r := releasedRepo(t)
	r.write(apiFile, "package a\n\nfunc Broken() { undefined() }\n")

	_, err := generate(t.Context(), r.dir)
	testza.AssertNotNil(t, err)
	testza.AssertContains(t, err.Error(), "working tree")
	testza.AssertContains(t, err.Error(), "module a")
	testza.AssertEqual(t, 1, r.worktrees())
}

func TestShorten(t *testing.T) {
	t.Parallel()

	names := map[string]string{
		"context":                   "context",
		"connectrpc.com/connect":    "connect",
		"example.test/http/connect": "connect",
		"example.test/health-go/v5": "health",
	}

	testza.AssertEqual(t,
		"New: changed from func(context.Context) *health.Health to func(...health.Option)",
		shorten("New: changed from func(context.Context) *example.test/health-go/v5.Health to func(...example.test/health-go/v5.Option)", names),
	)

	// Shortened, both sides would read connect.Option.
	ambiguous := "New: changed from func() connectrpc.com/connect.Option to func() example.test/http/connect.Option"
	testza.AssertEqual(t, ambiguous, shorten(ambiguous, names))
}
