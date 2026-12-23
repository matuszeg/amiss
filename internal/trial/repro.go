package trial

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/matuszeg/amiss/internal/scan"
)

// Repro is a way to see the harm of a finding without this tool. It was run,
// on the module's unchanged source, before it was written down.
type Repro struct {
	// Test is the source of a test file, or empty if none could be made.
	Test string
	// Patch is else a statement for the start of the function In, whose test
	// Run then shows the harm.
	Patch, In string
	File      string // where Test goes, or the file of In
	Run       string // the test to run
	Dir       string // the package to run it in
	Made      string // the method that Test calls to bring the value into the state
	Output    string // the panic with the frames of the module, or where it hangs
	// Fixed is set when the same with the check added does no harm.
	Fixed bool
}

const (
	reproName  = "TestAmiss"
	reproFile  = "amiss_repro_test.go"
	hangsAfter = 10 * time.Second
	// maxReproRuns and maxReproTime end the search for a shorter test.
	maxReproRuns = 100
	maxReproTime = 3 * time.Minute
	// maxCalls is how many calls in a test are tried.
	maxCalls = 10
)

// attempt runs things on the original source for one finding.
type attempt struct {
	f       *Finding
	opt     Options
	dir     string
	runs    int
	started time.Time
}

func (a *attempt) spent() bool {
	return a.runs >= maxReproRuns || time.Since(a.started) > maxReproTime
}

