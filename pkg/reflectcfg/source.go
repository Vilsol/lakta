package reflectcfg

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"

	"github.com/Vilsol/lakta/pkg/config"
)

// Descriptions holds the doc comments of config structs, keyed
// "<import path>.<Type>" for a struct and "<import path>.<Type>.<Field>" for
// one of its fields.
type Descriptions map[string]string

// SourceDescriptions reads the doc comments of the given config values'
// struct types, and of every config struct nested in them, from their Go
// source. The source is located with `go list`, so this needs the Go
// toolchain and the source tree: call it from a generator or a test and hand
// the result to DescribeWith, not from a deployed service.
func SourceDescriptions(configs ...any) Descriptions {
	return readSource(configs).docs
}

func (d Descriptions) typeDoc(t reflect.Type) string {
	return d[typeKey(t)]
}

func (d Descriptions) fieldDoc(t reflect.Type, field string) string {
	return d[typeKey(t)+"."+field]
}

// typeKey drops the type arguments of a generic type: its source declares
// one name for every instantiation.
func typeKey(t reflect.Type) string {
	name, _, _ := strings.Cut(t.Name(), "[")
	return t.PkgPath() + "." + name
}

// optionFunc is a package-level function as declared in source.
type optionFunc struct {
	doc string
	// params lists the parameter types, e.g. "*grpc.ServiceDesc, any".
	params string
}

type source struct {
	docs    Descriptions
	options map[string]map[string]optionFunc
}

// readSource parses the Go source of every package the configs' structs come
// from. A package whose source cannot be found is simply left out.
func readSource(configs []any) source {
	src := source{docs: Descriptions{}, options: map[string]map[string]optionFunc{}}

	var pkgPaths []string
	seen := map[reflect.Type]bool{}
	for _, cfg := range configs {
		if t, _ := configValue(cfg); t != nil {
			pkgPaths = configPackages(t, pkgPaths, seen)

			for _, spec := range config.NativeSpecs(t) {
				pkgPaths = nativePackages(spec.Fields, pkgPaths)
			}
		}
	}

	dirs, err := packageDirs(pkgPaths)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not resolve package dirs: %v\n", err)
		return src
	}

	for pkgPath, dir := range dirs {
		src.parseDir(pkgPath, dir)
	}

	return src
}

// configPackages collects the import paths of t and of the config structs
// nested in it, across packages.
func configPackages(t reflect.Type, pkgPaths []string, seen map[reflect.Type]bool) []string {
	if t.Kind() != reflect.Struct || seen[t] {
		return pkgPaths
	}
	seen[t] = true

	if p := t.PkgPath(); p != "" && !slices.Contains(pkgPaths, p) {
		pkgPaths = append(pkgPaths, p)
	}

	for f := range t.Fields() {
		if koanfKey(f) == "" {
			continue
		}
		nested := blockStruct(f.Type)
		if nested == nil {
			nested = collectionElem(f.Type)
		}
		if nested != nil {
			pkgPaths = configPackages(nested, pkgPaths, seen)
		}
	}

	return pkgPaths
}

// nativePackages collects the import paths of the library structs behind the
// keys of a native block, whose doc comments describe those keys.
func nativePackages(fields []config.NativeField, pkgPaths []string) []string {
	for _, f := range fields {
		if p := f.Owner.PkgPath(); p != "" && !slices.Contains(pkgPaths, p) {
			pkgPaths = append(pkgPaths, p)
		}
		pkgPaths = nativePackages(f.Fields, pkgPaths)
	}

	return pkgPaths
}

// packageDirs resolves import paths to source directories with a single
// `go list` invocation, so packages from any module resolve (module cache,
// replace targets, workspace members) regardless of the working directory.
func packageDirs(pkgPaths []string) (map[string]string, error) {
	if len(pkgPaths) == 0 {
		return nil, nil
	}

	// -e keeps one unresolvable package (empty Dir, skipped below) from
	// failing the whole batch.
	args := append([]string{"list", "-e", "-f", "{{.ImportPath}} {{.Dir}}"}, pkgPaths...)
	out, err := exec.CommandContext(context.Background(), "go", args...).Output() //nolint:gosec
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("go list: %w: %s", err, exitErr.Stderr)
		}
		return nil, fmt.Errorf("go list: %w", err)
	}

	dirs := make(map[string]string, len(pkgPaths))
	for line := range strings.Lines(string(out)) {
		if pkgPath, dir, found := strings.Cut(strings.TrimSpace(line), " "); found && dir != "" {
			dirs[pkgPath] = dir
		}
	}

	return dirs, nil
}

