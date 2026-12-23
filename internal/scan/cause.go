package scan

import (
	"cmp"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

// Cause is why a value can be unusable: a method set a field to nil. A field
// that no method has set yet is no such reason: using a value that was not set
// up is the caller's mistake nearly every time.
type Cause struct {
	// Type and Field name the field; Field may go through others: "idx.tree".
	Type, Field string
	// By are the methods that set it to nil.
	By []*Func
	// Handled lists the other functions of the type that reckon with that state.
	// The ones in By do not count: closing twice may be fine where using what is
	// closed is not.
	Handled []*Func
	// Usual is set when enough of the methods that others can call, and that
	// use the field, are among those. Otherwise the type may just not be meant
	// to be used in that state.
	Usual bool

	about    place
	pointers []string // the parts of Field that must not be nil to look at it
}

// Cond is the condition, true in the bad state, for a method of the type.
func (c *Cause) Cond(f *Func) string {
	recv := f.Sig.Recv().Name() + "."
	var b strings.Builder
	for _, p := range c.pointers {
		b.WriteString(recv + p + " != nil && ")
	}

	return b.String() + recv + c.Field + " == nil"
}

// Pastes are checks that would keep f from running in the bad state, to be
// tried in order: the first may need a package that this one does not import.
func (c *Cause) Pastes(f *Func) []Paste {
	n := f.Sig.Results().Len()
	values := make([]string, n)
	for i := range n {
		values[i] = "*new(" + f.resultType(i) + ")"
	}
	paste := func() Paste {
		head := "if " + c.Cond(f)

		return Paste{If: "if (" + c.Cond(f) + ")", Text: head + " {\n\t" + strings.TrimSpace("return "+strings.Join(values, ", ")) + "\n}"}
	}
	plain := paste()
	if !endsInError(f) {
		return []Paste{plain}
	}
	name, have := importNames(f.Pkg, f)["errors"]
	if !have {
		name = "errors"
	}
	values[n-1] = name + ".New(" + strconv.Quote(c.Type+"."+c.Field+" is nil") + ")"
	first := paste()
	if !have {
		first.Imports = []string{`errors "errors"`}
	}

	return []Paste{first, plain}
}

// Nils lists the fields of its receiver that m leaves nil.
func (ix *Index) Nils(m *Func) []string {
	var out []string
	for _, q := range sorted(ix.nils[m.ID]) {
		if q.root == recvRoot && q.path != "" && !strings.Contains(q.path, ".") {
			out = append(out, q.path)
		}
	}

	return out
}

// Hosts lists the methods, at most n, in which the state can be seen: f itself,
// then the ones that bring it about or reckon with it, then the others.
func (ix *Index) Hosts(f *Func, c *Cause, n int) []*Func {
	var out []*Func
	add := func(fs []*Func) {
		for _, m := range fs {
			if usable(m.Sig.Recv()) && !slices.Contains(out, m) {
				out = append(out, m)
			}
		}
	}
	add([]*Func{f})
	add(c.By)
	add(c.Handled)
	add(ix.methods(f.Pkg, c.Type))

	return out[:min(n, len(out))]
}

func (ix *Index) methods(p *Package, typ string) []*Func {
	return slices.DeleteFunc(slices.Clone(p.Funcs), func(f *Func) bool { return f.Sig.Recv() == nil || typeName(f) != typ })
}

// usualShare is less than what a check needs to make its siblings' lack of it
// worth a look: here it only has to show that the state is reckoned with at all.
const usualShare = 0.25

// caused lists the methods of p that use a field which can be nil, without
// looking whether it is.
func (ix *Index) caused(p *Package, least int) []*Candidate {
	var out []*Candidate
	seen := map[string]bool{}
	for _, f := range p.Funcs {
		if f.Sig.Recv() == nil || seen[typeName(f)] {
			continue
		}
		seen[typeName(f)] = true
		methods := ix.methods(p, typeName(f))
		causes := ix.causes(p, f, methods)
		lacking := map[place]int{}
		for _, c := range causes {
			handled := 0
			for _, m := range methods {
				switch {
				case ix.lacks(m, c):
					lacking[c.about]++
				case m.Exposed() && slices.Contains(c.Handled, m):
					handled++
				}
			}
			c.Usual = handled >= least && float64(handled) >= usualShare*float64(handled+lacking[c.about])
		}
		// A method that lacks several is listed for the first.
		slices.SortStableFunc(causes, func(a, b *Cause) int {
			switch {
			case a.Usual == b.Usual:
				return 0
			case a.Usual:
				return -1
			}

			return 1
		})
		for _, m := range methods {
			for _, c := range ix.careless(m, causes) {
				c.Lacking = lacking[c.Cause.about]
				out = append(out, c)
			}
		}
	}

	return out
}

// causes finds the fields of a type, one of whose methods is f, that can be nil.
func (ix *Index) causes(p *Package, f *Func, methods []*Func) []*Cause {
	byField := map[string]*Cause{}
	var out []*Cause
	add := func(m *Func, path string) {
		c := byField[path]
		if c == nil {
			c = &Cause{Type: typeName(f), Field: path, about: place{root: recvRoot, path: path}}
			if !c.resolve(p, named(f.Sig.Recv().Type())) {
				return
			}
			byField[path] = c
			out = append(out, c)
		}
		c.By = append(c.By, m)
	}
	for _, m := range methods {
		for _, q := range sorted(ix.nils[m.ID]) {
			if q.root == recvRoot && q.path != "" {
				add(m, q.path)
			}
		}
	}
	for _, c := range out {
		// Name what others can call first, not its helpers.
		slices.SortStableFunc(c.By, func(a, b *Func) int { return cmp.Compare(hidden(a), hidden(b)) })
		for _, m := range methods {
			if !slices.Contains(c.By, m) && (m.nilTests[c.about] || slices.ContainsFunc(c.By, func(by *Func) bool { return m.checksAfter(by) })) {
				c.Handled = append(c.Handled, m)
			}
		}
	}

	return out
}

func hidden(f *Func) int {
	if f.Exposed() {
		return 0
	}

	return 1
}

func fieldOf(p *Package, t types.Type, name string) *types.Var {
	obj, _, _ := types.LookupFieldOrMethod(t, true, p.Types, name)
	v, _ := obj.(*types.Var)

	return v
}

// resolve reports whether the field is one that can be nil and whose use then
// is likely to fail. A nil slice is as good as an empty one.
func (c *Cause) resolve(p *Package, t types.Type) bool {
	at := ""
	parts := strings.Split(c.Field, ".")
	for i, name := range parts {
		v := fieldOf(p, t, name)
		if v == nil {
			return false
		}
		t = v.Type()
		at = strings.TrimPrefix(at+"."+name, ".")
		if i < len(parts)-1 {
			if _, ok := t.Underlying().(*types.Pointer); ok {
				c.pointers = append(c.pointers, at)
			}
		}
	}
	if _, ok := t.Underlying().(*types.Slice); ok {
		return false
	}

	return isNilable(t)
}

// checksAfter reports whether m starts with a check that is true once by has
// run: by sets a flag along with the field.
func (m *Func) checksAfter(by *Func) bool {
	for _, g := range m.Guards {
		for p, v := range by.writes {
			if slices.ContainsFunc(g.about, func(a place) bool { return a.covers(p) }) && g.trueAfter(by, v) {
				return true
			}
		}
	}

	return false
}

// careless lists what m uses without looking, one candidate for each way it
// can come to be nil.
func (ix *Index) careless(m *Func, causes []*Cause) []*Candidate {
	var out []*Candidate
	known := map[*Func]bool{}
	for _, c := range causes {
		if !ix.lacks(m, c) {
			continue
		}
		own := *c
		own.By = slices.DeleteFunc(slices.Clone(c.By), func(by *Func) bool { return m.checksAfter(by) })
		own.Handled = slices.DeleteFunc(slices.Clone(c.Handled), func(h *Func) bool { return h == m })
		if len(own.By) == 0 || known[own.By[0]] {
			continue
		}
		known[own.By[0]] = true
		out = append(out, &Candidate{Func: m, Cause: &own})
	}

	return out
}

// lacks reports whether m uses the field without looking whether it is nil.
func (ix *Index) lacks(m *Func, c *Cause) bool {
	// What only the package can call may never be called in that state.
	if !usable(m.Sig.Recv()) || m.forSorting() || !m.Exposed() {
		return false
	}

	return !m.nilTests[c.about] && !m.sets[c.about] && !slices.Contains(c.Handled, m) &&
		ix.needs(m, c.about) && ix.entry(m, []place{c.about})
}

// needs reports whether f reads the field, or anything behind it.
func (ix *Index) needs(f *Func, field place) bool {
	for p := range ix.reads[f.ID] {
		if field.covers(p) {
			return true
		}
	}

	return false
}
