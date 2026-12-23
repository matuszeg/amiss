package scan

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// collect lists a package's functions with what each body does.
func collect(p *Package) {
	for _, file := range p.Syntax {
		if ast.IsGenerated(file) {
			continue
		}
		for _, d := range file.Decls {
			decl, ok := d.(*ast.FuncDecl)
			if !ok || decl.Body == nil || len(decl.Body.List) == 0 {
				continue
			}
			obj, ok := p.TypesInfo.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			pos := p.Fset.Position(decl.Pos())
			f := &Func{
				ID: obj.FullName(), Name: decl.Name.Name, Pkg: p, File: pos.Filename, Line: pos.Line,
				Decl: decl, Sig: obj.Signature(), exported: decl.Name.IsExported(),
				uses: map[place]bool{}, tests: map[place]bool{}, writes: map[place]ast.Expr{},
				reads: map[place]bool{}, nils: map[place]bool{}, sets: map[place]bool{}, nilTests: map[place]bool{},
			}
			if r := f.Sig.Recv(); r != nil {
				if n := named(r.Type()); n != nil {
					f.Name = n.Obj().Name() + "." + f.Name
				}
			}
			f.read()
			p.Funcs = append(p.Funcs, f)
		}
	}
}

// read fills in what the body uses, decides on, writes and calls.
func (f *Func) read() {
	info := f.Pkg.TypesInfo
	stored := map[ast.Expr]bool{} // targets of plain stores, which are not reads
	compared := map[ast.Expr]bool{}
	var visit func(n ast.Node, deciding bool)
	children := func(n ast.Node, deciding bool) {
		ast.Inspect(n, func(c ast.Node) bool {
			if c == n || c == nil {
				return c == n
			}
			visit(c, deciding)

			return false
		})
	}
	visit = func(n ast.Node, deciding bool) {
		if e, ok := n.(ast.Expr); ok {
			if p, ok := f.placeOf(info, e); ok {
				f.uses[p] = true
				if !stored[e] && !compared[e] {
					f.reads[p] = true
				}
				if i := strings.LastIndex(p.path, "."); stored[e] && i > 0 {
					f.reads[place{p.root, p.path[:i]}] = true
				}
				if !stored[e] && (deciding || isFlag(info.TypeOf(e))) {
					f.tests[p] = true
				}

				return
			}
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				p, ok := f.placeOf(info, l)
				if !ok {
					if !localTarget(info, f, l) {
						f.effects = true
					}

					continue
				}
				if p.path != "" || p.root == recvRoot {
					f.effects = true
				}
				// A store through a pointer leaves the pointer as it is.
				if _, deref := ast.Unparen(l).(*ast.StarExpr); deref || x.Tok != token.ASSIGN {
					continue
				}
				stored[l] = true
				f.writes[p] = nil
				if len(x.Lhs) == len(x.Rhs) {
					f.writes[p] = x.Rhs[i]
				}
				delete(f.nils, p)
				delete(f.sets, p)
				if v := f.writes[p]; v != nil && info.Types[v].IsNil() {
					f.nils[p] = true
				} else {
					f.sets[p] = true
				}
			}
			children(x, false)
		case *ast.IncDecStmt:
			f.effects = f.effects || !localTarget(info, f, x.X)
			children(x, false)
		case *ast.GoStmt, *ast.SendStmt, *ast.SelectStmt:
			f.effects = true
			children(x, false)
		case *ast.IfStmt:
			if x.Init != nil {
				visit(x.Init, false)
			}
			visit(x.Cond, true)
			visit(x.Body, false)
			if x.Else != nil {
				visit(x.Else, false)
			}
		case *ast.ForStmt:
			for _, s := range []ast.Stmt{x.Init, x.Post} {
				if s != nil {
					visit(s, false)
				}
			}
			if x.Cond != nil {
				visit(x.Cond, true)
			}
			visit(x.Body, false)
		case *ast.SwitchStmt:
			if x.Init != nil {
				visit(x.Init, false)
			}
			if x.Tag != nil {
				visit(x.Tag, true)
			}
			visit(x.Body, false)
		case *ast.CaseClause:
			for _, e := range x.List {
				visit(e, true)
			}
			for _, s := range x.Body {
				visit(s, false)
			}
		case *ast.TypeSwitchStmt:
			visit(x.Assign, true)
			if x.Init != nil {
				visit(x.Init, false)
			}
			visit(x.Body, false)
		case *ast.BinaryExpr:
			for e, other := range map[ast.Expr]ast.Expr{x.X: x.Y, x.Y: x.X} {
				if p, ok := f.placeOf(info, e); ok && info.Types[other].IsNil() {
					f.nilTests[p] = true
					compared[e] = true
				}
			}
			switch x.Op {
			case token.LAND, token.LOR, token.EQL, token.NEQ, token.LSS, token.GTR, token.LEQ, token.GEQ:
				deciding = true
			}
			children(x, deciding)
		case *ast.CallExpr:
			f.call(x, stored)
			children(x, deciding)
		case *ast.SelectorExpr:
			visit(x.X, deciding)
		case *ast.KeyValueExpr:
			if _, ok := x.Key.(*ast.Ident); !ok {
				visit(x.Key, false)
			}
			visit(x.Value, false)
		default:
			children(n, deciding)
		}
	}
	visit(f.Decl.Body, false)
}