// reproduce looks for a test that shows the harm: the one that made the value,
// cut short and with the call added. When the value never passes through the
// test itself, it settles for a call added to the function where it was seen.
func (f *Finding) reproduce(ctx context.Context, opt Options) (*Repro, error) {
	if f.host == nil {
		return nil, nil
	}
	// In a goroutine of its own, the value does not tell which test made it.
	names, all := f.ran[:min(5, len(f.ran))], f.ran
	if f.Harm.Test != "" {
		name, _, _ := strings.Cut(f.Harm.Test, "/")
		names = []string{name}
		all = names
	}
	dir, err := os.MkdirTemp("", "amiss-repro-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	a := &attempt{f: f, opt: opt, dir: dir, started: time.Now()}
	var r *Repro
	for _, name := range names {
		if r == nil && err == nil {
			r, err = a.fromTest(ctx, name, f.Harm.Made)
		}
	}
	// Other tests may handle the value themselves, and the maker do the rest.
	for _, other := range f.tests {
		for _, m := range f.makers {
			if r == nil && err == nil && !a.spent() && (m.Name != f.Harm.Made || !slices.Contains(names, other)) {
				r, err = a.fromTest(ctx, other, m.Name)
			}
		}
	}
	a.runs, a.started = 0, time.Now()
	if r == nil && err == nil {
		r, err = a.fromSource(ctx, all)
	}
	if ctx.Err() != nil {
		return nil, nil
	}

	return r, err
}

// source is a test file to be: the parts of the one it is cut from.
type source struct {
	fset    *token.FileSet
	text    []byte
	file    *ast.File
	fn      *ast.FuncDecl
	imports []string // specs
	stmts   []string
}

func (s *source) cut(from, to token.Pos) string {
	return string(s.text[s.fset.Position(from).Offset:s.fset.Position(to).Offset])
}

func (s *source) String() string {
	var b strings.Builder
	b.WriteString("package " + s.file.Name.Name + "\n\n")
	if len(s.imports) > 0 {
		b.WriteString("import (\n" + strings.Join(s.imports, "\n") + "\n)\n\n")
	}
	params := s.cut(s.fn.Type.Params.Pos(), s.fn.Type.Params.End())
	b.WriteString("func " + reproName + params + " {\n" + strings.Join(s.stmts, "\n") + "\n}\n")
	out, err := format.Source([]byte(b.String()))
	if err != nil {
		return b.String()
	}

	return string(out)
}

func (a *attempt) findTest(name string) (*source, error) {
	files, err := filepath.Glob(filepath.Join(a.f.host.Dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		s := &source{fset: token.NewFileSet()}
		if s.text, err = os.ReadFile(file); err != nil {
			return nil, err
		}
		if s.file, err = parser.ParseFile(s.fset, file, s.text, parser.ParseComments); err != nil {
			continue
		}
		for _, d := range s.file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name && fd.Body != nil {
				s.fn = fd
				for _, im := range s.file.Imports {
					s.imports = append(s.imports, s.cut(im.Pos(), im.End()))
				}

				return s, nil
			}
		}
	}

	return nil, nil
}

// seen is a call in the test to a function in which the candidate was probed.
type seen struct {
	call  *ast.CallExpr
	probe probe
	own   bool // it calls the candidate itself
	path  []ast.Node
}

func (a *attempt) fromTest(ctx context.Context, name, made string) (*Repro, error) {
	s, err := a.findTest(name)
	if s == nil || err != nil || !strings.HasPrefix(name, "Test") {
		return nil, err
	}
	for i, c := range a.calls(s.fn) {
		if i == maxCalls || a.spent() || ctx.Err() != nil {
			break
		}
		lines, extra, ok := a.lines(s, c, made)
		if !ok {
			continue
		}
		try := s.upTo(c, lines)
		try.imports = append(slices.Clone(s.imports), extra...)
		out, text, err := a.works(ctx, try.String())
		if err != nil {
			return nil, err
		}
		if out == "" {
			continue
		}
		if text, out, err = a.shorten(ctx, text, out); err != nil {
			return nil, err
		}
		text = compact(text)
		r := &Repro{Test: text, Made: made, File: filepath.Join(a.f.host.Dir, reproFile), Run: reproName, Dir: a.f.host.Dir, Output: out}
		r.Fixed, err = a.fixed(ctx, map[string]string{r.File: r.Test}, r.Run)

		return r, err
	}

	return nil, nil
}

// calls lists the calls after or before which the candidate can be called, the
// ones to the candidate itself first: those have all its arguments.
func (a *attempt) calls(fn *ast.FuncDecl) []seen {
	var own, others, rest []seen
	sameType, bare := a.anywhere()
	probes := slices.Clone(a.f.probes)
	if a.f.self != nil {
		probes = append(probes, *a.f.self)
	}
	var path []ast.Node
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			path = path[:len(path)-1]

			return true
		}
		path = append(path, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, method := "", false
		switch x := ast.Unparen(call.Fun).(type) {
		case *ast.Ident:
			name = x.Name
		case *ast.SelectorExpr:
			name, method = x.Sel.Name, true
		}
		found := false
		for _, p := range probes {
			at := p.site.fn
			if at.Decl.Name.Name != name || at.Sig.Recv() != nil && !method {
				continue
			}
			c := seen{call: call, probe: p, own: at == a.f.Func, path: slices.Clone(path)}
			if c.own {
				own = append(own, c)
			} else {
				others = append(others, c)
			}
			found = true

			break
		}
		if !found && method && sameType[name] {
			rest = append(rest, seen{call: call, probe: bare, path: slices.Clone(path)})
		}

		return true
	})

	return slices.Concat(own, others, rest)
}

// anywhere lists the names of all methods of the candidate's type, which it can
// be called next to with arguments that do not come from the call there. Only
// the compiler can tell whether a call in a test is to one of them.
func (a *attempt) anywhere() (map[string]bool, probe) {
	f := a.f.Func
	names := map[string]bool{}
	pr := probe{site: site{fn: f}}
	if f.Sig.Recv() == nil {
		return names, pr
	}
	prefix := strings.TrimSuffix(f.Name, f.Decl.Name.Name)
	for _, m := range f.Pkg.Funcs {
		if m.Sig.Recv() != nil && strings.HasPrefix(m.Name, prefix) {
			names[m.Decl.Name.Name] = true
		}
	}
	for i := range f.Sig.Params().Len() {
		if f.Sig.Variadic() && i == f.Sig.Params().Len()-1 {
			break
		}
		pr.plan = append(pr.plan, arg{from: -1, id: argID(a.f.id, i), typ: f.Sig.Params().At(i).Type()})
	}

	return names, pr
}

