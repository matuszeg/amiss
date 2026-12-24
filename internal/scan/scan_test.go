package scan

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// candidates scans one file of source and returns, for each function that
// lacks a check, "check: doubt".
func candidates(t *testing.T, pkg, src string, opt Options) map[string]string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module example.com/m\n\ngo 1.21\n", pkg + "/x.go": src} {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pkgs, err := Load(dir, "", []string{"./..."}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	ix := NewIndex(pkgs)
	for _, p := range pkgs {
		for _, c := range checked(ix, p, opt) {
			got := strings.TrimSuffix(c.Siblings[0].Condition()+": "+c.Doubt, ": ")
			if have := out[c.Func.Name]; have != "" {
				got = have + " and " + got
			}
			out[c.Func.Name] = got
		}
	}

	return out
}

// checked leaves out the candidates that need no siblings.
func checked(ix *Index, p *Package, opt Options) []*Candidate {
	return slices.DeleteFunc(ix.Candidates(p, opt), func(c *Candidate) bool { return c.Cause != nil })
}

const siblings = `
type T struct { off bool; n *int; s string }
type Opt struct { n int }
func (t *T) A() int { if t.off { return 0 }; return *t.n }
func (t *T) B() int { if t.off { return 1 }; return *t.n }
func (t *T) C() int { if t.off { return 2 }; return *t.n }
func (t *T) D() int { if t.off { return 3 }; return *t.n }
func (t *T) off2() bool { return t.off }
`

