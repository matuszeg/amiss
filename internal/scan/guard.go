package scan

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// maxLead is how many statements into a body a check may start.
const maxLead = 8

// Guard is one early-exit check: a condition on the receiver or a parameter
// that makes the function return or panic at once.
type Guard struct {
	Func *Func
	// Key identifies the same check across functions.
	Key string
	// If is the statement; Cond the part of its condition this check is.
	If   *ast.IfStmt
	Cond ast.Expr
	// Setup is a call whose result the condition tests, when it is a
	// statement of its own: err := s.check().
	Setup *ast.AssignStmt

	about []place
	roots []root
	isOne bool // the condition is that it is one certain value of the package's own
	isNil bool // the condition is that the receiver or parameter is nil
}

// IsNil reports whether the check is only that the receiver or a parameter is
// nil, rather than about the state of a value.
func (g *Guard) IsNil() bool { return g.isNil }

// IsOwn reports whether the check is that the receiver or a parameter is one
// certain value that only the package itself can name.
func (g *Guard) IsOwn() bool { return g.isOne }

func (g *Guard) setup() ast.Stmt {
	if g.Setup != nil {
		return g.Setup
	}

	return g.If.Init
}

// Condition is the check's condition as written in the source.
func (g *Guard) Condition() string {
	p := g.Func.Pkg
	s := p.Text(g.Cond.Pos(), g.Cond.End())
	if st := g.setup(); st != nil {
		s = p.Text(st.Pos(), st.End()) + "; " + s
	}

	return s
}

// guards finds f's early-exit checks.
func (ix *Index) guards(f *Func) {
	list := f.Decl.Body.List
	for i, st := range list {
		if i >= maxLead {
			return
		}
		is, ok := st.(*ast.IfStmt)
		if !ok || is.Else != nil || len(is.Body.List) == 0 || len(is.Body.List) > 3 || !f.leaves(is.Body.List) {
			continue
		}
		init, _ := is.Init.(*ast.AssignStmt)
		if is.Init != nil && init == nil {
			continue
		}
		var before *ast.AssignStmt
		if init == nil && i > 0 {
			if as, ok := list[i-1].(*ast.AssignStmt); ok && f.onlyUses(is.Cond, as) {
				before = as
			}
		}
		conds := []ast.Expr{is.Cond}
		if init == nil && before == nil {
			conds = alternatives(is.Cond)
		}
		for _, c := range conds {
			g := &Guard{Func: f, If: is, Cond: c, Setup: before}
			if ix.describe(g) {
				f.Guards = append(f.Guards, g)
			}
		}
	}
}

// leaves reports whether a block always ends the function.
func (f *Func) leaves(list []ast.Stmt) bool {
	switch last := list[len(list)-1].(type) {
	case *ast.ReturnStmt:
		return len(last.Results) > 0 || f.Sig.Results().Len() == 0
	case *ast.ExprStmt:
		return isPanic(f.Pkg.TypesInfo, last.X)
	}

	return false
}

func isPanic(info *types.Info, e ast.Expr) bool {
	c, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := ast.Unparen(c.Fun).(*ast.Ident)

	return ok && id.Name == "panic" && info.Types[c.Fun].IsBuiltin()
}

// alternatives splits a || b || c.
func alternatives(e ast.Expr) []ast.Expr {
	if b, ok := ast.Unparen(e).(*ast.BinaryExpr); ok && b.Op == token.LOR {
		return append(alternatives(b.X), alternatives(b.Y)...)
	}

	return []ast.Expr{e}
}

// onlyUses reports whether cond is about nothing but the variables as defines.
func (f *Func) onlyUses(cond ast.Expr, as *ast.AssignStmt) bool {
	if as.Tok != token.DEFINE {
		return false
	}
	info := f.Pkg.TypesInfo
	defs := map[types.Object]bool{}
	for _, l := range as.Lhs {
		if id, ok := l.(*ast.Ident); ok && info.Defs[id] != nil {
			defs[info.Defs[id]] = true
		}
	}
	found, only := false, true
	ast.Inspect(cond, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if v, ok := info.Uses[id].(*types.Var); ok {
				found = found || defs[v]
				only = only && defs[v]
			}
		}

		return true
	})

	return found && only
}