// lines writes the statements that go before the one that holds c, and the
// imports they need.
func (a *attempt) lines(s *source, c seen, made string) ([]string, []string, bool) {
	f := a.f
	value, qualifier := "", ""
	if sel, ok := ast.Unparen(c.call.Fun).(*ast.SelectorExpr); ok {
		value = s.cut(sel.X.Pos(), sel.X.End())
	}
	if c.probe.site.fn.Sig.Recv() == nil && value != "" {
		qualifier, value = value+".", ""
	}
	w := newWriter(f.Func.Pkg, importsOf(s.file))
	if f.host != f.Func.Pkg || s.file.Name.Name != f.Func.Pkg.Name {
		w.own = w.name(f.Func.Pkg.Types)
	}
	var lines []string
	if made != "" {
		i := slices.IndexFunc(f.makers, func(m *scan.Func) bool { return m.Name == made })
		if i < 0 || value == "" {
			return nil, nil, false
		}
		lines = append(lines, value+"."+f.makers[i].Method()+"("+w.context(f.makers[i])+")")
	}
	if c.own {
		return append(lines, a.read(s.cut(c.call.Pos(), c.call.End()))), w.added, true
	}
	var args []string
	for _, p := range c.probe.plan {
		if p.from < 0 {
			args = append(args, w.value(p, f.kept))

			continue
		}
		given := c.call.Args[min(p.from, len(c.call.Args)):]
		if !p.spread {
			given = given[:min(1, len(given))]
			if len(given) == 0 {
				return nil, nil, false
			}
		}
		for i, g := range given {
			text := s.cut(g.Pos(), g.End())
			if p.spread && i == len(given)-1 && c.call.Ellipsis.IsValid() {
				text += "..."
			}
			args = append(args, text)
		}
	}
	callee := qualifier
	if f.Func.Sig.Recv() != nil {
		callee = value + "."
	}

	return append(lines, a.read(callee+f.Func.Decl.Name.Name+"("+strings.Join(args, ", ")+")")), w.added, true
}

// read adds to a call the method of its result that crashes, if that is what
// does.
func (a *attempt) read(call string) string {
	method := a.f.Harm.Read
	if method == "" {
		return call
	}
	results := a.f.Func.Sig.Results()
	names := make([]string, results.Len())
	found := false
	for i := range names {
		names[i] = "_"
		if obj, _, _ := types.LookupFieldOrMethod(results.At(i).Type(), true, a.f.Func.Pkg.Types, method); obj != nil && !found {
			names[i], found = "got", true
		}
	}

	return strings.Join(names, ", ") + " := " + call + "\ngot." + method + "()"
}

// upTo is the test up to the statement that holds c, with lines in its place
// or, further inside a statement, before it.
func (s *source) upTo(c seen, lines []string) *source {
	out := *s
	out.stmts = nil
	var holder ast.Node // the innermost statement of a list that holds the call
	for i, n := range c.path[:len(c.path)-1] {
		switch n.(type) {
		case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
			if _, ok := c.path[i+1].(ast.Stmt); ok {
				holder = c.path[i+1]
			}
		}
	}
	text := strings.Join(lines, "\n")
	for _, st := range s.fn.Body.List {
		if st.End() <= c.call.Pos() {
			out.stmts = append(out.stmts, s.cut(st.Pos(), st.End()))

			continue
		}
		if st != holder {
			out.stmts = append(out.stmts, s.cut(st.Pos(), holder.Pos())+text+"\n"+s.cut(holder.Pos(), st.End()))
		} else {
			out.stmts = append(out.stmts, lines...)
		}

		break
	}

	return &out
}

var (
	unusedVar    = regexp.MustCompile(`:(\d+):(\d+): declared and not used: (\w+)`)
	unusedImport = regexp.MustCompile(`: ("[^"]+") imported(?: as \w+)? and not used`)
	undefined    = regexp.MustCompile(`:(\d+):(\d+): undefined: (\w+)`)
	nothingNew   = regexp.MustCompile(`:(\d+):(\d+): no new variables on left side of :=`)
)

