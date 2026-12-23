package scan

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

// render writes n as text that is equal for equal checks: names replaced, the
// spacing gone, nil on the right.
func render(info *types.Info, n ast.Node, names, locals map[types.Object]string) string {
	var (
		b     strings.Builder
		write func(n ast.Node)
	)
	list := func(es []ast.Expr) {
		for i, e := range es {
			if i > 0 {
				b.WriteByte(',')
			}
			write(e)
		}
	}
	write = func(n ast.Node) {
		switch x := n.(type) {
		case *ast.Ident:
			obj := info.ObjectOf(x)
			switch pkg, isPkg := obj.(*types.PkgName); {
			case names[obj] != "":
				b.WriteString(names[obj])
			case locals[obj] != "":
				b.WriteString(locals[obj])
			case isPkg:
				b.WriteString(pkg.Imported().Path())
			default:
				b.WriteString(x.Name)
			}
		case *ast.ParenExpr:
			write(x.X)
		case *ast.BinaryExpr:
			l, r := x.X, x.Y
			if (x.Op == token.EQL || x.Op == token.NEQ) && info.Types[l].IsNil() {
				l, r = r, l
			}
			b.WriteByte('(')
			write(l)
			b.WriteString(x.Op.String())
			write(r)
			b.WriteByte(')')
		case *ast.UnaryExpr:
			b.WriteString(x.Op.String())
			write(x.X)
		case *ast.StarExpr:
			b.WriteByte('*')
			write(x.X)
		case *ast.SelectorExpr:
			write(x.X)
			b.WriteString("." + x.Sel.Name)
		case *ast.CallExpr:
			write(x.Fun)
			b.WriteByte('(')
			list(x.Args)
			b.WriteByte(')')
		case *ast.IndexExpr:
			write(x.X)
			b.WriteByte('[')
			write(x.Index)
			b.WriteByte(']')
		case *ast.AssignStmt:
			list(x.Lhs)
			b.WriteString(x.Tok.String())
			list(x.Rhs)
		case *ast.BasicLit:
			b.WriteString(x.Value)
		case ast.Expr:
			b.WriteString(types.ExprString(x))
		}
	}
	write(n)

	return b.String()
}