// call records a call, and whether it changes anything we cannot see into.
func (f *Func) call(c *ast.CallExpr, stored map[ast.Expr]bool) {
	info := f.Pkg.TypesInfo
	if tv, ok := info.Types[c.Fun]; ok && (tv.IsType() || tv.IsBuiltin()) {
		if id, ok := ast.Unparen(c.Fun).(*ast.Ident); ok {
			switch id.Name {
			case "close", "delete", "clear", "copy", "print", "println":
				f.effects = f.effects || tv.IsBuiltin()
			}
		}

		return
	}
	fn := callee(info, c)
	if fn == nil || fn.Pkg() == nil {
		// errors' Error method is the only call without a package.
		f.effects = f.effects || fn == nil

		return
	}
	sel, _ := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if fn.Pkg().Path() == "sync/atomic" && strings.HasPrefix(fn.Name(), "Store") {
		target := ast.Expr(nil)
		switch {
		case fn.Signature().Recv() != nil && sel != nil:
			target = sel.X
		case len(c.Args) > 0:
			target = c.Args[0]
		}
		if p, ok := f.placeOf(info, target); ok && target != nil {
			stored[target] = true
			f.writes[p] = c.Args[len(c.Args)-1]
		}
	}
	if !harmless(fn) {
		// Whether a function of this module is harmless is decided later,
		// from its own body.
		if !f.inModule(fn) {
			f.effects = true
		}
	}
	if !f.inModule(fn) {
		return
	}
	out := call{callee: fn.FullName(), args: map[root]place{}}
	if fn.Signature().Recv() != nil && sel != nil {
		if p, ok := f.placeOf(info, sel.X); ok {
			out.args[recvRoot] = p
		}
	}
	for i, a := range c.Args {
		if p, ok := f.placeOf(info, a); ok && i < fn.Signature().Params().Len() {
			out.args[root(i)] = p
		}
	}
	f.calls = append(f.calls, out)
}

func (f *Func) inModule(fn *types.Func) bool {
	return inModule(f.Pkg, fn.Pkg().Path())
}

func inModule(p *Package, path string) bool {
	return path == p.Module.Path || strings.HasPrefix(path, p.Module.Path+"/")
}

// harmless lists the calls outside the module that a check may make.
func harmless(fn *types.Func) bool {
	switch fn.Pkg().Path() {
	case "errors", "strings", "bytes", "unicode", "unicode/utf8", "math", "slices", "maps", "cmp":
		return true
	case "fmt":
		return fn.Name() == "Errorf" || strings.HasPrefix(fn.Name(), "Sprint")
	case "sync":
		return strings.HasSuffix(fn.Name(), "Lock")
	case "sync/atomic":
		return strings.HasPrefix(fn.Name(), "Load")
	case "time":
		return fn.Name() == "IsZero"
	}

	return false
}

// localTarget reports whether assigning to e changes only a local variable.
func localTarget(info *types.Info, f *Func, e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	if !ok {
		return false
	}
	if id.Name == "_" {
		return true
	}
	obj := info.ObjectOf(id)

	return obj != nil && obj.Pos() >= f.Decl.Pos() && obj.Pos() < f.Decl.End()
}

// isFlag reports whether a value of type t exists to be decided on, so that
// any read of it counts as a check.
func isFlag(t types.Type) bool {
	if t == nil {
		return false
	}
	if b, ok := t.Underlying().(*types.Basic); ok {
		return b.Info()&types.IsBoolean != 0
	}
	n := named(t)
	if n == nil {
		return false
	}
	if n.Obj().Pkg() == nil {
		return n.Obj().Name() == "error"
	}

	return n.Obj().Pkg().Path() == "sync/atomic"
}
