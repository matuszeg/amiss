package trial

import (
	"fmt"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"github.com/matuszeg/amiss/internal/scan"
)

// findProbes prepares a call to the candidate from each sibling that has the
// receiver and arguments for it.
func (t *Try) findProbes(check *checker) {
	f := t.Func
	if f.Sig.TypeParams() != nil {
		t.noProbe = "it has type parameters of its own"

		return
	}
	for _, g := range t.Siblings {
		pr, ok := newProbe(g, f)
		if !ok {
			continue
		}
		hook := hookEdit(g, []hook{{id: t.id, call: "amissCall(" + pr.args + ")"}})
		if check.compiles([]edit{hook}, callFile(f.Pkg, "func amissCall"+pr.call)) {
			t.probes = append(t.probes, pr)
		}
	}
	if len(t.probes) == 0 {
		t.noProbe = "no sibling has the values to call it with"
	}
}

func newProbe(g *scan.Guard, f *scan.Func) (probe, bool) {
	from, sig := g.Func.Sig, f.Sig
	roots := g.Roots(f)
	if from.TypeParams() != nil || roots == nil {
		return probe{}, false
	}
	spell := speller(f.Pkg.Types)
	typeParams := ""
	if from.RecvTypeParams() != nil || sig.RecvTypeParams() != nil {
		// Both are methods of one generic type, which may name its type
		// parameters differently in each.
		if sig = methodOf(from.Recv(), f); sig == nil {
			return probe{}, false
		}
		typeParams = declare(from.RecvTypeParams(), spell)
	}
	var params, args []string
	pass := func(v *types.Var, variadic bool) string {
		name := "p" + strconv.Itoa(len(params))
		params = append(params, name+" "+spell(v.Type()))
		args = append(args, v.Name())
		if variadic {
			return name + "..."
		}

		return name
	}

	call := f.Decl.Name.Name
	var recv, head string
	if to := sig.Recv(); to != nil {
		have := from.Recv()
		if !usableVar(have) || typeParams == "" && namedPath(have.Type()) != namedPath(to.Type()) {
			return probe{}, false
		}
		call = pass(have, false) + "." + call
		recv, head = have.Name(), typeParams+"("+params[0]+")"
	}
	back := map[int]int{}
	for a, b := range roots {
		back[b] = a
	}
	taken := map[int]bool{}
	guessed := false
	values := make([]string, 0, sig.Params().Len())
	for i := range sig.Params().Len() {
		want := sig.Params().At(i)
		last := sig.Variadic() && i == sig.Params().Len()-1
		if j, ok := back[i]; ok && j >= 0 {
			taken[j] = true
			values = append(values, pass(from.Params().At(j), last))

			continue
		}
		if j := borrow(from, want, taken); j >= 0 {
			taken[j] = true
			values = append(values, pass(from.Params().At(j), last))

			continue
		}
		if last {
			continue
		}
		if b, ok := want.Type().Underlying().(*types.Basic); ok && b.Info()&types.IsInteger != 0 {
			guessed = true
		}
		values = append(values, makeUp(want.Type(), spell))
	}
	call += "(" + strings.Join(values, ", ") + ")"

	// A check can be about a nil value without saying so: err := valid(x).
	body := ""
	for a := range roots {
		if v := from.Recv(); a >= 0 || v != nil {
			if a >= 0 {
				v = from.Params().At(a)
			}
			if i := slices.Index(args, v.Name()); i >= 0 && canBeNothing(v.Type()) {
				body += fmt.Sprintf("if p%d == nil { amissNil() }; ", i)
			}
		}
	}
	body += callAndReport(call, sig.Results())

	return probe{
		guard: g, guessed: guessed, args: strings.Join(args, ", "), recv: recv, head: head,
		call: fmt.Sprintf("%s(%s) { %s }", typeParams, strings.Join(params, ", "), body),
	}, true
}

// canBeNothing reports whether nil in place of a t stands for no value at all.
// A nil slice or map is as good as an empty one.
func canBeNothing(t types.Type) bool {
	switch t.Underlying().(type) {
	case *types.Pointer, *types.Interface, *types.Signature, *types.Chan:
		_, param := types.Unalias(t).(*types.TypeParam)

		return !param
	}

	return false
}

// methodOf returns f's signature as a method on the type of recv, or nil.
func methodOf(recv *types.Var, f *scan.Func) *types.Signature {
	if recv == nil || f.Sig.Recv() == nil {
		return nil
	}
	obj, _, _ := types.LookupFieldOrMethod(recv.Type(), true, f.Pkg.Types, f.Method())
	fn, ok := obj.(*types.Func)
	if !ok || fn.Origin().Signature() != f.Sig {
		return nil
	}

	return fn.Signature()
}