// describe fills in the key and subject of g, and reports whether g is a check
// another function could have: one on the receiver or parameters alone, that
// changes nothing.
func (ix *Index) describe(g *Guard) bool {
	f, info := g.Func, g.Func.Pkg.TypesInfo
	own := []ast.Node{g.Cond}
	if st := g.setup(); st != nil {
		own = append([]ast.Node{st}, own...)
	}
	whole := append(slices.Clone(own), g.If.Body)

	locals := map[types.Object]string{}
	if as, ok := g.setup().(*ast.AssignStmt); ok {
		if as.Tok != token.DEFINE || len(as.Rhs) != 1 || len(as.Lhs) != 1 {
			return false
		}
		if _, ok := ast.Unparen(as.Rhs[0]).(*ast.CallExpr); !ok {
			return false
		}
		if id, ok := as.Lhs[0].(*ast.Ident); ok && info.Defs[id] != nil {
			locals[info.Defs[id]] = "result"
		}
	}

	names := map[types.Object]string{}
	ok := true
	for _, n := range whole {
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				ok = false
			case *ast.Ident:
				v, isVar := info.Uses[x].(*types.Var)
				if !isVar || v.IsField() || locals[v] != "" || v.Parent() == v.Pkg().Scope() {
					return true
				}
				if v.Pos() >= g.If.Body.Pos() && v.Pos() < g.If.Body.End() {
					return true
				}
				r := f.rootOf(info, x)
				if r == noRoot {
					ok = false

					return false
				}
				names[v] = f.label(r)
				if !slices.Contains(g.roots, r) {
					g.roots = append(g.roots, r)
				}
			}

			return ok
		})
	}
	if !ok || len(g.roots) == 0 {
		return false
	}

	var key strings.Builder
	for _, n := range own {
		if !ix.harmlessNode(f, n) {
			return false
		}
		key.WriteString(render(info, n, names, locals) + ";")
		ix.subjects(f, n, g)
	}
	if len(g.about) == 0 {
		return false
	}
	slices.Sort(g.roots)
	if b, isBin := ast.Unparen(g.Cond).(*ast.BinaryExpr); isBin && b.Op == token.EQL {
		value, other := b.X, b.Y
		if info.Types[value].IsNil() {
			value, other = other, value
		}
		p, isPlace := f.placeOf(info, value)
		if !isPlace {
			value, other = other, value
			p, _ = f.placeOf(info, value)
		}
		itself := p.path == "" && len(g.about) == 1 && g.about[0] == p
		g.isNil = info.Types[other].IsNil() && itself
		if id, ok := ast.Unparen(other).(*ast.Ident); ok && itself {
			v, isVar := info.Uses[id].(*types.Var)
			g.isOne = isVar && v.Parent() == f.Pkg.Types.Scope() && !v.Exported()
		}
	}
	g.Key = f.scope(g.roots) + " " + key.String()

	return true
}

// label names a receiver or parameter in a way that is the same in every
// function the check could apply to. A parameter of a type this module defines
// is known by its type; any other also by its name, because two strings are
// rarely the same thing.
func (f *Func) label(r root) string {
	v := f.variable(r)
	if r == recvRoot {
		return "<receiver>"
	}
	t := types.TypeString(v.Type(), nil)
	if n := named(v.Type()); n != nil && n.Obj().Pkg() != nil && inModule(f.Pkg, n.Obj().Pkg().Path()) &&
		f.paramsOf(v.Type()) == 1 {
		return "<" + t + ">"
	}

	return "<" + v.Name() + " " + t + ">"
}

func (f *Func) paramsOf(t types.Type) int {
	n := 0
	for v := range f.Sig.Params().Variables() {
		if types.Identical(v.Type(), t) {
			n++
		}
	}

	return n
}

// scope is the receiver type when the check involves the receiver.
func (f *Func) scope(roots []root) string {
	if slices.Contains(roots, recvRoot) {
		return typeName(f)
	}

	return ""
}