func TestCandidates(t *testing.T) {
	const calls = "a function it calls looks at the same state"
	tests := map[string]struct {
		pkg, src string
		want     map[string]string
	}{
		"plain":                     {"lib", `func (t *T) X() int { return *t.n }`, map[string]string{"T.X": "t.off"}},
		"receiver has another name": {"lib", `func (x *T) X() int { return *x.n }`, map[string]string{"T.X": "t.off"}},
		"other form of the check":   {"lib", `func (t *T) X() bool { return t.off || *t.n > 0 }`, nil},
		"check inside a loop":       {"lib", `func (t *T) X() { for !t.off { *t.n++ } }`, nil},
		"helper checks":             {"lib", `func (t *T) X() int { if t.off2() { return 0 }; return *t.n }`, map[string]string{"T.X": "t.off: " + calls}},
		"sibling checks":            {"lib", `func (t *T) X() int { return t.A() + *t.n }`, map[string]string{"T.X": "t.off: " + calls}},
		"opens":                     {"lib", `func (t *T) X() { t.off = false; t.n = new(int) }`, map[string]string{"T.X": "t.off: it sets the state the check is about"}},
		"closes":                    {"lib", `func (t *T) X() { t.off = true; t.n = nil }`, map[string]string{"T.X": "t.off"}},
		"unrelated field":           {"lib", `func (t *T) X() string { return t.s }`, map[string]string{"T.X": "t.off: it does not use what the check protects"}},
		"receiver not used":         {"lib", `func (t *T) X() int { return 1 }`, nil},
		"caller checks": {
			"lib", `func (t *T) x() int { return *t.n }
			func (t *T) Y() int { if t.off { return 4 }; return t.x() }`,
			map[string]string{"T.x": "t.off: nothing calls it without checking first"},
		},
		"internal caller checks": {
			"internal/lib", `func (t *T) X() int { return *t.n }
			func Y(t *T) int { if t.off { return 4 }; return t.X() }`,
			map[string]string{"T.X": "t.off: nothing calls it without checking first"},
		},
		"hidden type": {
			"lib", `type u struct { off bool; n *int }
			func (t *u) A() int { if t.off { return 0 }; return *t.n }
			func (t *u) B() int { if t.off { return 0 }; return *t.n }
			func (t *u) X() int { return *t.n }`,
			map[string]string{"u.X": "t.off: " + CallersCheck},
		},
		"hidden type behind an interface": {
			"lib", `type u struct { off bool; n *int }
			type I interface { X() int }
			func (t *u) A() int { if t.off { return 0 }; return *t.n }
			func (t *u) B() int { if t.off { return 0 }; return *t.n }
			func (t *u) X() int { return *t.n }`,
			map[string]string{"u.X": "t.off"},
		},
		"decides in a switch": {"lib", `func (t *T) X() int { switch k := 1; t.off { case true: return k }; return *t.n }`, nil},
		"decides in a case":   {"lib", `func (t *T) X() int { switch { case t.off: return 0 }; return *t.n }`, nil},
		"decides after init":  {"lib", `func (t *T) X() int { if k := 1; t.off { return k }; return *t.n }`, nil},
		"type switch":         {"lib", `func (t *T) X(v any) int { switch k := 1; v.(type) { case int: return k + *t.n }; return 0 }`, map[string]string{"T.X": "t.off"}},
		"check too far down": {
			"lib", `func (t *T) X() int { k := 0; k++; k++; k++; k++; k++; k++; k++; if t.off { return k }; return *t.n }`, nil,
		},
		"package sort calls it": {
			"lib", `type L struct { off bool; s []int }
			func (l *L) A() int { if l.off { return 0 }; return l.s[0] }
			func (l *L) B() int { if l.off { return 0 }; return l.s[1] }
			func (l *L) Len() int { return len(l.s) }
			func (l *L) Less(i, j int) bool { return l.s[i] < l.s[j] }
			func (l *L) Swap(i, j int) { l.s[i], l.s[j] = l.s[j], l.s[i] }`, nil,
		},
		"has a Len but is no list": {
			"lib", `func (t *T) Len() int { return *t.n }`, map[string]string{"T.Len": "t.off"},
		},
		"sets it to another value": {
			"lib", `func (t *T) X(v bool) { t.off = v; *t.n = 1 }`, map[string]string{"T.X": "t.off: it sets the state the check is about"},
		},
		"caller has its own value": {
			"lib", `func (t *T) x() int { return *t.n }
			func Y() int { t := &T{n: new(int)}; return t.x() }`,
			map[string]string{"T.x": "t.off: " + CallersOwn},
		},
		"one caller checks, one has its own value": {
			"lib", `func (t *T) x() int { return *t.n }
			func (t *T) y() int { return t.x() }
			func (t *T) Z() int { if t.off { return 0 }; return t.x() }
			func Y() int { t := &T{n: new(int)}; return t.y() }`,
			map[string]string{"T.x": "t.off: " + CallersOwn, "T.y": "t.off: " + CallersOwn},
		},
		"called by itself only": {
			"lib", `func (t *T) x() int { return t.x() + *t.n }`, map[string]string{"T.x": "t.off: " + CallersCheck},
		},
		"checked far down": {
			"lib", `func (t *T) X() bool { return t.h1() && *t.n > 0 }
			func (t *T) h1() bool { return t.h2() }
			func (t *T) h2() bool { return t.h3() }
			func (t *T) h3() bool { return t.off }`,
			map[string]string{"T.X": "t.off: " + calls, "T.h1": "t.off: " + CallersCheck, "T.h2": "t.off: " + CallersCheck},
		},
		"used far down": {
			"lib", `func (t *T) X() { t.u1() }
			func (t *T) u1() { t.u2() }
			func (t *T) u2() { t.u3() }
			func (t *T) u3() { *t.n = 1 }`,
			map[string]string{"T.X": "t.off", "T.u1": "t.off", "T.u2": "t.off", "T.u3": "t.off"},
		},
		"one caller checks": {
			"lib", `func (t *T) x() int { return *t.n }
			func (t *T) Y() int { if t.off { return 4 }; return t.x() }
			func Z(t *T) int { return t.x() }`,
			map[string]string{"T.x": "t.off"},
		},
		"used by two of five": {
			"lib", `type W struct { off bool; n *int; s string }
			func (w *W) A() int { if w.off { return 0 }; return *w.n + len(w.s) }
			func (w *W) B() int { if w.off { return 0 }; return *w.n + len(w.s) }
			func (w *W) C() int { if w.off { return 0 }; return *w.n }
			func (w *W) D() int { if w.off { return 0 }; return *w.n }
			func (w *W) E() int { if w.off { return 0 }; return *w.n }
			func (w *W) X() string { return w.s }
			func (w *W) Y() int { return *w.n }`,
			map[string]string{"W.X": "w.off: it does not use what the check protects", "W.Y": "w.off"},
		},
		"private helpers have no vote": {
			"lib", `func (t *T) X() int { return t.p() + t.q() + t.r() + t.s2() + *t.n }
			func (t *T) s2() int { return *t.n }
			func (t *T) p() int { return *t.n }
			func (t *T) q() int { return *t.n }
			func (t *T) r() int { return *t.n }`,
			map[string]string{"T.X": "t.off", "T.p": "t.off", "T.q": "t.off", "T.r": "t.off", "T.s2": "t.off"},
		},
		"public functions outvote the check": {
			"lib", `func (t *T) X() int { return *t.n }
			func (t *T) Y() int { return *t.n }
			func (t *T) Z() int { return *t.n }
			func (t *T) V() int { return *t.n }
			func (t *T) W() int { return *t.n }`, nil,
		},
		"a private helper is one more next to half": {
			"lib", `func (t *T) X() int { return *t.n + t.p() }
			func (t *T) Y() int { return *t.n }
			func (t *T) Z() int { return *t.n }
			func (t *T) V() int { return *t.n }
			func (t *T) p() int { return *t.n }`,
			map[string]string{"T.X": "t.off", "T.Y": "t.off", "T.Z": "t.off", "T.V": "t.off"},
		},
		"a doubtful function has no vote": {
			"lib", `func (t *T) X() int { return *t.n }
			func (t *T) Y() int { return *t.n }
			func (t *T) Z() int { return *t.n }
			func (t *T) V() int { return *t.n }
			func (t *T) W() { t.off = false; t.n = new(int) }`,
			map[string]string{"T.X": "t.off", "T.Y": "t.off", "T.Z": "t.off", "T.V": "t.off"},
		},
		"called in main": {
			"main", `func (t *T) X() int { return *t.n }
			func main() { println((&T{}).X()) }`,
			map[string]string{"T.X": "t.off: " + CallersOwn},
		},
		"caller does not check": {
			"lib", `func (t *T) x() int { return *t.n }
			func (t *T) Y() int { return t.x() }`,
			map[string]string{"T.x": "t.off", "T.Y": "t.off"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := candidates(t, tt.pkg, "package "+path.Base(tt.pkg)+"\n"+siblings+tt.src+"\n", Options{MinSiblings: 2, MinShare: 0.5})
			if len(got) != len(tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			for f, want := range tt.want {
				if got[f] != want {
					t.Errorf("%s: got %q, want %q", f, got[f], want)
				}
			}
		})
	}
}

func TestWhatCountsAsACheck(t *testing.T) {
	tests := map[string]struct {
		head string // start of functions that have the check
		want string // the check X is found to lack, or empty
	}{
		"one of two conditions":      {`if t.n == nil || t.off { return }`, "t.n == nil and t.off"},
		"nil on the left":            {`if nil == t { return }`, "nil == t"},
		"helper":                     {`if t.bad() { return }`, "t.bad()"},
		"helper with a variable":     {`if b := t.bad(); b { return }`, "b := t.bad(); b"},
		"helper on its own line":     {"b := t.bad()\nif b { return }", "b := t.bad(); b"},
		"panic":                      {`if t.off { panic("off") }`, "t.off"},
		"compares with a constant":   {`if *t.n != 3 { return }`, "*t.n != 3"},
		"helper from the library":    {`if strings.HasPrefix(t.s, "x") { return }`, `strings.HasPrefix(t.s, "x")`},
		"formats":                    {`if fmt.Sprint(t.off) == "x" { return }`, `fmt.Sprint(t.off) == "x"`},
		"makes an error":             {`if fmt.Errorf("%s", t.s) == nil { return }`, `fmt.Errorf("%s", t.s) == nil`},
		"zero time":                  {`if t.at.IsZero() { return }`, "t.at.IsZero()"},
		"atomic":                     {`if t.a.Load() { return }`, "t.a.Load()"},
		"atomic function":            {`if atomic.LoadInt32(&t.i) == 1 { return }`, "atomic.LoadInt32(&t.i) == 1"},
		"field of a field":           {`if t.in.off { return }`, "t.in.off"},
		"index":                      {`if t.l[0] == 1 { return }`, "t.l[0] == 1"},
		"built in":                   {`if len(t.l) == 0 { return }`, "len(t.l) == 0"},
		"conversion":                 {`if int64(t.i) == 0 { return }`, "int64(t.i) == 0"},
		"three statements":           {`if t.off { k := 1; _ = k; return }`, "t.off"},
		"prints":                     {`if t.off { fmt.Println(); return }`, "t.off"},
		"starts something":           {`if t.starts() { return }`, ""},
		"counts":                     {`if t.counts() { return }`, ""},
		"writes through a parameter": {`if clears(t.l) { return }`, ""},
		"writes a global":            {`if t.global() { return }`, ""},
		"prints in a helper":         {`if t.prints() { return }`, ""},
		"calls a value in a helper":  {`if t.calls() { return }`, ""},
		"stores atomically":          {`if t.stores() { return }`, ""},
		"helper with locals":         {`if t.locals() { return }`, "t.locals()"},
		"four statements":            {`if t.off { k := 1; k++; _ = k; return }`, ""},
		"panics by another name":     {`if t.off { exit() }`, ""},
		"variable and more":          {"b := t.bad()\nif b && limit == 0 { return }", ""},
		"other variable":             {"b := t.bad()\n_ = b\nif t.off { return }", "t.off"},
		"after a variable":           {"b := t.bad()\nif t.off { _ = b; return }", ""},
		"work two calls down":        {`if t.quiet() { return }`, ""},
		"two results":                {`if _, b := t.two(); b { return }`, ""},
		"not a call":                 {`if b := t.off; b { return }`, ""},
		"assigns":                    {"var b bool\nif b = t.bad(); b { return }", ""},
		"clock":                      {`if time.Now().After(t.at) { return }`, ""},
		"other global":               {`if limit == 0 { return }`, ""},
		"function literal":           {`if func() bool { return t.off }() { return }`, ""},
		"helper that does work":      {`if t.work() { return }`, ""},
		"not an exit":                {`if t.off { t.n = new(int) }`, ""},
		"has an else":                {`if t.off { return } else { t.n = nil }`, ""},
		"depends on a local":         {"k := 3\nif *t.n == k { return }", ""},
		"calls something unknown":    {`if f() { return }`, ""},
		"receives":                   {`if <-t.ch { return }`, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			src := `package lib
			import ("fmt"; "strings"; "sync/atomic"; "time")
			var _, _, _, _ = fmt.Sprint, strings.ToLower, atomic.LoadInt32, time.Now
			var limit int
			type T struct { off bool; n *int; ch chan bool; s string; at time.Time; a atomic.Bool; i int32; in struct { off bool }; l []int }
			func exit() {}
			func (t *T) quiet() bool { return t.middle() }
			func (t *T) middle() bool { return t.work() }
			func (t *T) starts() bool { go f(); return t.off }
			func (t *T) counts() bool { *t.n++; return t.off }
			func clears(l []int) bool { clear(l); return len(l) == 0 }
			func (t *T) global() bool { limit = 3; return t.off }
			func (t *T) prints() bool { fmt.Println(); return t.off }
			func (t *T) calls() bool { f(); return t.off }
			func (t *T) stores() bool { t.a.Store(true); return t.off }
			func (t *T) locals() bool { k := 0; k = 1; k++; _ = k; return t.off }
			func (t *T) two() (int, bool) { return 0, t.off }
			var f = func() bool { return true }
			func (t *T) bad() bool { return t.off }
			func (t *T) work() bool { t.off = !t.off; return t.off }
			func (t *T) X() { *t.n = 1 }
			`
			for _, n := range []string{"A", "B", "C"} {
				src += "func (t *T) " + n + "() {\n" + tt.head + "\n*t.n = 2 }\n"
			}
			got := candidates(t, "lib", src, Options{MinSiblings: 2, MinShare: 0.5})["T.X"]
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPaste(t *testing.T) {
	tests := map[string]struct{ from, to, want string }{
		"same results":     {`func (t *T) F() error { if t.off { return errOff }; return nil }`, `func (x *T) X() error { return x.e }`, "if x.off {\n\treturn errOff\n}"},
		"more results":     {`func (t *T) F() error { if t.off { return errOff }; return nil }`, `func (t *T) X() (a, b *T, err error) { return t, t, t.e }`, "if t.off {\n\treturn nil, nil, errOff\n}"},
		"no error":         {`func (t *T) F() error { if t.off { return errOff }; return nil }`, `func (t *T) X() string { return t.e.Error() }`, "if t.off {\n\treturn \"\"\n}"},
		"nothing returned": {`func (t *T) F() error { if t.off { return errOff }; return nil }`, `func (t *T) X() { t.e = nil }`, "if t.off {\n\treturn\n}"},
		"parameter":        {`func F(o *Opt) int { if o == nil { return 1 }; return o.n }`, `func X(k int, p *Opt) int { return p.n }`, "if p == nil {\n\treturn 1\n}"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := "package m\nimport \"errors\"\nvar errOff = errors.New(\"off\")\ntype T struct { off bool; e error }\ntype Opt struct { n int }\n" +
				tt.from + "\n" + tt.to + "\n"
			for f, text := range map[string]string{"go.mod": "module example.com/m\n\ngo 1.21\n", "x.go": src} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pkgs, err := Load(dir, "", []string{"."}, t.Output())
			if err != nil {
				t.Fatal(err)
			}
			cands := NewIndex(pkgs).Candidates(pkgs[0], Options{MinSiblings: 1})
			if len(cands) != 1 {
				t.Fatalf("%d candidates", len(cands))
			}
			p, ok := cands[0].Siblings[0].PasteInto(cands[0].Func)
			if !ok || p.Text != tt.want {
				t.Errorf("got %v %q, want %q", ok, p.Text, tt.want)
			}
		})
	}
}

func TestOneLine(t *testing.T) {
	got := OneLine("if x { // why\n\tlog(`a\nb`)\n\treturn T{\n\t\t1,\n\t}\n}")
	want := "if x { log ( `a\nb` ) ; return T { 1 , } ; }"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func load(t *testing.T, tags, src string) (*Index, []*Package) {
	t.Helper()
	dir := t.TempDir()
	for f, text := range map[string]string{"go.mod": "module example.com/m\n\ngo 1.21\n", "x.go": "package m\n" + src} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tagged := "//go:build extra\n\npackage m\n\nfunc Extra() {}\n\nfunc use() { println() }\n"
	if err := os.WriteFile(filepath.Join(dir, "extra.go"), []byte(tagged), 0o600); err != nil {
		t.Fatal(err)
	}
	pkgs, err := Load(dir, tags, []string{"."}, t.Output())
	if err != nil {
		t.Fatal(err)
	}

	return NewIndex(pkgs), pkgs
}

func TestIsNil(t *testing.T) {
	tests := map[string]struct {
		check string
		want  bool
	}{
		"receiver":           {"t == nil", true},
		"parameter":          {"o == nil", true},
		"nil first":          {"nil == o", true},
		"not nil":            {"o != nil", false},
		"field":              {"t.n == nil", false},
		"field of parameter": {"o.n == nil", false},
		"flag":               {"t.off", false},
		"number":             {"*o.n == 0", false},
		"through a helper":   {"get(t) == nil", false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, pkgs := load(t, "", `type O struct { n *int }
				type T struct { n *int; off bool }
				func get(t *T) *int { if t.off { return nil }; return t.n }
				func (t *T) F(o *O) { if `+tt.check+` { return }; *t.n = *o.n }`)
			for _, f := range pkgs[0].Funcs {
				if f.Name != "T.F" {
					continue
				}
				if len(f.Guards) != 1 || f.Guards[0].IsNil() != tt.want {
					t.Errorf("%d checks, want one with IsNil %t", len(f.Guards), tt.want)
				}

				return
			}
			t.Error("no T.F")
		})
	}
}

func TestShare(t *testing.T) {
	const src = `type T struct { off bool; n *int }
		func (t *T) A() int { if t.off { return 0 }; return *t.n }
		func (t *T) B() int { if t.off { return 1 }; return *t.n }
		func (t *T) X() int { return *t.n }
		func (t *T) Y() int { return *t.n + 1 }
		func (t *T) Z() int { return t.A() + *t.n }`
	for _, tt := range []struct {
		siblings int
		share    float64
		want     string
	}{
		{2, 0.5, "T.X T.Y"},
		{2, 0.51, ""},
		{2, 0.4, "T.X T.Y T.Z"},
		{3, 0, ""},
	} {
		ix, pkgs := load(t, "", src)
		var got []string
		for _, c := range checked(ix, pkgs[0], Options{MinSiblings: tt.siblings, MinShare: tt.share}) {
			got = append(got, c.Func.Name)
		}
		if strings.Join(got, " ") != tt.want {
			t.Errorf("%d siblings, share %v: got %v, want %s", tt.siblings, tt.share, got, tt.want)
		}
		all := len(checked(ix, pkgs[0], Options{MinSiblings: tt.siblings}))
		if few := ix.Outvoted(pkgs[0], Options{MinSiblings: tt.siblings, MinShare: tt.share}); len(few) != all-len(got) {
			t.Errorf("%d siblings, share %v: %d outvoted, %d not, of %d", tt.siblings, tt.share, len(few), len(got), all)
		}
	}
}

func TestExits(t *testing.T) {
	ix, pkgs := load(t, "", `import ("os"; "os/exec"; "strings")
		func Plain() string { return strings.ToLower("A") }
		func Remove() { _ = os.Remove("x") }
		func Deep() { Plain(); middle() }
		func middle() { Remove(); os.Exit(1) }
		func Run() { _ = exec.Command("x").Run() }
		func Loop() { Loop() }`)
	want := map[string]string{"Remove": "os.Remove", "Deep": "os.Remove", "middle": "os.Remove", "Run": "os/exec.Command"}
	for _, f := range pkgs[0].Funcs {
		if got := ix.Exits(f); got != want[f.Name] {
			t.Errorf("%s: got %q, want %q", f.Name, got, want[f.Name])
		}
	}
	if len(pkgs[0].Funcs) != 6 {
		t.Errorf("%d functions", len(pkgs[0].Funcs))
	}
}

func TestLoad(t *testing.T) {
	names := func(tags string) []string {
		_, pkgs := load(t, tags, "func F() { println() }")
		var out []string
		for _, f := range pkgs[0].Funcs {
			out = append(out, f.Name)
		}

		return out
	}
	if got := names(""); !slices.Equal(got, []string{"F"}) {
		t.Errorf("without tags: %v", got)
	}
	if got := names("extra"); !slices.Equal(got, []string{"use", "F"}) {
		t.Errorf("with tags: %v", got)
	}

	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n", "good/x.go": "package good\n", "bad/x.go": "package bad\nvar X int = true\n",
	} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var log strings.Builder
	pkgs, err := Load(dir, "", []string{"./..."}, &log)
	if err != nil || len(pkgs) != 1 || !strings.Contains(log.String(), "skipped: example.com/m/bad") {
		t.Errorf("got %d packages, error %v, log %q", len(pkgs), err, log.String())
	}
	if _, err := Load(dir, "", []string{"./bad"}, &log); err == nil {
		t.Error("no error when nothing compiles")
	}
	if pkgs, err := Load(dir, "", []string{"fmt"}, &log); err != nil || len(pkgs) != 0 {
		t.Errorf("a package without a module: got %d packages, error %v", len(pkgs), err)
	}
}

// Two functions have the check in head, X has only the body given.
func TestStateOfACheck(t *testing.T) {
	const sets, calls = "it sets the state the check is about", "a function it calls looks at the same state"
	tests := map[string]struct{ head, body, want string }{
		"set to nil":              {"t.n == nil", "t.n = nil", ""},
		"set to a value":          {"t.n == nil", "t.n = new(int)", sets},
		"set though checked not":  {"t.n != nil", "t.n = nil", sets},
		"set to zero":             {"t.i == 0", "t.i = 0", sets},
		"flag cleared":            {"!t.on", "t.on = false", ""},
		"flag set":                {"!t.on", "t.on = true", sets},
		"set with another":        {"t.off", "t.off, t.i = two()", sets},
		"atomic set":              {"t.a.Load()", "t.a.Store(true)", ""},
		"atomic cleared":          {"t.a.Load()", "t.a.Store(false)", sets},
		"atomic function":         {"atomic.LoadInt32(&t.i) == 1", "atomic.StoreInt32(&t.i, 0)", sets},
		"atomic, another field":   {"atomic.LoadInt32(&t.i) == 1", "atomic.StoreInt32(&t.j, 0)", ""},
		"atomic, decided on":      {"t.a.Load()", "println(t.a.Load())", "-"},
		"error, decided on":       {"t.err != nil", "println(t.err)", "-"},
		"number, only used":       {"t.i == 0", "println(t.i)", ""},
		"through a pointer":       {"t.n == nil", "*t.n = 3", ""},
		"inner, same field":       {"t.in.off", "println(t.in.off)", "-"},
		"inner, other struct":     {"t.in.off", "println(t.out.off)", ""},
		"inner, other field":      {"t.in.off", "println(t.in.on)", ""},
		"inner helper":            {"t.in.bad()", "println(t.in.off)", "-"},
		"inner helper, other":     {"t.in.bad()", "println(t.out.off)", ""},
		"by address":              {"isOff(&t.in, 1)", "println(t.in.off)", "-"},
		"negated":                 {"!isOff(&t.in, 1)", "println(t.out.off)", ""},
		"called with the address": {"t.in.off", "isOff(&t.in, 2)", calls},
		"called with another":     {"t.in.off", "isOff(&t.out, 2)", ""},
		"called on the field":     {"t.in.off", "t.in.bad()", calls},
		"called deep":             {"t.in.off", "t.deep()", calls},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			use := "\n_, _, _, _, _ = t.n, t.i, t.j, t.in, t.out; println(*t.n)\n"
			ix, pkgs := load(t, "", `import "sync/atomic"
				var _ = atomic.LoadInt32
				type In struct { off, on bool }
				func (i *In) bad() bool { return i.off }
				func isOff(i *In, k int) bool { return i.off && k > 0 }
				type T struct { n *int; i, j int32; on, off bool; a atomic.Bool; err error; in, out In }
				func two() (bool, int32) { return false, 0 }
				func (t *T) deep() bool { return t.in.bad() }
				func (t *T) A() { if `+tt.head+` { return }`+use+`}
				func (t *T) B() { if `+tt.head+` { return }`+use+`}
				func (t *T) X() { `+tt.body+use+`}`)
			got := "-"
			for _, c := range checked(ix, pkgs[0], Options{MinSiblings: 2, MinShare: 0.1}) {
				if c.Func.Name == "T.X" {
					got = c.Doubt
				}
			}
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSameCheck(t *testing.T) {
	tests := map[string]struct {
		a, b string
		same bool
	}{
		"receiver's name":      {"func (t *T) A() { if t.off { return }; println(t.n) }", "func (x *T) B() { if x.off { return }; println(x.n) }", true},
		"nil on the left":      {"func (t *T) A() { if t.n == nil { return }; println(t.n) }", "func (t *T) B() { if nil == t.n { return }; println(t.n) }", true},
		"not a nil":            {"func (t *T) A() { if t.i == 1 { return }; println(t.n) }", "func (t *T) B() { if 1 == t.i { return }; println(t.n) }", false},
		"variable's name":      {"func (t *T) A() { if a := t.bad(1, 2); a { return }; println(t.n) }", "func (t *T) B() { b := t.bad(1, 2); if b { return }; println(t.n) }", true},
		"arguments":            {"func (t *T) A() { if t.bad(1, 23) { return }; println(t.n) }", "func (t *T) B() { if t.bad(12, 3) { return }; println(t.n) }", false},
		"operator":             {"func (t *T) A() { if t.i > 1 { return }; println(t.n) }", "func (t *T) B() { if t.i < 1 { return }; println(t.n) }", false},
		"other type":           {"func (t *T) A() { if t.off { return }; println(t.n) }", "func (t *U) B() { if t.off { return }; println(t.n) }", false},
		"parameter's name":     {"func A(o *T) { if o.off { return }; println(o.n) }", "func B(p *T) { if p.off { return }; println(p.n) }", true},
		"plain parameter":      {"func A(t *T, i int) { if i == 0 { return }; println(t.n, i) }", "func B(t *T, j int) { if j == 0 { return }; println(t.n, j) }", false},
		"two of the same type": {"func A(o, p *T) { if o.off { return }; println(o.n, p.n) }", "func B(p, o *T) { if p.off { return }; println(o.n, p.n) }", false},
		"eighth statement": {
			"func (t *T) A() { if t.off { return }; println(t.n) }",
			"func (t *T) B() { k := 0; k++; k++; k++; k++; k++; k++; if t.off { return }; println(t.n) }", true,
		},
		"ninth statement": {
			"func (t *T) A() { if t.off { return }; println(t.n) }",
			"func (t *T) B() { k := 0; k++; k++; k++; k++; k++; k++; k++; if t.off { return }; println(t.n) }", false,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, pkgs := load(t, "", `type T struct { off bool; n *int; i int }
				type U struct { off bool; n *int }
				func (t *T) bad(a, b int) bool { return t.off && a < b }
				`+tt.a+"\n"+tt.b)
			var keys []string
			for _, f := range pkgs[0].Funcs {
				for _, g := range f.Guards {
					keys = append(keys, g.Key)
				}
			}
			if same := len(keys) == 2 && keys[0] == keys[1]; same != tt.same {
				t.Errorf("got %q", keys)
			}
		})
	}
}

// Only a type with all the methods of package sort is a list.
func TestSorting(t *testing.T) {
	const all = "func (l *L) Len() int { return len(l.s) }\nfunc (l *L) Less(i, j int) bool { return l.s[i] < l.s[j] }\nfunc (l *L) Swap(i, j int) { l.s[i], l.s[j] = l.s[j], l.s[i] }"
	for drop, want := range map[string]string{"": "", "Len": "L.Less L.Swap", "Less": "L.Len L.Swap", "Swap": "L.Len L.Less"} {
		src := "type L struct { off bool; s []int }\nfunc (l *L) A() int { if l.off { return 0 }; return l.s[0] }\nfunc (l *L) B() int { if l.off { return 0 }; return l.s[1] }\n"
		for line := range strings.Lines(all) {
			if drop == "" || !strings.Contains(line, " "+drop+"(") {
				src += line
			}
		}
		ix, pkgs := load(t, "", src)
		var got []string
		for _, c := range checked(ix, pkgs[0], Options{MinSiblings: 2, MinShare: 0.5}) {
			got = append(got, c.Func.Name)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("without %q: got %v, want %s", drop, got, want)
		}
	}
}

func TestPasteNamesImports(t *testing.T) {
	for name, tt := range map[string]struct{ imports, text, spec string }{
		"no import":    {``, `errors.New("off")`, `errors "errors"`},
		"same name":    {`import "errors"; var _ = errors.New`, `errors.New("off")`, ""},
		"other name":   {`import e "errors"; var _ = e.New`, `e.New("off")`, ""},
		"blank import": {`import _ "errors"`, `errors.New("off")`, `errors "errors"`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for f, text := range map[string]string{
				"go.mod": "module example.com/m\n\ngo 1.21\n",
				"a.go":   "package m\nimport \"errors\"\ntype T struct { off bool; n *int }\nfunc (t *T) A() error { if t.off { return errors.New(\"off\") }; *t.n = 1; return nil }\n",
				"b.go":   "package m\n" + tt.imports + "\nfunc (t *T) X() error { *t.n = 2; return nil }\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pkgs, err := Load(dir, "", []string{"."}, t.Output())
			if err != nil {
				t.Fatal(err)
			}
			c := NewIndex(pkgs).Candidates(pkgs[0], Options{MinSiblings: 1})
			if len(c) != 1 {
				t.Fatalf("%d candidates", len(c))
			}
			p, ok := c[0].Siblings[0].PasteInto(c[0].Func)
			if !ok || !strings.Contains(p.Text, "return "+tt.text) || strings.Join(p.Imports, " ") != tt.spec {
				t.Errorf("got %t, %q, imports %q", ok, p.Text, p.Imports)
			}
		})
	}
}