// works runs a test and returns what shows the harm, or "", and the test as it
// ran: without the imports and variables that the compiler minds.
func (a *attempt) works(ctx context.Context, text string) (string, string, error) {
	for range 5 {
		out, err := a.run(ctx, map[string]string{filepath.Join(a.f.host.Dir, reproFile): text}, reproName)
		if err != nil {
			return "", "", err
		}
		next := tidy(text, out)
		if next == text {
			return a.harm(out), text, nil
		}
		text = next
	}

	return "", "", nil
}

// tidy does what the compiler asks for in out.
func tidy(text, out string) string {
	lines := strings.Split(text, "\n")
	at := func(m []string, old, new string) {
		line, _ := strconv.Atoi(m[1])
		col, _ := strconv.Atoi(m[2])
		if line > 0 && line <= len(lines) && col > 0 && strings.HasPrefix(lines[line-1][min(col-1, len(lines[line-1])):], old) {
			l := lines[line-1]
			lines[line-1] = l[:col-1] + new + l[col-1+len(old):]
		}
	}
	for _, m := range nothingNew.FindAllStringSubmatch(out, -1) {
		at(m, ":=", "=")
	}
	found := unusedVar.FindAllStringSubmatch(out, -1)
	for _, m := range undefined.FindAllStringSubmatch(out, -1) {
		// What is only assigned to can go once its declaration has.
		line, _ := strconv.Atoi(m[1])
		if line > 0 && line <= len(lines) && assigns(lines[line-1], m[3]) {
			found = append(found, m)
		}
	}
	slices.SortStableFunc(found, func(a, b []string) int { return cmp.Compare(column(a), column(b)) })
	slices.Reverse(found) // so that the columns of the others on a line stay right
	for _, m := range found {
		at(m, m[3], "_")
	}
	for _, m := range unusedImport.FindAllStringSubmatch(out, -1) {
		lines = slices.DeleteFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "\t") && strings.HasSuffix(l, m[1]) && len(strings.Fields(l)) <= 2
		})
	}

	return strings.Join(lines, "\n")
}

func column(m []string) int {
	col, _ := strconv.Atoi(m[2])

	return col
}

// assigns reports whether a line assigns to name, and does not use it.
func assigns(line, name string) bool {
	left, right, ok := strings.Cut(line, " = ")
	word := regexp.MustCompile(`\b` + name + `\b`)

	return ok && regexp.MustCompile(`^[\w\s,]*$`).MatchString(left) && word.MatchString(left) && !word.MatchString(right)
}

// shorten takes out every statement that the harm does not need, last first,
// and the handling of errors where they do not come up.
func (a *attempt) shorten(ctx context.Context, text, out string) (string, string, error) {
	tried := map[string]bool{}
	for {
		progress := false
		for _, less := range shorter(text) {
			if tried[less] {
				continue
			}
			tried[less] = true
			if a.spent() || ctx.Err() != nil {
				return text, out, nil
			}
			got, as, err := a.works(ctx, less)
			if err != nil {
				return "", "", err
			}
			if got != "" {
				text, out, progress = pretty(as), got, true

				break
			}
		}
		if !progress {
			return text, out, nil
		}
	}
}

