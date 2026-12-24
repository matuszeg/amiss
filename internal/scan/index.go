package scan

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// maxDepth bounds how deep a chain of fields is followed through calls.
const maxDepth = 4

// Index holds what is known about every function across calls.
type Index struct {
	funcs   map[string]*Func
	tests   map[string]map[place]bool
	uses    map[string]map[place]bool
	reads   map[string]map[place]bool
	nils    map[string]map[place]bool
	effects map[string]bool
	callers map[string][]*Func
	pkgs    []*Package
}

// NewIndex reads the functions of pkgs and finds their checks.
func NewIndex(pkgs []*Package) *Index {
	ix := &Index{
		funcs: map[string]*Func{}, tests: map[string]map[place]bool{}, uses: map[string]map[place]bool{},
		reads: map[string]map[place]bool{}, nils: map[string]map[place]bool{},
		effects: map[string]bool{}, callers: map[string][]*Func{}, pkgs: pkgs,
	}
	var all []*Func
	for _, p := range pkgs {
		collect(p)
		all = append(all, p.Funcs...)
	}
	for _, f := range all {
		ix.funcs[f.ID] = f
		ix.tests[f.ID] = maps.Clone(f.tests)
		ix.uses[f.ID] = maps.Clone(f.uses)
		ix.reads[f.ID] = maps.Clone(f.reads)
		ix.nils[f.ID] = maps.Clone(f.nils)
		ix.effects[f.ID] = f.effects
	}
	for _, f := range all {
		for _, c := range f.calls {
			if !slices.Contains(ix.callers[c.callee], f) {
				ix.callers[c.callee] = append(ix.callers[c.callee], f)
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, f := range all {
			for _, c := range f.calls {
				changed = carry(ix.tests[c.callee], ix.tests[f.ID], c.args) || changed
				changed = carry(ix.uses[c.callee], ix.uses[f.ID], c.args) || changed
				changed = carry(ix.reads[c.callee], ix.reads[f.ID], c.args) || changed
				changed = ix.carryNils(f, c) || changed
				if known := ix.funcs[c.callee]; !ix.effects[f.ID] && (known == nil || ix.effects[c.callee]) {
					ix.effects[f.ID] = true
					changed = true
				}
			}
		}
	}
	for _, f := range all {
		ix.guards(f)
	}

	return ix
}

func carry(from, to map[place]bool, args map[root]place) bool {
	changed := false
	for _, p := range sorted(from) {
		q, ok := translate(p, args)
		if ok && !to[q] && strings.Count(q.path, ".") < maxDepth {
			to[q] = true
			changed = true
		}
	}

	return changed
}

// carryNils adds what a call leaves nil, unless the caller itself sets it.
func (ix *Index) carryNils(f *Func, c call) bool {
	from := map[place]bool{}
	for p := range ix.nils[c.callee] {
		if q, ok := translate(p, c.args); ok && p.path != "" && !f.sets[q] {
			from[p] = true
		}
	}

	return carry(from, ix.nils[f.ID], c.args)
}

func sorted(set map[place]bool) []place {
	return slices.SortedFunc(maps.Keys(set), func(a, b place) int {
		if a.root != b.root {
			return int(a.root - b.root)
		}

		return strings.Compare(a.path, b.path)
	})
}

func (ix *Index) testsOf(id string) []place { return sorted(ix.tests[id]) }

func (ix *Index) harmlessFunc(id string) bool { return ix.funcs[id] != nil && !ix.effects[id] }

// CallersCheck is the doubt that settles a candidate: nobody can call the
// function in the bad state, so running it there would prove nothing.
const CallersCheck = "nothing calls it without checking first"

// CallersOwn is the doubt that remains when a caller hands over a value of its
// own: the source does not show whether that value can be in the bad state.
const CallersOwn = "its callers make the value themselves, and may never make it in that state"

// Candidate is a function without a check that its siblings have.
type Candidate struct {
	Func *Func
	// Siblings have the check, in source order.
	Siblings []*Guard
	// Cause is set instead when no siblings are needed to see that the
	// function can meet a state it does not reckon with.
	Cause *Cause
	// Lacking is how many sibling functions, this one included, lack it.
	Lacking int
	// Outvoted is set when more functions lack the check than Options allow. Only
	// a crash can then show that it is missing.
	Outvoted bool
	// Doubt says why the source alone makes this a weak candidate. Only
	// running the function can turn a weak candidate into a finding.
	Doubt string
}

// Options tune which functions become candidates.
type Options struct {
	MinSiblings int     // functions that must have the check
	MinShare    float64 // share of the functions that must have it
}

type family struct {
	key  string
	have []*Guard
}

// Candidates lists the functions of p that lack a check most of their siblings
// have, and those that use what a method sets to nil.
func (ix *Index) Candidates(p *Package, opt Options) []*Candidate {
	out := slices.DeleteFunc(ix.uncheckedFuncs(p, opt), func(c *Candidate) bool { return c.Outvoted })

	return append(out, ix.caused(p, opt.MinSiblings)...)
}

// Outvoted lists the functions of p that lack a check enough others have, but
// that even more lack.
func (ix *Index) Outvoted(p *Package, opt Options) []*Candidate {
	return slices.DeleteFunc(ix.uncheckedFuncs(p, opt), func(c *Candidate) bool { return !c.Outvoted })
}

// uncheckedFuncs lists the functions of p that lack a check that at least
// opt.MinSiblings others have.
func (ix *Index) uncheckedFuncs(p *Package, opt Options) []*Candidate {
	families := map[string]*family{}
	var order []*family
	for _, f := range p.Funcs {
		seen := map[string]bool{}
		for _, g := range f.Guards {
			if seen[g.Key] {
				continue
			}
			seen[g.Key] = true
			fam := families[g.Key]
			if fam == nil {
				fam = &family{key: g.Key}
				families[g.Key] = fam
				order = append(order, fam)
			}
			fam.have = append(fam.have, g)
		}
	}
	var out []*Candidate
	for _, fam := range order {
		if len(fam.have) >= opt.MinSiblings {
			out = append(out, ix.lacking(p, fam, opt)...)
		}
	}

	return out
}

// Key identifies the check, or the cause, across functions.
func (c *Candidate) Key() string {
	if c.Cause != nil {
		return c.Cause.Type + "." + c.Cause.Field
	}

	return c.Siblings[0].Key
}

// Check is the condition the function does not check, as source text.
func (c *Candidate) Check() string {
	if c.Cause != nil {
		return c.Cause.Cond(c.Func)
	}

	return c.Siblings[0].Condition()
}

func (ix *Index) lacking(p *Package, fam *family, opt Options) []*Candidate {
	first := fam.have[0]
	guarded := map[*Func]bool{}
	for _, g := range fam.have {
		guarded[g.Func] = true
	}
	shared := ix.shared(fam)
	var out []*Candidate
	for _, f := range p.Funcs {
		if guarded[f] || f.forSorting() {
			continue
		}
		roots, ok := first.match(f)
		if !ok {
			continue
		}
		about := make([]place, 0, len(first.about))
		for _, a := range first.about {
			about = append(about, place{root: roots[a.root], path: a.path})
		}
		if overlaps(f.tests, about) || !ix.touches(f, roots) {
			continue
		}
		c := &Candidate{Func: f, Siblings: fam.have}
		reach := ix.entry(f, about)
		switch {
		case reach == never:
			c.Doubt = CallersCheck
		case overlaps(ix.tests[f.ID], about):
			c.Doubt = "a function it calls looks at the same state"
		case ix.writes(f, about, first):
			c.Doubt = "it sets the state the check is about"
		case !first.isNil && !overlaps(ix.uses[f.ID], about) && !ix.sharesUse(f, roots, shared):
			c.Doubt = "it does not use what the check protects"
		case reach == perhaps:
			c.Doubt = CallersOwn
		}
		out = append(out, c)
	}
	// A helper that only the package can call may leave the check to its
	// callers, so it says nothing about what the others should do.
	peers := 0
	for _, c := range out {
		if c.Doubt == "" && c.Func.Exposed() {
			peers++
		}
	}
	for _, c := range out {
		switch {
		case c.Doubt != "":
			c.Lacking = len(out)
		case c.Func.Exposed():
			c.Lacking = peers
		default:
			c.Lacking = peers + 1
		}
		c.Outvoted = float64(len(fam.have)) < opt.MinShare*float64(len(fam.have)+c.Lacking)
	}

	return out
}

// forSorting reports whether f is one of the methods package sort or
// container/heap calls, which never happens with an index out of range.
func (f *Func) forSorting() bool {
	switch f.Decl.Name.Name {
	case "Len", "Less", "Swap", "Push", "Pop":
	default:
		return false
	}
	r := f.Sig.Recv()
	if r == nil || named(r.Type()) == nil {
		return false
	}
	set := types.NewMethodSet(types.NewPointer(named(r.Type())))

	return set.Lookup(f.Pkg.Types, "Len") != nil && set.Lookup(f.Pkg.Types, "Less") != nil &&
		set.Lookup(f.Pkg.Types, "Swap") != nil
}

// match finds f's counterparts of the values g's check reads.
func (g *Guard) match(f *Func) (map[root]root, bool) {
	roots := map[root]root{}
	for _, r := range g.roots {
		from := g.Func.variable(r)
		if r == recvRoot {
			to := f.Sig.Recv()
			if !usable(to) || typeName(f) != typeName(g.Func) || g.isNil && !isNilable(to.Type()) {
				return nil, false
			}
			roots[r] = r

			continue
		}
		found := false
		label := g.Func.label(r)
		for i := range f.Sig.Params().Len() {
			to := f.Sig.Params().At(i)
			if usable(to) && f.label(root(i)) == label {
				roots[r], found = root(i), true

				break
			}
		}
		if !found || !usable(from) {
			return nil, false
		}
	}

	return roots, true
}

func overlaps(set map[place]bool, about []place) bool {
	for p := range set {
		for _, a := range about {
			if a.covers(p) {
				return true
			}
		}
	}

	return false
}

// touches reports whether f does anything with the values the check reads.
func (ix *Index) touches(f *Func, roots map[root]root) bool {
	for p := range f.uses {
		for _, r := range roots {
			if p.root == r {
				return true
			}
		}
	}

	return false
}

// shared lists the places at least half of the guarded functions use besides
// the ones they check: what the check protects.
func (ix *Index) shared(fam *family) map[place]bool {
	count := map[place]int{}
	for _, g := range fam.have {
		back := g.toFirst(fam.have[0])
		for p := range ix.uses[g.Func.ID] {
			if r, ok := back[p.root]; ok && p.path != "" {
				count[place{root: r, path: p.path}]++
			}
		}
	}
	out := map[place]bool{}
	for p, n := range count {
		if n >= 2 && n*2 >= len(fam.have) && !overlaps(map[place]bool{p: true}, fam.have[0].about) {
			out[p] = true
		}
	}

	return out
}

func (g *Guard) toFirst(first *Guard) map[root]root {
	back := map[root]root{}
	for _, r := range g.roots {
		for _, q := range first.roots {
			if g.Func.label(r) == first.Func.label(q) {
				back[r] = q
			}
		}
	}

	return back
}

func (ix *Index) sharesUse(f *Func, roots map[root]root, shared map[place]bool) bool {
	for p := range shared {
		want := place{root: roots[p.root], path: p.path}
		for q := range ix.uses[f.ID] {
			if want.covers(q) || q.path != "" && q.covers(want) {
				return true
			}
		}
	}

	return false
}

// writes reports whether f stores to the state the check is about, unless the
// store is what makes the check true: a second Close needs the check, an Open
// does not.
func (ix *Index) writes(f *Func, about []place, g *Guard) bool {
	for p, v := range f.writes {
		for _, a := range about {
			if a.covers(p) && !g.trueAfter(f, v) {
				return true
			}
		}
	}

	return false
}

func (g *Guard) trueAfter(f *Func, v ast.Expr) bool {
	if v == nil {
		return false
	}
	tv := f.Pkg.TypesInfo.Types[v]
	cond := ast.Unparen(g.Cond)
	if b, ok := cond.(*ast.BinaryExpr); ok {
		return b.Op == token.EQL && tv.IsNil() && g.Func.Pkg.TypesInfo.Types[b.Y].IsNil()
	}
	want := true
	if u, ok := cond.(*ast.UnaryExpr); ok && u.Op == token.NOT {
		want = false
	}

	return tv.Value != nil && tv.Value.Kind() == constant.Bool && constant.BoolVal(tv.Value) == want
}

// reach is whether a function can be called in the bad state.
type reach int

const (
	never reach = iota
	perhaps
	surely
)

// entry reports whether f can be reached without anyone having looked at the
// state first. Users of a library can call whatever it exports; elsewhere the
// callers are all in the module.
func (ix *Index) entry(f *Func, about []place) reach {
	if f.Exposed() && f.Pkg.Name != "main" && !strings.Contains(f.Pkg.PkgPath+"/", "/internal/") {
		return surely
	}

	return ix.unchecked(f, about, map[*Func]bool{})
}

// Exposed reports whether code outside the package can name f: it is exported,
// and so is its type, or an interface that the type implements has it.
func (f *Func) Exposed() bool {
	r := f.Sig.Recv()
	if !f.exported || r == nil {
		return f.exported
	}
	n := named(r.Type())
	if n == nil || n.Obj().Exported() {
		return true
	}
	scopes := []*types.Scope{types.Universe, f.Pkg.Types.Scope()}
	for _, im := range f.Pkg.Types.Imports() {
		scopes = append(scopes, im.Scope())
	}
	for _, s := range scopes {
		for _, name := range s.Names() {
			obj, ok := s.Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			iface, ok := obj.Type().Underlying().(*types.Interface)
			if ok && iface.IsMethodSet() && types.Implements(types.NewPointer(n), iface) &&
				types.NewMethodSet(iface).Lookup(nil, f.Decl.Name.Name) != nil {
				return true
			}
		}
	}

	return false
}

func (ix *Index) unchecked(f *Func, about []place, seen map[*Func]bool) reach {
	callers := ix.callers[f.ID]
	if len(callers) == 0 {
		// Reached through an interface or a function value, if at all.
		if f.Exposed() || f.Pkg.Name == "main" {
			return surely
		}

		return never
	}
	seen[f] = true
	most := never
	for _, c := range callers {
		if seen[c] {
			continue
		}
		up := []place{}
		for _, cl := range c.calls {
			if cl.callee != f.ID {
				continue
			}
			for _, a := range about {
				if q, ok := translate(a, cl.args); ok {
					up = append(up, q)
				}
			}
		}
		if len(up) == 0 {
			// The value is the caller's own; whether it can be in the bad
			// state there is not visible.
			most = perhaps

			continue
		}
		if overlaps(ix.tests[c.ID], up) {
			continue
		}
		if c.Exposed() {
			return surely
		}
		most = max(most, ix.unchecked(c, up, seen))
	}

	return most
}