func typeName(f *Func) string {
	if r := f.Sig.Recv(); r != nil {
		if n := named(r.Type()); n != nil {
			return n.Obj().Name()
		}
	}

	return ""
}

// harmlessNode reports whether evaluating n changes nothing.
func (ix *Index) harmlessNode(f *Func, n ast.Node) bool {
	info := f.Pkg.TypesInfo
	ok := true
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.UnaryExpr:
			ok = ok && x.Op != token.ARROW
		case *ast.CallExpr:
			if tv := info.Types[x.Fun]; tv.IsType() || tv.IsBuiltin() {
				return true
			}
			fn := callee(info, x)
			switch {
			case fn == nil:
				ok = false
			case fn.Pkg() == nil || harmless(fn):
			case !f.inModule(fn):
				ok = false
			default:
				ok = ok && ix.harmlessFunc(fn.FullName())
			}
		}

		return ok
	})

	return ok
}

// subjects adds the places n decides on, looking into the helpers it calls.
func (ix *Index) subjects(f *Func, n ast.Node, g *Guard) {
	info := f.Pkg.TypesInfo
	add := func(p place) {
		if !slices.Contains(g.about, p) {
			g.about = append(g.about, p)
		}
	}
	ast.Inspect(n, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if fn := callee(info, c); fn != nil && fn.Pkg() != nil && f.inModule(fn) {
				sel, _ := ast.Unparen(c.Fun).(*ast.SelectorExpr)
				args := map[root]place{}
				if sel != nil && fn.Signature().Recv() != nil {
					if p, ok := f.placeOf(info, sel.X); ok {
						args[recvRoot] = p
					}
				}
				for i, a := range c.Args {
					if p, ok := f.placeOf(info, a); ok {
						args[root(i)] = p
					}
				}
				for _, p := range ix.testsOf(fn.FullName()) {
					if q, ok := translate(p, args); ok {
						add(q)
					}
				}

				return false
			}
		}
		if e, ok := n.(ast.Expr); ok {
			if p, ok := f.placeOf(info, e); ok {
				add(p)

				return false
			}
		}

		return true
	})
}

// translate moves a callee's place into its caller.
func translate(p place, args map[root]place) (place, bool) {
	q, ok := args[p.root]
	if !ok {
		return place{}, false
	}
	switch {
	case p.path == "":
	case q.path == "":
		q.path = p.path
	default:
		q.path += "." + p.path
	}

	return q, true
}

// IfText is the check as an if statement on one line, without its body.
func (g *Guard) IfText() string {
	p := g.Func.Pkg
	text := "if "
	if st := g.setup(); st != nil {
		text += OneLine(p.Text(st.Pos(), st.End())) + "; "
	}

	return text + "(" + OneLine(p.Text(g.Cond.Pos(), g.Cond.End())) + ")"
}

// Roots maps g's receiver and parameters to f's counterparts, by index, with
// -1 for the receiver.
func (g *Guard) Roots(f *Func) map[int]int {
	roots, ok := g.match(f)
	if !ok {
		return nil
	}
	out := map[int]int{}
	for a, b := range roots {
		out[int(a)] = int(b)
	}

	return out
}

// Exits reports whether running f can end or damage more than the test
// process: the tool does not call such a function itself.
func (ix *Index) Exits(f *Func) string {
	seen := map[string]bool{}
	var visit func(f *Func) string
	visit = func(f *Func) string {
		if f == nil || seen[f.ID] {
			return ""
		}
		seen[f.ID] = true
		found := ""
		ast.Inspect(f.Decl.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && found == "" {
				if fn := callee(f.Pkg.TypesInfo, c); fn != nil && fn.Pkg() != nil {
					switch name := fn.FullName(); name {
					case "os.Exit", "os.RemoveAll", "os.Remove", "syscall.Kill", "syscall.Exec", "os/exec.Command",
						"os/exec.CommandContext", "(*os.Process).Kill", "(*os.Process).Signal":
						found = name
					default:
						found = visit(ix.funcs[name])
					}
				}
			}

			return found == ""
		})

		return found
	}

	return visit(f)
}
