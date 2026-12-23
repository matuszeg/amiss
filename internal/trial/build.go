// Package trial decides what a missing check means by running the module's own
// tests: with the check removed where it exists, added where it is missing, and
// with the function called in the state the check is for.
package trial

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matuszeg/amiss/internal/scan"
)

//go:embed runtime.go.txt
var runtimeSource string

// edit replaces a range of one file.
type edit struct {
	file     string
	from, to int
	text     string
}

// Try is one candidate prepared for running.
type Try struct {
	*scan.Candidate

	// Donor is the sibling whose check was pasted.
	Donor *scan.Guard
	// Paste is that check, rewritten for the function that lacks it.
	Paste scan.Paste

	id      string
	paste   []edit
	probes  []probe
	makers  []*scan.Func // methods that may bring a value into the bad state
	noProbe string       // why the function cannot be called by the tool
}

// probe is a place in a sibling where the candidate can be called.
type probe struct {
	guard *scan.Guard
	call  string // type parameters, parameters and body of the call
	recv  string // the receiver's name, if the call has one
	head  string // type parameters and receiver, to declare another call on it
	args  string
	// guessed is set when a number was made up: it may be no valid index.
	guessed bool
}

// bench is a package's test binary with every edit of every candidate in it,
// each switched on by an environment variable.
type bench struct {
	pkg   *scan.Package
	tries []*Try
	drops map[*scan.Guard]string
	dir   string // for the tool's own files

	// host is the package whose tests run: pkg, or one that uses it.
	host *scan.Package
	bin  string

	verbose io.Writer // nil, or where to log each run
}

// prepare rewrites the candidates' package in memory and leaves out every edit
// that does not compile.
func prepare(p *scan.Package, cands []*scan.Candidate, dir string) (*bench, error) {
	b := &bench{pkg: p, host: p, drops: map[*scan.Guard]string{}, dir: dir}
	check, err := newChecker(p)
	if err != nil {
		return nil, err
	}
	for _, c := range cands {
		t := &Try{Candidate: c, id: "c" + strconv.Itoa(len(b.tries))}
		for _, g := range c.Siblings {
			paste, ok := g.PasteInto(c.Func)
			if !ok {
				continue
			}
			edits := pasteEdits(c.Func, paste, t.id)
			imports := importEdits(p, map[string][]string{c.Func.File: slices.Clone(paste.Imports)})
			if check.compiles(append(imports, edits...), "") {
				t.Donor, t.Paste, t.paste = g, paste, edits

				break
			}
		}
		if t.Donor == nil {
			continue
		}
		t.findProbes(check)
		for _, g := range c.Siblings {
			if b.drops[g] == "" && check.compiles([]edit{dropEdit(g, "d")}, "") {
				b.drops[g] = "d" + strconv.Itoa(len(b.drops))
			}
		}
		b.tries = append(b.tries, t)
	}

	return b, nil
}

func pasteEdits(f *scan.Func, p scan.Paste, id string) []edit {
	at := f.Pkg.Offset(f.Decl.Body.Lbrace) + 1

	return []edit{{f.File, at, at, fmt.Sprintf(" if amissOn(%q) { %s }; ", id, scan.OneLine(p.Text))}}
}

// importEdits adds the imports that checks pasted into a file need, each once.
func importEdits(p *scan.Package, specs map[string][]string) []edit {
	var out []edit
	for _, file := range p.Syntax {
		name := p.Fset.Position(file.Pos()).Filename
		if list := specs[name]; len(list) > 0 {
			at := p.Offset(file.Name.End())
			slices.Sort(list)
			out = append(out, edit{name, at, at, "; import (" + strings.Join(slices.Compact(list), "; ") + ")"})
		}
	}

	return out
}

// dropEdit switches one check off without removing any use of a variable.
func dropEdit(g *scan.Guard, id string) edit {
	p := g.Func.Pkg
	from, to := p.Offset(g.Cond.Pos()), p.Offset(g.Cond.End())

	return edit{g.Func.File, from, to, fmt.Sprintf("(!amissOn(%q) && (%s))", id, p.Text(g.Cond.Pos(), g.Cond.End()))}
}

// checker type-checks a package with some of its text replaced.
type checker struct {
	pkg      *scan.Package
	fset     *token.FileSet
	outlines map[string]*ast.File // each file without function bodies
}