// shorter lists the ways to make a test one step shorter, the best first.
func shorter(text string) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, reproFile, text, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	off := func(p token.Pos) int { return int(p - file.FileStart) }
	type cut struct {
		from, to int
		with     string
	}
	var cuts []cut
	ast.Inspect(file, func(n ast.Node) bool {
		var list []ast.Stmt
		switch x := n.(type) {
		case *ast.BlockStmt:
			list = x.List
		case *ast.CaseClause:
			list = x.Body
		case *ast.CommClause:
			list = x.Body
		}
		for _, st := range list {
			cuts = append(cuts, cut{off(st.Pos()), off(st.End()), ""})
			if x, ok := st.(*ast.AssignStmt); ok && len(x.Rhs) == 1 && allBlank(x.Lhs) {
				cuts = append(cuts, cut{off(st.Pos()), off(st.End()), text[off(x.Rhs[0].Pos()):off(x.Rhs[0].End())]})
			}
			if x, ok := st.(*ast.IfStmt); ok && x.Init != nil && x.Else == nil {
				with := text[off(x.Init.Pos()):off(x.Init.End())]
				if as, ok := x.Init.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
					with = text[off(as.Rhs[0].Pos()):off(as.Rhs[0].End())]
				}
				cuts = append(cuts, cut{off(st.Pos()), off(st.End()), with})
			}
			if x, ok := st.(*ast.ForStmt); ok && x.Cond == nil && x.Init == nil && len(x.Body.List) > 0 {
				cuts = append(cuts, cut{off(st.Pos()), off(st.End()), text[off(x.Body.List[0].Pos()):off(x.Body.Rbrace)]})
			}
			if x, ok := st.(*ast.RangeStmt); ok && len(x.Body.List) > 0 && x.Key == nil {
				cuts = append(cuts, cut{off(st.Pos()), off(st.End()), text[off(x.Body.List[0].Pos()):off(x.Body.Rbrace)]})
			}
		}

		return true
	})
	slices.SortStableFunc(cuts, func(a, b cut) int { return cmp.Or(cmp.Compare(b.to, a.to), cmp.Compare(a.from, b.from)) })
	out := leaps(text, file, off)
	for _, c := range cuts {
		before := text[:c.from]
		if c.with == "" {
			before = strings.TrimRight(before, " \t\n")
		}
		out = append(out, pretty(before+c.with+text[c.to:]))
	}

	return out
}

// compact drops the empty lines that cutting left in a test.
func compact(text string) string {
	head, body, ok := strings.Cut(text, "\nfunc ")
	if !ok || strings.Contains(body, "`") {
		return text // a line may be part of a string
	}
	lines := slices.DeleteFunc(strings.Split(body, "\n"), func(l string) bool { return strings.TrimSpace(l) == "" })

	return head + "\nfunc " + strings.Join(lines, "\n") + "\n"
}

// leaps drop everything at once that the test's last statement does not seem to
// need: what does not give it a value or, second, does not even mention one.
func leaps(text string, file *ast.File, off func(token.Pos) int) []string {
	fd, ok := file.Decls[len(file.Decls)-1].(*ast.FuncDecl)
	if !ok || fd.Body == nil || len(fd.Body.List) < 3 {
		return nil
	}
	list := fd.Body.List
	last := len(list) - 1
	// The call may come after the method that makes the state.
	for last > 0 && isCall(list[last]) && isCall(list[last-1]) {
		last--
	}
	names := func(n ast.Node, into map[string]bool) {
		ast.Inspect(n, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				into[id.Name] = true
			}

			return true
		})
	}
	var out []string
	for _, mentions := range []bool{false, true} {
		need := map[string]bool{}
		for _, st := range list[last:] {
			names(st, need)
		}
		kept := text[off(list[last].Pos()):off(fd.Body.Rbrace)]
		dropped := false
		for i := last - 1; i >= 0; i-- {
			has := map[string]bool{}
			if as, ok := list[i].(*ast.AssignStmt); ok {
				for _, l := range as.Lhs {
					names(l, has)
				}
			} else if _, decl := list[i].(*ast.DeclStmt); decl || mentions {
				names(list[i], has)
			}
			delete(has, "_")
			if mentions {
				delete(has, "t")
			}
			if !slices.ContainsFunc(slices.Collect(maps.Keys(has)), func(n string) bool { return need[n] }) {
				dropped = true

				continue
			}
			names(list[i], need)
			kept = text[off(list[i].Pos()):off(list[i].End())] + "\n" + kept
		}
		if dropped {
			out = append(out, pretty(text[:off(fd.Body.Lbrace)+1]+"\n"+kept+text[off(fd.Body.Rbrace):]))
		}
	}

	return out
}