// parseDir extracts struct and field doc comments and the declared
// package-level functions from the non-test Go files in dir.
func (s source) parseDir(pkgPath, dir string) {
	notTest := func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }

	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, notTest, parser.ParseComments) //nolint:staticcheck
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not parse %s: %v\n", dir, err)
		return
	}

	options := map[string]optionFunc{}
	s.options[pkgPath] = options

	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					s.docs.addStructs(pkgPath, d)
				case *ast.FuncDecl:
					addOption(options, pkg.Name, d)
				}
			}
		}
	}
}

func (d Descriptions) addStructs(pkgPath string, decl *ast.GenDecl) {
	if decl.Tok != token.TYPE {
		return
	}
	for _, spec := range decl.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			continue
		}

		key := pkgPath + "." + ts.Name.Name

		doc := ts.Doc
		if doc == nil {
			doc = decl.Doc
		}
		if doc != nil {
			d[key] = cleanComment(doc.Text(), ts.Name.Name)
		}

		for _, field := range st.Fields.List {
			// Prefer doc comment (above), fall back to inline comment
			comment := field.Doc
			if comment == nil {
				comment = field.Comment
			}
			if comment == nil {
				continue
			}
			for _, name := range field.Names {
				if name.IsExported() {
					d[key+"."+name.Name] = cleanComment(comment.Text(), name.Name)
				}
			}
		}
	}
}

func addOption(options map[string]optionFunc, pkgName string, decl *ast.FuncDecl) {
	if decl.Recv != nil {
		return
	}

	typeParams := map[string]bool{}
	if decl.Type.TypeParams != nil {
		for _, tp := range decl.Type.TypeParams.List {
			for _, name := range tp.Names {
				typeParams[name.Name] = true
			}
		}
	}

	var params []string
	for _, p := range decl.Type.Params.List {
		qualifyLocalTypes(p.Type, pkgName, typeParams)
		// one entry per name: "a, b string" takes two strings
		for range max(len(p.Names), 1) {
			params = append(params, types.ExprString(p.Type))
		}
	}

	name := decl.Name.Name
	options[name] = optionFunc{
		doc:    cleanComment(decl.Doc.Text(), name),
		params: strings.Join(params, ", "),
	}
}

// qualifyLocalTypes rewrites the package's own exported types in a type
// expression (Spec) the way a caller writes them (memory.Spec), matching
// formatType. Type parameters and already qualified names are left alone.
func qualifyLocalTypes(expr ast.Expr, pkgName string, typeParams map[string]bool) {
	ast.Inspect(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			return false
		case *ast.Field:
			// only the type: parameter and field names are not types
			qualifyLocalTypes(n.Type, pkgName, typeParams)
			return false
		case *ast.Ident:
			if n.IsExported() && !typeParams[n.Name] {
				n.Name = pkgName + "." + n.Name
			}
		}
		return true
	})
}

// cleanComment turns the doc comment of the declaration called name into a
// one-line description: the first paragraph, without the Go-convention
// subject ("MaxIdle closes ..." reads "Closes ...", "Name is the instance
// name" reads "The instance name") and without the trailing period.
func cleanComment(s, name string) string {
	s = strings.TrimSpace(s)
	// Keep the first paragraph, joined onto one line: cutting at the first
	// line break ends most descriptions mid-sentence.
	if i := strings.Index(s, "\n\n"); i > 0 {
		s = s[:i]
	}
	s = strings.Join(strings.Fields(s), " ")

	if rest, found := strings.CutPrefix(s, name+" "); found && !startsWithPreposition(rest) {
		s = rest

		// With the subject gone a linking verb would open the sentence ("Is the ...").
		for _, verb := range []string{"is ", "are "} {
			if after, linked := strings.CutPrefix(s, verb); linked {
				s = after
				break
			}
		}
	}

	return capitalize(strings.TrimRight(s, "."))
}

// startsWithPreposition tells a name that heads a noun phrase ("Host to bind",
// "BaseURL of the service") from one that is the subject of a sentence; only
// the latter can be dropped without leaving a fragment.
func startsWithPreposition(s string) bool {
	word, _, _ := strings.Cut(s, " ")
	switch word {
	case "to", "of", "for", "before", "after", "in", "on", "at", "from", "per":
		return true
	default:
		return false
	}
}

// capitalize uppercases the first letter of a description that opens with a
// plain word. An opening identifier or acronym (gRPC, max_conns, x509, TTL)
// is spelled the way it is written and stays as it is.
func capitalize(s string) string {
	word, _, _ := strings.Cut(s, " ")
	plain := func(r rune) bool { return r == '-' || (r >= 'a' && r <= 'z') }
	if word == "" || strings.ContainsFunc(strings.TrimRight(word, ",:;"), func(r rune) bool { return !plain(r) }) {
		return s
	}

	return strings.ToUpper(s[:1]) + s[1:]
}
