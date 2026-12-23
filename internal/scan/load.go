// Package scan reads a module's source and lists the functions that lack an
// early-exit check their sibling functions have.
package scan

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Package is a loaded package with the source text its positions refer to.
type Package struct {
	*packages.Package

	// ModuleDir is the root of the module the package belongs to.
	ModuleDir string
	// Dir is the directory the package's tests run in.
	Dir string
	// Source holds each file's text by absolute path.
	Source map[string][]byte
	// Funcs are the package's functions in source order.
	Funcs []*Func

	testImports map[string]bool // what its test files import
}

// Load type-checks the packages matching patterns, seen from dir. It notes in
// log which ones it skips because they do not compile.
func Load(dir string, tags string, patterns []string, log io.Writer) ([]*Package, error) {
	cfg := &packages.Config{
		Dir: dir,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo |
			packages.NeedModule,
	}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	loaded, err := packages.Load(cfg, patterns...)
	if err != nil {
		return nil, fmt.Errorf("load packages: %w", err)
	}
	var (
		out      []*Package
		problems []error
	)
	for _, p := range loaded {
		if len(p.Errors) > 0 {
			problems = append(problems, fmt.Errorf("%s: %w", p.PkgPath, p.Errors[0]))

			continue
		}
		// The type checker of a cgo package reads generated files, whose
		// offsets do not match the source.
		if p.Module == nil || p.Dir == "" || !slices.Equal(p.GoFiles, p.CompiledGoFiles) {
			continue
		}
		pkg := &Package{
			Package: p, ModuleDir: p.Module.Dir, Dir: p.Dir, Source: map[string][]byte{}, testImports: testImports(p.Dir),
		}
		for _, f := range p.GoFiles {
			src, err := os.ReadFile(f)
			if err != nil {
				return nil, fmt.Errorf("read source: %w", err)
			}
			pkg.Source[f] = src
		}
		out = append(out, pkg)
	}
	if len(out) == 0 && len(problems) > 0 {
		return nil, errors.Join(problems...)
	}
	for _, p := range problems {
		fmt.Fprintln(log, "skipped:", p)
	}
	slices.SortFunc(out, func(a, b *Package) int { return strings.Compare(a.PkgPath, b.PkgPath) })

	return out, nil
}

// testImports lists the packages that the test files in dir import.
func testImports(dir string) map[string]bool {
	out := map[string]bool{}
	names, _ := filepath.Glob(filepath.Join(dir, "*_test.go")) // the pattern is valid
	for _, name := range names {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			continue // the go command reports it when it builds the tests
		}
		for _, im := range f.Imports {
			out[strings.Trim(im.Path.Value, `"`)] = true
		}
	}

	return out
}

// Text returns the source between two positions of one file.
func (p *Package) Text(from, to token.Pos) string {
	a, b := p.Fset.Position(from), p.Fset.Position(to)

	return string(p.Source[a.Filename][a.Offset:b.Offset])
}

// Offset returns pos as a byte offset into its file.
func (p *Package) Offset(pos token.Pos) int { return p.Fset.Position(pos).Offset }

// root says which of f's own values an expression starts from.
type root int

const (
	noRoot   root = -2
	recvRoot root = -1 // parameters are numbered from 0
)

// place is a value reachable from the receiver or a parameter: a chain of
// fields, empty for the value itself.
type place struct {
	root root
	path string
}

func (p place) covers(q place) bool {
	return p.root == q.root && (p.path == q.path || p.path != "" && strings.HasPrefix(q.path, p.path+"."))
}

// Func is one function declaration and what its body does with its receiver
// and parameters.
type Func struct {
	ID     string
	Name   string // Type.Method or Function
	Pkg    *Package
	File   string
	Line   int
	Decl   *ast.FuncDecl
	Sig    *types.Signature
	Guards []*Guard

	uses     map[place]bool // every place read or written
	tests    map[place]bool // places whose value the function decides on
	writes   map[place]ast.Expr
	reads    map[place]bool // places read, other than to compare them with nil
	nils     map[place]bool // places left nil
	sets     map[place]bool // places left with another value
	nilTests map[place]bool // places compared with nil
	calls    []call
	exported bool
	effects  bool // the function itself changes something outside itself
}

// call is a statically known call to another function of the module.
type call struct {
	callee string
	// args maps the callee's receiver and parameters to the caller's.
	args map[root]place
}

func (f *Func) rootOf(info *types.Info, id *ast.Ident) root {
	obj := info.Uses[id]
	if obj == nil {
		return noRoot
	}
	if r := f.Sig.Recv(); r != nil && obj == r {
		return recvRoot
	}
	for i := range f.Sig.Params().Len() {
		if obj == f.Sig.Params().At(i) {
			return root(i)
		}
	}

	return noRoot
}

// placeOf resolves a chain of field selections on the receiver or a parameter.
func (f *Func) placeOf(info *types.Info, e ast.Expr) (place, bool) {
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		r := f.rootOf(info, x)

		return place{root: r}, r != noRoot
	case *ast.StarExpr:
		return f.placeOf(info, x.X)
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			return f.placeOf(info, x.X)
		}
	case *ast.SelectorExpr:
		sel := info.Selections[x]
		if sel == nil || sel.Kind() != types.FieldVal {
			return place{}, false
		}
		p, ok := f.placeOf(info, x.X)
		if !ok {
			return place{}, false
		}
		if p.path != "" {
			p.path += "."
		}
		p.path += x.Sel.Name

		return p, true
	}

	return place{}, false
}

// variable returns the receiver or parameter a root stands for.
func (f *Func) variable(r root) *types.Var {
	if r == recvRoot {
		return f.Sig.Recv()
	}

	return f.Sig.Params().At(int(r))
}

func usable(v *types.Var) bool { return v != nil && v.Name() != "" && v.Name() != "_" }

// callee returns the function a call statically resolves to, or nil.
func callee(info *types.Info, c *ast.CallExpr) *types.Func {
	var id *ast.Ident
	switch x := ast.Unparen(c.Fun).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	default:
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	if fn == nil {
		return nil
	}
	if r := fn.Signature().Recv(); r != nil && types.IsInterface(r.Type()) {
		return nil
	}

	return fn.Origin()
}

// named returns the defined type behind t, looking through one pointer.
func named(t types.Type) *types.Named {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, _ := types.Unalias(t).(*types.Named)

	return n
}