func isCall(st ast.Stmt) bool {
	x, ok := st.(*ast.ExprStmt)
	if ok {
		_, ok = x.X.(*ast.CallExpr)
	}

	return ok
}

func allBlank(list []ast.Expr) bool {
	return !slices.ContainsFunc(list, func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)

		return !ok || id.Name != "_"
	})
}

// fromSource adds the call to the function where the value was seen. The harm
// shows in one of tests.
func (a *attempt) fromSource(ctx context.Context, tests []string) (*Repro, error) {
	f := a.f
	probes := slices.Clone(f.probes)
	if f.self != nil && f.Harm.Made != "" {
		probes = append([]probe{*f.self}, probes...)
	}
	for i, p := range probes {
		if i == maxCalls || a.spent() || ctx.Err() != nil {
			break
		}
		at := p.site.fn
		w := newWriter(f.Func.Pkg, importsOf(fileOf(at)))
		var args []string
		for _, g := range p.plan {
			text := ""
			if g.from < 0 {
				text = w.value(g, f.kept)
			} else {
				text = at.Sig.Params().At(g.from).Name()
				if g.spread {
					text += "..."
				}
			}
			args = append(args, text)
		}
		callee, value := "", ""
		if r := at.Sig.Recv(); r != nil {
			value = r.Name() + "."
		}
		if f.Func.Sig.Recv() != nil {
			callee = value
		}
		if len(w.added) > 0 {
			continue // a statement alone would not do
		}
		text := a.read(callee + f.Func.Decl.Name.Name + "(" + strings.Join(args, ", ") + ")")
		cond := p.site.bad
		if f.Harm.Made != "" {
			i := slices.IndexFunc(f.makers, func(m *scan.Func) bool { return m.Name == f.Harm.Made })
			if i < 0 || value == "" || strings.Contains(cond, ";") {
				continue
			}
			cond = "if !" + strings.TrimPrefix(cond, "if ")
			text = value + f.makers[i].Method() + "(" + w.context(f.makers[i]) + ")\n\t" + text
		}
		if len(w.added) > 0 {
			continue
		}
		patch := pretty(cond + " {\n\t" + text + "\n}")
		pos := f.Func.Pkg.Offset(at.Decl.Body.Lbrace) + 1
		src := f.Func.Pkg.Source[at.File]
		changed := map[string]string{at.File: string(slices.Concat(src[:pos], []byte(" "+scan.OneLine(patch)+"; "), src[pos:]))}
		test, out, err := a.narrow(ctx, changed, tests)
		if err != nil {
			return nil, err
		}
		if out == "" {
			continue
		}
		r := &Repro{Patch: patch, In: at.Name, File: at.File, Run: test, Dir: f.host.Dir, Output: out}
		r.Fixed, err = a.fixed(ctx, changed, test)

		return r, err
	}

	return nil, nil
}

// narrow runs tests together and, if they do harm, finds one that does so on its
// own. Without one, it returns a pattern for the fewest it found.
func (a *attempt) narrow(ctx context.Context, files map[string]string, tests []string) (string, string, error) {
	pattern := func(names []string) string {
		if len(names) == 1 {
			return names[0]
		}

		return "(" + strings.Join(names, "|") + ")"
	}
	try := func(names []string) (string, error) {
		out, err := a.run(ctx, files, pattern(names))

		return a.harm(out), err
	}
	out, err := try(tests)
	for err == nil && out != "" && len(tests) > 1 {
		half := len(tests) / 2
		less, got := tests[:half], ""
		if got, err = try(less); err == nil && got == "" {
			less = tests[half:]
			got, err = try(less)
		}
		if got == "" {
			break // it takes tests of both halves
		}
		tests, out = less, got
	}

	return pattern(tests), out, err
}

func pretty(src string) string {
	if out, err := format.Source([]byte(src)); err == nil {
		return string(out)
	}

	return src
}