// declare writes a list of type parameters with their constraints.
func declare(list *types.TypeParamList, spell func(types.Type) string) string {
	var out []string
	for p := range list.TypeParams() {
		out = append(out, p.Obj().Name()+" "+spell(p.Constraint()))
	}

	return "[" + strings.Join(out, ", ") + "]"
}

// makeCall declares a function that calls m on the probe's receiver.
func (pr probe) makeCall(m *scan.Func) string {
	arg := ""
	if m.NeedsContext() {
		arg = aliasOf("context") + ".Background()"
	}

	return pr.head + " { p0." + m.Method() + "(" + arg + ") }"
}

// callAndReport writes the call and a report of how it returned. What it
// returns without an error should be usable, so its getters are called too: a
// closed file whose Stat succeeds and hands out a broken FileInfo is no better
// than one that crashes.
func callAndReport(call string, results *types.Tuple) string {
	n := results.Len()
	if n == 0 {
		return call + "; amissReturned()"
	}
	names := make([]string, n)
	var getters strings.Builder
	for i := range n {
		names[i] = "_"
		t := results.At(i).Type()
		iface, ok := t.Underlying().(*types.Interface)
		if !ok || types.TypeString(t, nil) == "error" {
			continue
		}
		for m := range iface.Methods() {
			if m.Exported() && isGetter(m.Signature()) {
				names[i] = "r" + strconv.Itoa(i)
				fmt.Fprintf(&getters, "if %s != nil { _ = %s.%s() }; ", names[i], names[i], m.Name())
			}
		}
	}
	if types.TypeString(results.At(n-1).Type(), nil) == "error" {
		names[n-1] = "err"

		return fmt.Sprintf("%s := %s; if err == nil { %s }; amissError(err)", strings.Join(names, ", "), call, getters.String())
	}
	if getters.Len() == 0 {
		return call + "; amissReturned()"
	}

	return fmt.Sprintf("%s := %s; %s amissReturned()", strings.Join(names, ", "), call, getters.String())
}

// isGetter reports whether a method only hands out a plain value. One that
// returns an error, or another object, may well do something.
func isGetter(sig *types.Signature) bool {
	if sig.Params().Len() != 0 || sig.Results().Len() != 1 {
		return false
	}
	_, plain := sig.Results().At(0).Type().Underlying().(*types.Basic)

	return plain
}

func usableVar(v *types.Var) bool { return v != nil && v.Name() != "" && v.Name() != "_" }

func namedPath(t types.Type) string {
	return strings.TrimPrefix(types.TypeString(t, nil), "*")
}

// borrow picks the sibling's own argument for want: same type and name, or the
// only one of a type that is not a plain string or number.
func borrow(from *types.Signature, want *types.Var, taken map[int]bool) int {
	found, count := -1, 0
	for j := range from.Params().Len() {
		v := from.Params().At(j)
		if taken[j] || !usableVar(v) || !types.Identical(v.Type(), want.Type()) {
			continue
		}
		if v.Name() == want.Name() {
			return j
		}
		found = j
		count++
	}
	if _, basic := want.Type().Underlying().(*types.Basic); count == 1 && !basic {
		return found
	}

	return -1
}

// makeUp writes an argument out of nothing: harmless stand-ins for the common
// interfaces, a do-nothing function, a new struct, else the zero value.
func makeUp(t types.Type, spell func(types.Type) string) string {
	switch types.TypeString(t, nil) {
	case "context.Context":
		return aliasOf("context") + ".Background()"
	case "io.Writer":
		return aliasOf("io") + ".Discard"
	case "io.Reader":
		return aliasOf("io") + ".LimitReader(nil, 0)"
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		if _, ok := u.Elem().Underlying().(*types.Struct); ok {
			return "new(" + spell(u.Elem()) + ")"
		}
	case *types.Signature:
		var in, out, zero []string
		for i := range u.Params().Len() {
			pt := u.Params().At(i).Type()
			if s, ok := pt.(*types.Slice); ok && u.Variadic() && i == u.Params().Len()-1 {
				in = append(in, "_ ..."+spell(s.Elem()))
			} else {
				in = append(in, "_ "+spell(pt))
			}
		}
		for v := range u.Results().Variables() {
			rt := spell(v.Type())
			out = append(out, rt)
			zero = append(zero, "*new("+rt+")")
		}

		return fmt.Sprintf("func(%s) (%s) { return %s }", strings.Join(in, ", "), strings.Join(out, ", "), strings.Join(zero, ", "))
	}

	return "*new(" + spell(t) + ")"
}

// speller writes types for the generated file, which names every import by
// aliasOf.
func speller(own *types.Package) func(types.Type) string {
	return func(t types.Type) string {
		return types.TypeString(t, func(p *types.Package) string {
			if p == own {
				return ""
			}

			return aliasOf(p.Path())
		})
	}
}