func newChecker(p *scan.Package) (*checker, error) {
	c := &checker{pkg: p, fset: token.NewFileSet(), outlines: map[string]*ast.File{}}
	for _, name := range p.GoFiles {
		f, err := parser.ParseFile(c.fset, name, p.Source[name], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range f.Decls {
			// Go does not allow these without a body.
			fd, ok := d.(*ast.FuncDecl)
			if ok && fd.Type.TypeParams == nil && fd.Name.Name != "init" && fd.Name.Name != "main" {
				fd.Body = nil
			}
		}
		c.outlines[name] = f
	}

	return c, nil
}

func (c *checker) Import(path string) (*types.Package, error) {
	if im := c.pkg.Imports[path]; im != nil && im.Types != nil {
		return im.Types, nil
	}
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	for _, im := range c.pkg.Types.Imports() {
		if im.Path() == path {
			return im, nil
		}
	}

	return nil, fmt.Errorf("%s is not imported by the package", path)
}

const stubs = `
func amissOn(id string) bool { return false }
func amissProbe(ids string, holds func() string, call, bring func(string)) {}
func amissReturned() {}
func amissNil() {}
func amissError(err error) {}
`

// compiles reports whether the package type-checks with the edits applied and
// extra, a file of generated code, added. The files without an edit are known
// to be right, so of those only the declarations are looked at: a package with
// many siblings needs thousands of these checks.
func (c *checker) compiles(edits []edit, extra string) bool {
	files := make([]*ast.File, 0, len(c.pkg.GoFiles)+2)
	fresh := map[string]bool{}
	add := func(name string, src []byte) bool {
		f, err := parser.ParseFile(c.fset, name, src, parser.SkipObjectResolution)
		files = append(files, f)
		fresh[name] = true

		return err == nil
	}
	for _, name := range c.pkg.GoFiles {
		if !slices.ContainsFunc(edits, func(e edit) bool { return e.file == name }) {
			files = append(files, c.outlines[name])
		} else if !add(name, apply(c.pkg.Source[name], name, edits)) {
			return false
		}
	}
	if !add("amiss_stubs.go", []byte("package "+c.pkg.Name+stubs)) || extra != "" && !add("amiss_calls.go", []byte(extra)) {
		return false
	}
	good := true
	conf := types.Config{Importer: c, Sizes: c.pkg.TypesSizes, Error: func(err error) {
		// Without its function bodies a file seems not to use its imports.
		if e, ok := errors.AsType[types.Error](err); !ok || !e.Soft || fresh[c.fset.Position(e.Pos).Filename] {
			good = false
		}
	}}
	if c.pkg.Module.GoVersion != "" {
		conf.GoVersion = "go" + c.pkg.Module.GoVersion
	}
	_, _ = conf.Check(c.pkg.PkgPath, c.fset, files, nil)

	return good
}

// apply makes the edits to one file, back to front.
func apply(src []byte, name string, edits []edit) []byte {
	mine := slices.DeleteFunc(slices.Clone(edits), func(e edit) bool { return e.file != name })
	slices.SortStableFunc(mine, func(a, b edit) int { return cmp.Compare(b.from, a.from) })
	out := slices.Clone(src)
	for _, e := range mine {
		out = slices.Concat(out[:e.from], []byte(e.text), out[e.to:])
	}

	return out
}

// write writes the edited files for the go command to lay over the package.
func (b *bench) write() error {
	var edits []edit
	imports := map[string][]string{}
	hooks := map[*scan.Guard][]hook{}
	var order []*scan.Guard
	var calls strings.Builder
	for _, t := range b.tries {
		edits = append(edits, t.paste...)
		imports[t.Func.File] = append(imports[t.Func.File], t.Paste.Imports...)
		for i, pr := range t.probes {
			name := fmt.Sprintf("amissCall_%s_%d", t.id, i)
			calls.WriteString("func " + name + pr.call + "\n")
			h := hook{id: t.id, call: name + "(" + pr.args + ")"}
			for k, m := range t.makers {
				if pr.recv != "" {
					maker := fmt.Sprintf("amissMake_%s_%d_%d", t.id, i, k)
					calls.WriteString("func " + maker + pr.makeCall(m) + "\n")
					h.bring = append(h.bring, maker+"("+pr.recv+")")
				}
			}
			if hooks[pr.guard] == nil {
				order = append(order, pr.guard)
			}
			hooks[pr.guard] = append(hooks[pr.guard], h)
		}
	}
	edits = append(edits, importEdits(b.pkg, imports)...)
	for g, id := range b.drops {
		edits = append(edits, dropEdit(g, id))
	}
	for _, g := range order {
		edits = append(edits, hookEdit(g, hooks[g]))
	}
	overlay := map[string]string{}
	write := func(as string, src []byte) error {
		name := filepath.Join(b.dir, "f"+strconv.Itoa(len(overlay))+".go")
		overlay[as] = name

		return os.WriteFile(name, src, 0o600)
	}
	for _, name := range b.pkg.GoFiles {
		src := apply(b.pkg.Source[name], name, edits)
		if string(src) == string(b.pkg.Source[name]) {
			continue
		}
		if err := write(name, src); err != nil {
			return err
		}
	}
	add := filepath.Join(b.pkg.Dir, "zz_amiss_")
	if err := write(add+"runtime.go", []byte(strings.Replace(runtimeSource, "PACKAGE", b.pkg.Name, 1))); err != nil {
		return err
	}
	if err := write(add+"calls.go", []byte(callFile(b.pkg, calls.String()))); err != nil {
		return err
	}
	list, err := json.Marshal(map[string]any{"Replace": overlay})
	if err != nil {
		return err
	}

	return os.WriteFile(b.overlay(), list, 0o600)
}

func (b *bench) overlay() string { return filepath.Join(b.dir, "overlay.json") }

// build compiles host's tests against the edited package.
func (b *bench) build(ctx context.Context, tags string) error {
	args := []string{"test", "-c", "-vet=off", "-overlay", b.overlay(), "-o", b.bin}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, b.host.PkgPath)...)
	cmd.Dir = b.host.ModuleDir
	cmd.WaitDelay = time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build tests: %w: %s", err, head(string(out), 600))
	}

	return nil
}

