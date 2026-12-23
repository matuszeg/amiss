package scan

import (
	"cmp"
	"go/ast"
	"go/format"
	"go/scanner"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strings"
)

func isNilable(t types.Type) bool {
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Map, *types.Slice, *types.Interface, *types.Signature, *types.Chan:
		return true
	}

	return false
}

// Paste is a sibling's check rewritten for the function that lacks it.
type Paste struct {
	Text string
	// If is the check without its body, on one line.
	If string
	// Imports are the import specs the target's file needs added.
	Imports []string
}

type replacement struct {
	from, to token.Pos
	text     string
}

// PasteInto rewrites g for f: the names of the receiver and parameters, and
// the values it returns.
func (g *Guard) PasteInto(f *Func) (Paste, bool) {
	roots, ok := g.match(f)
	if !ok {
		return Paste{}, false
	}
	var (
		p     = g.Func.Pkg
		info  = p.TypesInfo
		subs  []replacement
		specs []string
	)
	imported := importNames(p, f)
	note := func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			switch obj := info.Uses[id].(type) {
			case *types.PkgName:
				name, have := imported[obj.Imported().Path()]
				if !have {
					name = obj.Name()
					spec := name + ` "` + obj.Imported().Path() + `"`
					if !slices.Contains(specs, spec) {
						specs = append(specs, spec)
					}
				}
				subs = append(subs, replacement{id.Pos(), id.End(), name})
			case *types.Var:
				if r := g.Func.rootOf(info, id); r != noRoot {
					if to, ok := roots[r]; ok {
						subs = append(subs, replacement{id.Pos(), id.End(), f.variable(to).Name()})
					}
				}
			}

			return true
		})
	}

	var b strings.Builder
	b.WriteString("if ")
	if st := g.setup(); st != nil {
		note(st)
		b.WriteString(p.rewrite(st.Pos(), st.End(), subs) + "; ")
	}
	note(g.Cond)
	b.WriteString("(" + p.rewrite(g.Cond.Pos(), g.Cond.End(), subs) + ")")
	head := OneLine(b.String())
	b.Reset()
	b.WriteString("if ")
	if st := g.setup(); st != nil {
		b.WriteString(p.rewrite(st.Pos(), st.End(), subs) + "; ")
	}
	b.WriteString(p.rewrite(g.Cond.Pos(), g.Cond.End(), subs) + " {\n")
	body := g.If.Body.List
	for _, st := range body[:len(body)-1] {
		note(st)
		b.WriteString(p.rewrite(st.Pos(), st.End(), subs) + "\n")
	}
	last := body[len(body)-1]
	ret, isReturn := last.(*ast.ReturnStmt)
	if !isReturn || sameResults(g.Func, f) {
		note(last)
		b.WriteString(p.rewrite(last.Pos(), last.End(), subs))
	} else {
		var values []string
		n := f.Sig.Results().Len()
		for i := range n {
			if i == n-1 && endsInError(f) && endsInError(g.Func) && len(ret.Results) == g.Func.Sig.Results().Len() {
				v := ret.Results[len(ret.Results)-1]
				note(v)
				values = append(values, p.rewrite(v.Pos(), v.End(), subs))
			} else {
				values = append(values, f.zero(i))
			}
		}
		b.WriteString("return " + strings.Join(values, ", "))
	}
	b.WriteString("\n}")

	text := b.String()
	if out, err := format.Source([]byte(text)); err == nil {
		text = string(out)
	}

	return Paste{Text: text, If: head, Imports: specs}, true
}

func (p *Package) rewrite(from, to token.Pos, subs []replacement) string {
	inside := slices.DeleteFunc(slices.Clone(subs), func(s replacement) bool { return s.from < from || s.to > to })
	slices.SortFunc(inside, func(a, b replacement) int { return cmp.Compare(a.from, b.from) })
	var b strings.Builder
	at := from
	for _, s := range slices.Compact(inside) {
		b.WriteString(p.Text(at, s.from) + s.text)
		at = s.to
	}

	return b.String() + p.Text(at, to)
}

func sameResults(a, b *Func) bool {
	return types.Identical(a.Sig.Results(), b.Sig.Results())
}

func endsInError(f *Func) bool {
	n := f.Sig.Results().Len()

	return n > 0 && types.TypeString(f.Sig.Results().At(n-1).Type(), nil) == "error"
}

// ReturnsError reports whether f's last result is an error.
func (f *Func) ReturnsError() bool { return endsInError(f) }

// zero is the text of an empty i-th result.
func (f *Func) zero(i int) string {
	t := f.Sig.Results().At(i).Type()
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return "*new(" + f.resultType(i) + ")"
	}

	return Zero(t, f.resultType(i))
}

// Zero writes the zero value of t, which is spelled as text.
func Zero(t types.Type, text string) string {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsString != 0:
			return `""`
		case u.Info()&types.IsBoolean != 0:
			return "false"
		case u.Info()&types.IsNumeric != 0:
			return "0"
		}

		return "nil"
	case *types.Struct, *types.Array:
		return text + "{}"
	}

	return "nil"
}

// resultType is the text of f's i-th result type, as f's own file spells it.
func (f *Func) resultType(i int) string {
	for _, r := range f.Decl.Type.Results.List {
		i -= max(1, len(r.Names))
		if i < 0 {
			return f.Pkg.Text(r.Type.Pos(), r.Type.End())
		}
	}

	return "error"
}

// importNames maps the paths f's file imports to the names it uses for them.
func importNames(p *Package, f *Func) map[string]string {
	out := map[string]string{}
	for _, file := range p.Syntax {
		if p.Fset.Position(file.Pos()).Filename != f.File {
			continue
		}
		for _, spec := range file.Imports {
			ip := strings.Trim(spec.Path.Value, `"`)
			name := path.Base(ip)
			if spec.Name != nil {
				name = spec.Name.Name
			} else if obj, ok := p.TypesInfo.Implicits[spec].(*types.PkgName); ok {
				name = obj.Name()
			}
			if name != "_" && name != "." {
				out[ip] = name
			}
		}
	}

	return out
}

// OneLine joins Go source onto one line, so that adding it to a file moves no
// other line.
func OneLine(src string) string {
	var (
		s    scanner.Scanner
		b    strings.Builder
		fset = token.NewFileSet()
	)
	s.Init(fset.AddFile("", fset.Base(), len(src)), []byte(src), nil, 0)
	for {
		_, tok, lit := s.Scan()
		switch {
		case tok == token.EOF:
			return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(b.String()), ";"))
		case tok == token.SEMICOLON:
			b.WriteString("; ")
		case lit != "":
			b.WriteString(lit + " ")
		default:
			b.WriteString(tok.String() + " ")
		}
	}
}
