package scan

import (
	"go/types"
	"slices"
	"strings"
)

// Users lists the packages, at most n, whose tests may reach p from outside:
// they import it, or their tests do. The ones whose tests import it come first.
func (ix *Index) Users(p *Package, n int) []*Package {
	var direct, others []*Package
	for _, q := range ix.pkgs {
		switch {
		case q == p || len(q.testImports) == 0:
		case q.testImports[p.PkgPath]:
			direct = append(direct, q)
		case q.Imports[p.PkgPath] != nil:
			others = append(others, q)
		}
	}
	out := append(direct, others...)

	return out[:min(n, len(out))]
}

// Makers lists the methods, at most n, that may bring a receiver into the state
// c is about: anyone can call them without arguments, and they write what the
// check reads. Whether they do bring it there shows when they run.
func (ix *Index) Makers(c *Candidate, n int) []*Func {
	var out []*Func
	if c.Cause != nil {
		out = slices.DeleteFunc(slices.Clone(c.Cause.By), func(f *Func) bool { return !f.canMake() })
	} else {
		out = ix.makersOf(c.Siblings[0])
	}

	return out[:min(n, len(out))]
}

func (f *Func) canMake() bool {
	_, pointer := types.Unalias(f.Sig.Recv().Type()).(*types.Pointer)

	return pointer && f.Exposed() && f.noArguments()
}

// makersOf lists the methods that may make g's check true, most likely first.
func (ix *Index) makersOf(g *Guard) []*Func {
	if !slices.Equal(g.roots, []root{recvRoot}) || g.isNil {
		return nil
	}
	if _, pointer := types.Unalias(g.Func.Sig.Recv().Type()).(*types.Pointer); !pointer {
		return nil
	}
	var sure, maybe []*Func
	for _, f := range g.Func.Pkg.Funcs {
		if f.Sig.Recv() == nil || typeName(f) != typeName(g.Func) || !f.canMake() {
			continue
		}
		switch v := ix.leaves(f, g, map[*Func]bool{}); v {
		case makesTrue:
			sure = append(sure, f)
		case writesIt:
			maybe = append(maybe, f)
		}
	}

	return append(sure, maybe...)
}

func (f *Func) noArguments() bool {
	p := f.Sig.Params()

	return p.Len() == 0 || p.Len() == 1 && types.TypeString(p.At(0).Type(), nil) == "context.Context"
}

type effect int

const (
	noWrite effect = iota
	writesIt
	makesTrue
)

// leaves tells what f, or a method it calls on its own receiver, does to the
// state g's check is about.
func (ix *Index) leaves(f *Func, g *Guard, seen map[*Func]bool) effect {
	seen[f] = true
	out := noWrite
	for p, v := range f.writes {
		for _, a := range g.about {
			if a.covers(p) || p.covers(a) {
				out = max(out, writesIt)
				if g.trueAfter(f, v) {
					out = makesTrue
				}
			}
		}
	}
	for _, c := range f.calls {
		to := ix.funcs[c.callee]
		if on, ok := c.args[recvRoot]; ok && on == (place{root: recvRoot}) && to != nil && !seen[to] {
			out = max(out, ix.leaves(to, g, seen))
		}
	}

	return out
}

// Method is the name to call f by on a value of its receiver type.
func (f *Func) Method() string { return f.Name[strings.LastIndex(f.Name, ".")+1:] }

// NeedsContext reports whether f, which takes no other argument, wants one.
func (f *Func) NeedsContext() bool { return f.Sig.Params().Len() == 1 }