// fixed reports whether the same run does no harm once the check is added.
func (a *attempt) fixed(ctx context.Context, files map[string]string, test string) (bool, error) {
	f := a.f
	src := f.Func.Pkg.Source[f.Func.File]
	if text, ok := files[f.Func.File]; ok {
		src = []byte(text)
	}
	// Any text put in front of the function was put there on the same line.
	file, err := parser.ParseFile(token.NewFileSet(), f.Func.File, src, parser.SkipObjectResolution)
	if err != nil {
		return false, nil
	}
	var edits []edit
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == f.Func.Decl.Name.Name && fd.Body != nil && recvName(fd) == recvName(f.Func.Decl) {
			at := int(fd.Body.Lbrace - file.FileStart)
			edits = append(edits, edit{f.Func.File, at + 1, at + 1, " " + scan.OneLine(f.Paste.Text) + "; "})
		}
	}
	at := int(file.Name.End() - file.FileStart)
	if len(f.Paste.Imports) > 0 {
		edits = append(edits, edit{f.Func.File, at, at, "; import (" + strings.Join(f.Paste.Imports, "; ") + ")"})
	}
	all := map[string]string{}
	for name, text := range files {
		all[name] = text
	}
	all[f.Func.File] = string(apply(src, f.Func.File, edits))
	out, err := a.run(ctx, all, test)

	return err == nil && !strings.Contains(out, "[build failed]") && !strings.Contains(out, a.culprit()+"("), err
}

func recvName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	t := fd.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

// run runs one test with files in place of, or added to, the module's own.
func (a *attempt) run(ctx context.Context, files map[string]string, test string) (string, error) {
	a.runs++
	replace := map[string]string{}
	for name, text := range files {
		tmp := filepath.Join(a.dir, "f"+strconv.Itoa(len(replace))+".go")
		replace[name] = tmp
		if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
			return "", err
		}
	}
	list, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(a.dir, "overlay.json")
	if err := os.WriteFile(overlay, list, 0o600); err != nil {
		return "", err
	}
	args := []string{
		"test", "-short", "-vet=off", "-count=1", "-gcflags=-e", "-timeout=" + hangsAfter.String(), "-run=^" + test + "$", "-overlay=" + overlay,
	}
	if a.opt.Tags != "" {
		args = append(args, "-tags="+a.opt.Tags)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append(args, a.f.host.PkgPath)...)
	cmd.Dir = a.f.host.ModuleDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil {
		return "", err
	}
	if a.opt.Verbose != nil {
		fmt.Fprintf(a.opt.Verbose, "%s: a test for %s, run %d: %d bytes\n", a.f.host.PkgPath, a.f.Func.Name, a.runs, out.Len())
	}

	return strings.ReplaceAll(out.String(), "%2e", "."), nil
}

// culprit is the candidate as a stack trace names it.
func (a *attempt) culprit() string {
	if n := len(a.f.Harm.Frames); n > 0 {
		name, _, _ := strings.Cut(a.f.Harm.Frames[n-1], "|")

		return name
	}
	// A fatal error leaves no frames to go by.
	f := a.f.Func
	name := f.Pkg.PkgPath + "."
	if r := f.Sig.Recv(); r != nil {
		of, _ := strings.CutSuffix(f.Name, "."+f.Decl.Name.Name)
		if _, pointer := types.Unalias(r.Type()).(*types.Pointer); pointer {
			of = "(*" + of + ")"
		}
		name += of + "."
	}

	return name + f.Decl.Name.Name
}

