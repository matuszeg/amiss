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
// receiver and arguments for it or, with a cause, from the hosts.
func (t *Try) findProbes(check *checker, hosts []*scan.Func) {
	f := t.Func
	if f.Sig.TypeParams() != nil {
		t.noProbe = "it has type parameters of its own"

		return
	}
	works := func(pr probe) bool {
		hook := hookEdit(pr.site, []hook{{id: t.id, call: "amissCall(" + pr.args + ")"}})

		return check.compiles([]edit{hook}, callFile(f.Pkg, "func amissCall"+pr.call))
	}
	add := func(s site, roots map[int]int) {
		if pr, ok := newProbe(t.id, s, f, roots); ok && works(pr) {
			t.probes = append(t.probes, pr)
		}
	}
	for _, g := range t.Siblings {
		add(siteOf(g.Func, g.IfText(), g), g.Roots(f))
	}
	if t.Cause != nil {
		for _, h := range hosts {
			add(siteOf(h, "if ("+t.Cause.Cond(h)+")", nil), map[int]int{-1: -1})
		}
	}
	if f.Sig.Recv() != nil {
		pr, ok := newProbe(t.id, siteOf(f, t.Paste.If, nil), f, map[int]int{-1: -1})
		if ok && works(pr) {
			t.self = &pr
		}
	}
	if len(t.probes) == 0 {
		t.noProbe = "no similar function has the values to call it with"
	}
}

// newProbe writes the call of f at s.
//
// roots maps the receiver and parameters of s that must be passed on to those
// of f, by index, with -1 for the receiver.
func newProbe(id string, s site, f *scan.Func, roots map[int]int) (probe, bool) {
	from, sig := s.fn.Sig, f.Sig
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
	guessed, madeUp := false, false
	values := make([]string, 0, sig.Params().Len())
	var plan []arg
	for i := range sig.Params().Len() {
		want := sig.Params().At(i)
		last := sig.Variadic() && i == sig.Params().Len()-1
		if j, ok := back[i]; ok && j >= 0 {
			taken[j] = true
			plan = append(plan, arg{from: j, spread: last})
			values = append(values, pass(from.Params().At(j), last))

			continue
		}
		if j := borrow(from, want, taken); j >= 0 {
			taken[j] = true
			plan = append(plan, arg{from: j, spread: last})
			values = append(values, pass(from.Params().At(j), last))

			continue
		}
		madeUp = true
		if last {
			continue
		}
		plan = append(plan, arg{from: -1, id: argID(id, i), typ: want.Type()})
		if b, ok := want.Type().Underlying().(*types.Basic); ok && b.Info()&types.IsInteger != 0 {
			guessed = true
		}
		if _, how := plain(want.Type()); how != "" && usableVar(want) {
			values = append(values, fmt.Sprintf("%s(amissKept%s(%q))", spell(want.Type()), how, argID(id, i)))
		} else {
			values = append(values, makeUp(want.Type(), spell))
		}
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
		site: s, plan: plan, guessed: guessed, madeUp: madeUp, args: strings.Join(args, ", "), recv: recv, head: head,
		call: fmt.Sprintf("%s(%s) { %s }", typeParams, strings.Join(params, ", "), body),
	}, true
}

// argID names one argument of a candidate.
func argID(id string, i int) string { return id + "." + strconv.Itoa(i) }

// plain says how a value of type t is noted when a test passes it, to call the
// function with it in another run: the type to convert it to first, and the
// name of its kind. Only what is a value and nothing more can be kept.
func plain(t types.Type) (string, string) {
	if _, ok := types.Unalias(t).(*types.TypeParam); ok {
		return "", ""
	}
	if s, ok := t.Underlying().(*types.Slice); ok && types.Identical(s.Elem(), types.Typ[types.Byte]) {
		return "string", "String"
	}
	b, ok := t.Underlying().(*types.Basic)
	switch {
	case !ok || b.Kind() == types.UnsafePointer || b.Kind() == types.Uintptr:
		return "", ""
	case b.Info()&types.IsString != 0:
		return "string", "String"
	case b.Info()&types.IsBoolean != 0:
		return "bool", "Bool"
	case b.Info()&types.IsUnsigned != 0:
		return "uint64", "Uint"
	case b.Info()&types.IsInteger != 0:
		return "int64", "Int"
	case b.Info()&types.IsFloat != 0:
		return "float64", "Float"
	}

	return "", ""
}

// keepEdit notes the plain arguments a test passes to the candidate.
func keepEdit(id string, f *scan.Func) []edit {
	var b strings.Builder
	for i := range f.Sig.Params().Len() {
		v := f.Sig.Params().At(i)
		if to, how := plain(v.Type()); how != "" && usableVar(v) {
			fmt.Fprintf(&b, " amissKeep%s(%q, %s(%s));", how, argID(id, i), to, v.Name())
		}
	}
	if b.Len() == 0 {
		return nil
	}
	at := f.Pkg.Offset(f.Decl.Body.Lbrace) + 1

	return []edit{{f.File, at, at, " if amissKeeping() {" + b.String() + " }; "}}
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

// makeCall declares a function that calls m on the probe's receiver, and notes
// how to put back the fields that m changes.
func (pr probe) makeCall(m *scan.Func, fields []string) string {
	arg := ""
	if m.NeedsContext() {
		arg = aliasOf("context") + ".Background()"
	}

	undo := ""
	if len(fields) > 0 {
		var save, back strings.Builder
		for i, f := range slices.Compact(slices.Sorted(slices.Values(fields))) {
			fmt.Fprintf(&save, "at%d := &p0.%s; old%d := *at%d; ", i, f, i, i)
			fmt.Fprintf(&back, "*at%d = old%d; ", i, i)
		}
		undo = save.String() + "amissUndo = func() { " + back.String() + "}; "
	}

	return pr.head + " { " + undo + "p0." + m.Method() + "(" + arg + ") }"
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