// hook is one candidate's call from a sibling, and the calls that may bring the
// value into the bad state first.
type hook struct {
	id, call string
	bring    []string
}

// hookEdit calls the probes at the start of a function that has the check,
// before it takes any lock.
func hookEdit(g *scan.Guard, calls []hook) edit {
	p := g.Func.Pkg
	at := p.Offset(g.Func.Decl.Body.Lbrace) + 1
	var ids, cases, makes strings.Builder
	for _, c := range calls {
		ids.WriteString(" " + c.id)
		fmt.Fprintf(&cases, "case %q: %s; ", c.id, c.call)
		for k, m := range c.bring {
			fmt.Fprintf(&makes, "case %q: %s; ", c.id+"/"+strconv.Itoa(k), m)
		}
	}
	// With another check of the same function true, the state is neither the
	// one the check is for nor a normal one.
	var others strings.Builder
	for _, o := range g.Func.Guards {
		if o != g {
			others.WriteString(o.IfText() + ` { return "other" }; `)
		}
	}
	text := fmt.Sprintf(` amissProbe(%q, func() string { %s { return "true" }; %sreturn "false" }, func(id string) { switch id { %s} }, func(id string) { switch id { %s} }); `,
		ids.String()+" ", g.IfText(), others.String(), cases.String(), makes.String())

	return edit{g.Func.File, at, at, text}
}

func callFile(p *scan.Package, body string) string {
	var b strings.Builder
	b.WriteString("package " + p.Name + "\n")
	known := map[string]string{}
	for _, im := range p.Types.Imports() {
		known[im.Path()] = im.Name()
	}
	for _, path := range slices.Sorted(maps.Keys(known)) {
		if alias := aliasOf(path); strings.Contains(body, alias+".") {
			b.WriteString("import " + alias + " " + strconv.Quote(path) + "\n")
		}
	}

	return b.String() + body
}

// aliasOf gives an import a name no identifier of the package can have.
func aliasOf(path string) string {
	return "amisspkg_" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}

		return '_'
	}, path) + "_"
}

// head returns the first n bytes of what a build printed, without the lines
// about downloads.
func head(s string, n int) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		if !strings.HasPrefix(line, "go: downloading") {
			b.WriteString(line)
		}
	}
	s = strings.TrimSpace(b.String())
	if len(s) > n {
		s = s[:n] + "..."
	}

	return s
}