// harm finds the same harm in what a run printed, and returns it with only the
// frames from where it happened up to the candidate.
func (a *attempt) harm(out string) string {
	h := a.f.Harm
	want := h.Kind + ": " + h.Message
	if h.Kind == "hang" {
		want = "panic: test timed out after"
	}
	if h.Kind == "fatal error" {
		want = "fatal error: " // the runtime words it as the system does
	}
	from := strings.Index(out, want)
	if from < 0 {
		return ""
	}
	lines := strings.Split(out[from:], "\n")
	end := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, a.culprit()+"(") })
	if end < 0 || end+1 >= len(lines) {
		return ""
	}
	first := strings.TrimSpace(strings.Split(lines[0], " [recovered")[0])
	var b strings.Builder
	b.WriteString(first + "\n")
	start := end
	for start > 0 && lines[start-1] != "" && !strings.HasPrefix(lines[start-1], "goroutine ") {
		start--
	}
	for i := start; i <= end; i++ {
		l := lines[i]
		if strings.HasPrefix(l, "\t") || i+1 >= len(lines) || strings.HasPrefix(l, "panic(") || strings.HasPrefix(l, "runtime.") || strings.HasPrefix(l, "testing.") {
			continue
		}
		name := l
		if k := strings.LastIndex(l, "("); k > 0 {
			name = l[:k]
		}
		at, _, _ := strings.Cut(strings.TrimSpace(lines[i+1]), " +0x")
		b.WriteString(name + "(...)\n\t" + a.short(at) + "\n")
	}

	return b.String()
}

// short names a file from the root of the module, or by its last two parts.
func (a *attempt) short(at string) string {
	if rel, err := filepath.Rel(a.f.host.ModuleDir, at); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}

	return path.Join(path.Base(path.Dir(filepath.ToSlash(at))), path.Base(filepath.ToSlash(at)))
}

// writer writes values and types as one file of the module would.
type writer struct {
	pkg   *scan.Package
	names map[string]string // the file's imports, by path
	own   string            // what the file calls pkg, or empty inside it
	added []string          // the imports it lacks
}

func newWriter(p *scan.Package, names map[string]string) *writer {
	return &writer{pkg: p, names: names}
}

func (w *writer) name(p *types.Package) string {
	if n, ok := w.names[p.Path()]; ok {
		if n == "" {
			n = p.Name()
		}

		return n
	}
	w.names[p.Path()] = p.Name()
	w.added = append(w.added, strconv.Quote(p.Path()))

	return p.Name()
}

func (w *writer) spell(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string {
		if p == w.pkg.Types {
			return w.own
		}

		return w.name(p)
	})
}

func (w *writer) context(m *scan.Func) string {
	if !m.NeedsContext() {
		return ""
	}

	return w.name(types.NewPackage("context", "context")) + ".Background()"
}

// value writes an argument that no parameter gave: one that a test passed, or
// one made up.
func (w *writer) value(g arg, kept map[string]string) string {
	v, have := kept[g.id]
	switch _, how := plain(g.typ); {
	case !have:
	case how != "String":
		return v
	case types.Identical(g.typ.Underlying(), types.Typ[types.String]):
		return strconv.Quote(v)
	default:
		return w.spell(g.typ) + "(" + strconv.Quote(v) + ")"
	}
	text := makeUp(g.typ, w.spell)
	for _, p := range []string{"context", "io"} {
		if strings.Contains(text, aliasOf(p)) {
			text = strings.ReplaceAll(text, aliasOf(p), w.name(types.NewPackage(p, p)))
		}
	}
	if strings.HasPrefix(text, "*new(") {
		if _, param := types.Unalias(g.typ).(*types.TypeParam); !param {
			return scan.Zero(g.typ, w.spell(g.typ))
		}
	}

	return text
}

// importsOf maps the paths a file imports to their names there, empty where the
// file gives none.
func importsOf(f *ast.File) map[string]string {
	out := map[string]string{}
	for _, im := range f.Imports {
		name := ""
		if im.Name != nil {
			name = im.Name.Name
		}
		if p, err := strconv.Unquote(im.Path.Value); err == nil && name != "_" && name != "." {
			out[p] = name
		}
	}

	return out
}

func fileOf(f *scan.Func) *ast.File {
	i := slices.IndexFunc(f.Pkg.Syntax, func(x *ast.File) bool { return f.Pkg.Fset.Position(x.Pos()).Filename == f.File })

	return f.Pkg.Syntax[i]
}
