package trial

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matuszeg/amiss/internal/scan"
)

func TestHarmOf(t *testing.T) {
	const call = "m.amissCall_c0_0|z.go|9"
	tests := map[string]struct {
		events []string
		output string
		kind   string
		msg    string
		frames []string
	}{
		"nothing called": {},
		"returned":       {events: []string{"start\tTestA", "returned"}},
		"runtime panic": {
			events: []string{
				"start\tTestA", "returned", "start\tTestB",
				"panic\truntime\tnil map\tm.amissProbe.func1|z.go|1\truntime.gopanic|p.go|2\truntime.sigpanic|p.go|3\tm.F|f.go|4\t" + call,
			},
			kind: "panic", msg: "nil map", frames: []string{"m.F|f.go|4"},
		},
		"hang": {
			events: []string{"start\tTestB", "hang\tgoroutine 7 [chan receive]:\tm.(*T).Wait(0x1)\t /x/f.go:12 +0x1d\tm.amissCall_c0_0(...)\t /x/z.go:3"},
			kind:   "hang", msg: "chan receive", frames: []string{"m.(*T).Wait|/x/f.go|12"},
		},
		"process ended": {
			events: []string{"start\tTestB"}, output: "ok\nfatal error: concurrent map writes\n\ngoroutine 1",
			kind: "fatal error", msg: "concurrent map writes",
		},
		"process ended without a reason": {events: []string{"start\tTestB"}, output: "FAIL"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			r := result{output: tt.output}
			for _, e := range tt.events {
				r.events = append(r.events, strings.Split(e, "\t"))
			}
			h := harmOf(r)
			if tt.kind == "" {
				if h != nil {
					t.Errorf("got %+v, want none", h)
				}

				return
			}
			if h == nil || h.Kind != tt.kind || h.Message != tt.msg || h.Test != "TestB" || !slices.Equal(h.Frames, tt.frames) {
				t.Errorf("got %+v", h)
			}
		})
	}
}

func TestTraceRunsEveryTestWhenUnsure(t *testing.T) {
	times := map[string]time.Duration{"TestSlow": time.Minute, "TestFast": 0, "TestMid": time.Second}
	got := trace([][]string{
		{"at", "c0", "TestSlow"},
		{"at", "c0", "TestFast"},
		{"at", "c1", ""},
		{"at", "c2", "TestNotOnTheList"},
		{"start", "TestFast"},
	}, times)
	all := []string{"TestFast", "TestMid", "TestSlow"}
	want := map[string][]string{"c0": {"TestFast", "TestSlow"}, "c1": all, "c2": all}
	if len(got) != len(want) {
		t.Errorf("got %v", got)
	}
	for id, names := range want {
		if !slices.Equal(got[id], names) {
			t.Errorf("%s: got %v, want %v", id, got[id], names)
		}
	}
}

func TestQuickKeepsAtLeastOne(t *testing.T) {
	times := map[string]time.Duration{"A": time.Second, "B": 2 * time.Second, "C": time.Second, "D": time.Hour}
	for _, tt := range []struct{ in, first, rest string }{
		{"A B C", "A B", "C"},
		{"D A", "D", "A"},
		{"A", "A", ""},
		{"", "", ""},
	} {
		first, rest := quick(strings.Fields(tt.in), times)
		if strings.Join(first, " ") != tt.first || strings.Join(rest, " ") != tt.rest {
			t.Errorf("%q: got %v and %v", tt.in, first, rest)
		}
	}
}

func TestDeliberate(t *testing.T) {
	event := func(kind, frame string) result {
		return result{events: [][]string{{"panic", kind, "closed", "runtime.gopanic|p.go|2", frame, "m.amissCall_c0_0|z.go|9"}}}
	}
	tests := map[string]struct {
		r    result
		want bool
	}{
		"own panic":               {event("value", "example.com/m/sub.F|f.go|1"), true},
		"own panic, dot in path":  {event("value", "example.com/m%2ego.F|f.go|1"), true},
		"runtime error":           {event("runtime", "example.com/m/sub.F|f.go|1"), false},
		"panic in another module": {event("value", "sync.(*WaitGroup).Add|w.go|1"), false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			module := "example.com/m"
			if strings.Contains(name, "dot") {
				module = "example.com/m.go"
			}
			if got := deliberate(tt.r, module); got != tt.want {
				t.Errorf("got %t, want %t", got, tt.want)
			}
		})
	}
}

func TestCured(t *testing.T) {
	const frames = "\truntime.gopanic|p.go|2\texample.com/m.F|f.go|1\tm.amissCall_c0_0|z.go|9"
	tests := map[string]struct {
		events []string
		want   bool
	}{
		"never called":       {nil, false},
		"returned":           {[]string{"start\tTestA", "returned"}, true},
		"returned an error":  {[]string{"start\tTestA", "error\tclosed"}, true},
		"later call crashes": {[]string{"start\tTestA", "returned", "start\tTestA", "panic\truntime\tnil map" + frames}, false},
		"the check panics":   {[]string{"start\tTestA", "panic\tvalue\tclosed" + frames}, true},
		"hangs":              {[]string{"start\tTestA", "hang\tgoroutine 7 [select]:"}, false},
		"ends the process":   {[]string{"start\tTestA"}, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var r result
			for _, e := range tt.events {
				r.events = append(r.events, strings.Split(e, "\t"))
			}
			if got := cured(r, "example.com/m"); got != tt.want {
				t.Errorf("got %t, want %t", got, tt.want)
			}
		})
	}
}

// The generated code is compiled as part of the module under test, by that
// module's language version.
func TestRuntimeWorksInOldModules(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":     "module example.com/old\n\ngo 1.12\n",
		"runtime.go": strings.Replace(runtimeSource, "PACKAGE", "old", 1),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "go", "build", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

// A field that a method sets to nil needs no similar functions.
func TestFollowsTheCause(t *testing.T) {
	const src = `
type T struct { n *int }
func New() *T { n := 1; return &T{n: &n} }
func (t *T) Get() int { return *t.n }
func (t *T) Drop() { t.n = nil }
`
	const handles = "func (t *T) Ready() bool { return t.n != nil }\nfunc (t *T) Gone() bool { return t.n == nil }\n"
	const test = `import "testing"
func TestT(t *testing.T) { if New().Get() != 1 { t.Error("not 1") } }
`
	tests := map[string]struct {
		more, test string
		want       Verdict
		reason     string
	}{
		"another function reckons with it": {handles, "", Confirmed, ""},
		"no other function does":           {"", "", Undecided, "no other function reckons with that state"},
		"few do": {
			handles + "func (t *T) G1() int { return *t.n }; func (t *T) G2() int { return *t.n }; func (t *T) G3() int { return *t.n }\n" +
				"func (t *T) G4() int { return *t.n }; func (t *T) G5() int { return *t.n }; func (t *T) G6() int { return *t.n }", "", Undecided, "few functions reckon with that state",
		},
		"only one does": {"func (t *T) Ready() bool { return t.n != nil }", "", Undecided, "few functions reckon with that state"},
		"a test wants the crash": {
			handles, `func TestGone(t *testing.T) { v := New(); v.Drop(); defer func() { if recover() == nil { t.Error("no panic") } }(); v.Get() }`,
			Dropped, "left out on purpose",
		},
		"ends the value": {
			handles + `func (t *T) Close() { t.n = nil }`, "", Confirmed, "",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := judged(t, src+tt.more, test+tt.test)["T.Get"]
			if f == nil || f.Verdict != tt.want || !strings.HasPrefix(f.Reason, tt.reason) {
				t.Fatalf("got %+v", f)
			}
			if f.Cause == nil || f.Verdict == Confirmed && f.Harm.Made != "T.Drop" {
				t.Errorf("got cause %+v, harm %+v", f.Cause, f.Harm)
			}
		})
	}
	// Something else that Drop does is to blame, not that m is nil.
	got := judged(t, `
type T struct { m map[string]int; k *int }
func New() *T { n := 1; return &T{map[string]int{"a": 1}, &n} }
func (t *T) Ready() bool { return t.m != nil }
func (t *T) Gone() bool { return t.m == nil }
func (t *T) Get() int { return *t.k + len(t.m) }
func (t *T) Drop() { t.m = nil; t.k = none() }
func none() *int { return nil }
`, `import "testing"
func TestT(t *testing.T) { if New().Get() != 2 { t.Error("not 2") } }`)
	if f := got["T.Get"]; f == nil || f.Verdict != Dropped || f.Reason != "it fails the same way with what T.Drop set to nil put back" {
		t.Errorf("another field: got %+v", f)
	}
	// The others look at m, and k is nil at the same time.
	got = judged(t, `
type T struct { m map[string]int; k *int }
func New() *T { n := 1; return &T{map[string]int{"a": 1}, &n} }
func (t *T) Ready() bool { return t.m != nil }
func (t *T) Gone() bool { return t.m == nil }
func (t *T) Get() int { return *t.k + len(t.m) }
func (t *T) Drop() { t.m = nil; t.k = nil }
`, `import "testing"
func TestT(t *testing.T) { if New().Get() != 2 { t.Error("not 2") } }`)
	if f := got["T.Get"]; f == nil || f.Verdict != Confirmed {
		t.Errorf("another field too: got %+v", f)
	}
	// Others cannot get hold of the value that the check is about.
	got = judged(t, `
type T struct { n *int }
var none = &T{}
func New() *T { n := 1; return &T{&n} }
func (t *T) A() int { if t == none { return 0 }; return *t.n }
func (t *T) B() int { if none == t { return 0 }; return *t.n }
func (t *T) C() int { if t == none { return 0 }; return *t.n }
func (t *T) Get() int { return *t.n }
`, `import "testing"
func TestT(t *testing.T) { if New().A()+New().C()+New().B() != 3 || none.A()+none.B()+none.C() != 0 { t.Error("not 3") } }`)
	if f := got["T.Get"]; f == nil || f.Verdict != Undecided || !strings.Contains(f.Reason, "only this package can name") {
		t.Errorf("a value of the package's own: got %+v", f)
	}
	// The caller made the value, and its state cannot be seen from here.
	got = judged(t, closing+`
type u struct { off bool; n *int }
type I interface { A() int }
func (v *u) A() int { if v.off { return 0 }; return *v.n }
func (v *u) B() int { if v.off { return 0 }; return *v.n }
func (v *u) x() int { return *v.n }
func Y() int { n := 1; v := &u{n: &n}; return v.x() }
`, `import "testing"
func TestT(t *testing.T) { n := 1; if (&u{n: &n}).A()+(&u{n: &n}).B()+(&u{off: true}).A()+Y() != 3 { t.Error("not 3") } }`)
	if f := got["u.x"]; f == nil || f.Verdict != Undecided || f.Harm == nil {
		t.Errorf("a value of the caller's own: got %+v", f)
	}
	// Reading a nil map does no harm.
	got = judged(t, `
type T struct { m map[string]int }
func New() *T { return &T{m: map[string]int{}} }
func (t *T) Ready() bool { return t.m != nil }
func (t *T) Gone() bool { return t.m == nil }
func (t *T) Get() int { return t.m["a"] }
func (t *T) Put() { t.m["a"] = 1 }
func (t *T) Drop() { t.m = nil }
`, `import "testing"
func TestT(t *testing.T) { v := New(); v.Put(); if v.Get() != 1 { t.Error("not 1") } }`)
	if got["T.Get"] == nil || got["T.Get"].Verdict != Dropped || got["T.Put"] == nil || got["T.Put"].Verdict != Confirmed {
		t.Errorf("a nil map: got %+v and %+v", got["T.Get"], got["T.Put"])
	}
}

// Values that a test passes come back in a later run as they were.
func TestKeepsPlainArguments(t *testing.T) {
	const src = `
type T struct { n *int; got string }
type Name string
type Level uint8
func (t *T) A() int { if t.n == nil { return 0 }; return *t.n }
func (t *T) B() int { if t.n == nil { return 0 }; return *t.n }
func (t *T) X(%s) { if %s { *t.n = 1 } }
`
	tests := map[string]struct{ param, value, cond string }{
		"string":         {"v string", `"a\tb\n\xff"`, `v == "a\tb\n\xff"`},
		"named string":   {"v Name", `"n"`, `v == "n"`},
		"bytes":          {"v []byte", `[]byte{0, 9, 10}`, `string(v) == "\x00\t\n"`},
		"integer":        {"v int64", "-1 << 63", "v == -1<<63"},
		"named unsigned": {"v Level", "255", "v == 255"},
		"unsigned":       {"v uint64", "1<<64 - 1", "v == 1<<64-1"},
		"float":          {"v float32", "0.1", "v == 0.1"},
		"boolean":        {"v bool", "true", "v"},
		"second":         {"_ int, w string, v string", `1, "w", "v"`, `v == "v" && w == "w"`},
		"none passed":    {"v string", "", `v == ""`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test := `import "testing"
func TestT(t *testing.T) { n := 1; if (&T{n: &n}).A()+(&T{n: &n}).B()+(&T{}).A() != 2 { t.Error("not 2") } }
`
			if tt.value != "" {
				test += "func TestX(t *testing.T) { n := 1; (&T{n: &n}).X(" + tt.value + ") }"
			}
			got := judged(t, fmt.Sprintf(src, tt.param, tt.cond), test)
			if f := got["T.X"]; f == nil || f.Verdict != Confirmed {
				t.Errorf("got %+v", f)
			}
		})
	}
}

// module writes a one-package module and returns its candidates. What follows
// a line "// file 2" in src goes into another file.
func module(t *testing.T, src, tests string) (*scan.Index, *scan.Package, []*scan.Candidate) {
	t.Helper()
	dir := t.TempDir()
	src, more, _ := strings.Cut(src, "// file 2\n")
	for name, text := range map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n", "x.go": "package m\n" + src, "y.go": "package m\n" + more, "x_test.go": "package m\n" + tests,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pkgs, err := scan.Load(dir, "", []string{"."}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	ix := scan.NewIndex(pkgs)

	return ix, pkgs[0], ix.Candidates(pkgs[0], scan.Options{MinSiblings: 2, MinShare: 0.3})
}

const (
	closing = `
type T struct { off bool; n *int }
func (t *T) A() int { if t.off { return 0 }; return *t.n }
func (t *T) B() int { if t.off { return 0 }; return *t.n }
func (t *T) X() int { return *t.n }
`
	closed = `
func TestOpen(t *testing.T) { n := 7; if (&T{n: &n}).A() != 7 { t.Error("not 7") } }
func TestOff(t *testing.T) { if (&T{off: true}).B() != 0 { t.Error("not 0") } }
`
)

// What a test that cannot be used costs: nothing, a note, or the package.
func TestTroublesomeTests(t *testing.T) {
	tests := map[string]struct {
		tests   string
		verdict Verdict
		reason  string
		partial string
	}{
		"all fine":    {"import \"testing\"" + closed, Confirmed, "", ""},
		"one fails":   {"import \"testing\"" + closed + `func TestBad(t *testing.T) { t.Error("always") }`, Confirmed, "", ""},
		"one hangs":   {"import \"testing\"" + closed + `func TestStuck(t *testing.T) { select {} }`, Confirmed, "", "only 2 of 3 tests were used"},
		"one crashes": {"import \"testing\"" + closed + `func TestZ(t *testing.T) { panic("no") }`, Confirmed, "", "only 2 of 3 tests were used"},
		"one is slow": {
			"import (\"testing\"; \"time\")" + closed + `func TestSlow(t *testing.T) { time.Sleep(2500 * time.Millisecond) }
			func TestStuck(t *testing.T) { select {} }`, Confirmed, "", "only 2 of 4 tests were used",
		},
		"one calls it very often": {
			"import \"testing\"" + closed + `func TestHot(t *testing.T) { n := 1; v := &T{n: &n}; for i := 0; i < 5e6; i++ { v.A() } }`, Confirmed, "", "",
		},
		"all hang":     {`import "testing"; func TestStuck(t *testing.T) { select {} }`, Unknown, "none of the package's tests finish", ""},
		"no tests":     {"", Unknown, "the package has no tests", ""},
		"no bad state": {`import "testing"; func TestA(t *testing.T) { n := 1; (&T{n: &n}).A(); (&T{n: &n}).B() }`, Unknown, "no test puts a value in the state", ""},
		"no other state": {
			`import "testing"; func TestA(t *testing.T) { (&T{off: true}).A(); (&T{off: true}).B() }`, Unknown, "no test calls a sibling in a normal state", "",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ix, p, cands := module(t, closing, tt.tests)
			if name == "no tests" {
				if err := os.Remove(filepath.Join(p.Dir, "x_test.go")); err != nil {
					t.Fatal(err)
				}
			}
			fs, err := Package(t.Context(), ix, p, cands, nil, Options{Timeout: 4 * time.Second, Probe: true, Verbose: io.Discard})
			if err != nil || len(fs) != 1 {
				t.Fatalf("%d findings, error %v", len(fs), err)
			}
			f := fs[0]
			if f.Verdict != tt.verdict || !strings.Contains(f.Reason, tt.reason) || !strings.HasPrefix(f.Partial, tt.partial) || (f.Partial == "") != (tt.partial == "") {
				t.Errorf("got %s, reason %q, partial %q, not called: %q", f.Verdict, f.Reason, f.Partial, f.NoProbe())
			}
		})
	}
}

func TestArguments(t *testing.T) {
	const guard = "{ if t.off { return }; *t.n++ }\n"
	tests := map[string]struct{ sibling, x, call string }{
		"none":                     {"()", "()", "p0.X()"},
		"same name":                {"(a, b string)", "(b string)", "p0.X(p1)"},
		"other name":               {"(a string)", "(b string)", `p0.X(string(amissKeptString("c0.0")))`},
		"other name, own type":     {"(a []int)", "(b []int)", "p0.X(p1)"},
		"two to choose from":       {"(a, b []int)", "(c []int)", "p0.X(*new([]int))"},
		"each once":                {"(a []int)", "(a, b []int)", "p0.X(p1, *new([]int))"},
		"unnamed":                  {"(_ []int)", "(b []int)", "p0.X(*new([]int))"},
		"number":                   {"()", "(i int)", `p0.X(int(amissKeptInt("c0.0")))`},
		"rest":                     {"(a ...int)", "(a ...int)", "p0.X(p1...)"},
		"no rest":                  {"()", "(k int, a ...string)", `p0.X(int(amissKeptInt("c0.0")))`},
		"context":                  {"()", "(c context.Context)", "p0.X(amisspkg_context_.Background())"},
		"reader and writer":        {"()", "(r io.Reader, w io.Writer)", "p0.X(amisspkg_io_.LimitReader(nil, 0), amisspkg_io_.Discard)"},
		"struct":                   {"()", "(o *O)", "p0.X(new(O))"},
		"pointer to something":     {"()", "(o *int)", "p0.X(*new(*int))"},
		"function":                 {"()", "(f func(string, int) (int, error))", "p0.X(func(_ string, _ int) (int, error) { return *new(int), *new(error) })"},
		"function taking a rest":   {"()", "(f func(string, ...int))", "p0.X(func(_ string, _ ...int) () { return  })"},
		"function taking a slice":  {"()", "(f func([]int, string))", "p0.X(func(_ []int, _ string) () { return  })"},
		"receiver without pointer": {"()", "()", "p0.X()"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			src := `import ("context"; "io")
				var _, _ = context.Background, io.EOF
				type O struct { k int }
				type T struct { off bool; n *int }
				` + fmt.Sprintf("func (t *T) A%s %sfunc (t *T) B%s %sfunc (t *T) X%s { *t.n++ }", tt.sibling, guard, tt.sibling, guard, tt.x)
			ix, p, cands := module(t, src, "")
			if len(cands) != 1 {
				t.Fatalf("%d candidates", len(cands))
			}
			b, err := prepare(ix, p, cands, t.TempDir())
			if err != nil || len(b.tries) != 1 {
				t.Fatalf("error %v", err)
			}
			probes := b.tries[0].probes
			if len(probes) != 2 {
				t.Fatalf("%d probes: %s", len(probes), b.tries[0].noProbe)
			}
			if !strings.Contains(probes[0].call, tt.call+"; amissReturned() }") {
				t.Errorf("got %s, want %s", probes[0].call, tt.call)
			}
			if probes[0].guessed != strings.Contains(tt.call, "KeptInt") {
				t.Errorf("made up a number: %t", probes[0].guessed)
			}
		})
	}
}

func TestMergeKeepsTheInnermost(t *testing.T) {
	guard, other := &scan.Guard{Key: "k"}, &scan.Guard{Key: "j"}
	finding := func(g *scan.Guard, name string, frames ...string) *Finding {
		c := &scan.Candidate{Func: &scan.Func{Name: name}, Siblings: []*scan.Guard{g}}

		return &Finding{Try: &Try{Candidate: c}, Verdict: Confirmed, Harm: &Harm{Kind: "panic", Frames: frames}}
	}
	inner := finding(guard, "In", "lib.F|l.go|1", "m.In|x.go|5")
	fs := []*Finding{
		finding(guard, "Out", "lib.F|l.go|1", "m.In|x.go|5", "m.Out|x.go|9"),
		inner,
		finding(guard, "Elsewhere", "lib.F|l.go|2", "m.In|x.go|6", "m.Elsewhere|x.go|20"),
		finding(guard, "NotInside", "lib.F|l.go|1", "m.mid|x.go|30", "m.NotInside|x.go|31"),
		finding(other, "OtherCheck", "lib.F|l.go|1", "m.In|x.go|5", "m.OtherCheck|x.go|40"),
		finding(guard, "NoFrames"),
	}
	merge(nil, fs)
	for _, f := range fs {
		want := Confirmed
		if f.Func.Name == "Out" {
			want = Dropped
		}
		if f.Verdict != want {
			t.Errorf("%s: %s %s", f.Func.Name, f.Verdict, f.Reason)
		}
	}
}

// A finding that has most functions against it gives way to an earlier one,
// whatever check either is about.
func TestMergeWithEarlier(t *testing.T) {
	finding := func(key, name string, frames ...string) *Finding {
		c := &scan.Candidate{Func: &scan.Func{Name: name}, Siblings: []*scan.Guard{{Key: key}}, Outvoted: key == "few"}

		return &Finding{Try: &Try{Candidate: c}, Verdict: Confirmed, Harm: &Harm{Kind: "panic", Frames: frames}}
	}
	early := finding("most", "Early", "m.In|x.go|5", "m.Mid|x.go|7", "m.Early|x.go|9")
	mid := finding("few", "Mid", "m.In|x.go|5", "m.Mid|x.go|7")
	late := finding("few", "Late", "m.In|x.go|5", "m.Mid|x.go|7", "m.Early|x.go|9", "m.Late|x.go|11")
	merge([]*Finding{early}, []*Finding{late, mid})
	if early.Verdict != Confirmed || mid.Verdict != Dropped || late.Verdict != Dropped {
		t.Errorf("early %s, mid %s, late %s", early.Verdict, mid.Verdict, late.Verdict)
	}

	// Found later, but further in: the one to fix if it lacks the same check.
	for _, key := range []string{"few", "most"} {
		outer := finding(key, "Outer", "m.In|x.go|5", "m.Mid|x.go|7", "m.Outer|x.go|9")
		outer.Outvoted = false
		inner := finding("few", "Mid", "m.In|x.go|5", "m.Mid|x.go|7")
		merge([]*Finding{outer}, []*Finding{inner})
		if same := key == "few"; (outer.Verdict == Dropped) != same || (inner.Verdict == Dropped) == same {
			t.Errorf("same check %t: outer %s, inner %s", same, outer.Verdict, inner.Verdict)
		}
	}
}

func TestWaited(t *testing.T) {
	const lock, other = "hang\tgoroutine 7 [sync.Mutex.Lock]:", "hang\tgoroutine 7 [select]:"
	for name, tt := range map[string]struct {
		events []string
		want   bool
	}{
		"never ends":                  {[]string{"start\tTestA", lock, "stuck"}, false},
		"ends later":                  {[]string{"start\tTestA", other, "returned", "late"}, true},
		"the tests end first":         {[]string{"start\tTestA", other}, false},
		"the tests end first, a lock": {[]string{"start\tTestA", lock}, true},
		"does not hang":               {[]string{"start\tTestA", "returned"}, false},
	} {
		var r result
		for _, e := range tt.events {
			r.events = append(r.events, strings.Split(e, "\t"))
		}
		if got := waited(r); got != tt.want {
			t.Errorf("%s: got %t, want %t", name, got, tt.want)
		}
		if got := harmOf(r) != nil; name != "does not hang" && got == tt.want {
			t.Errorf("%s: harm %t", name, got)
		}
	}
}

func TestHead(t *testing.T) {
	const downloads = "go: downloading a v1\ngo: downloading b v1\n"
	for in, want := range map[string]string{downloads + "error": "error", downloads + "too long": "too lo...", "": ""} {
		if got := head(in, 6); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestAliasOf(t *testing.T) {
	if got := aliasOf("a.zA-Z/v09{[@`:"); got != "amisspkg_a_zA_Z_v09______" {
		t.Error(got)
	}
}

func judged(t *testing.T, src, tests string) map[string]*Finding {
	t.Helper()
	ix, p, cands := module(t, src, tests)
	fs, err := Package(t.Context(), ix, p, cands, nil, Options{Timeout: 10 * time.Second, Probe: true, Verbose: t.Output()})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*Finding{}
	for _, f := range fs {
		if out[f.Func.Name] == nil { // the ones that need siblings come first
			out[f.Func.Name] = f
		}
	}

	return out
}

// No test uses a closed value, but the module says how to close one.
func TestMakesTheState(t *testing.T) {
	const src = `
import ("context"; "errors")
var _ = context.Background
type T struct { closed bool; c chan int; n *int; s int }
func New() *T { n := 1; return &T{c: make(chan int), n: &n} }
func (t *T) A() error { if t.closed { return errors.New("closed") }; *t.n = 2; close(make(chan int)); return nil }
func (t *T) B() error { if t.closed { return errors.New("closed") }; *t.n = 3; return nil }
func (t *T) Get() int { return *t.n }
`
	const test = `import "testing"
func TestT(t *testing.T) { v := New(); if v.A() != nil || v.B() != nil { t.Error("failed") } }`
	tests := map[string]struct {
		closer string
		want   map[string]Verdict
		made   string
	}{
		"closes": {
			`func (t *T) Close() { t.closed = true; t.n = nil; close(t.c) }`,
			map[string]Verdict{"T.Close": Confirmed, "T.Get": Confirmed}, "T.Close",
		},
		"closes in a helper": {
			`func (t *T) Close(ctx context.Context) { t.stop() }
			func (t *T) stop() { t.closed = true; t.n = nil }`,
			map[string]Verdict{"T.Get": Confirmed}, "T.Close",
		},
		"needs an argument": {
			`func (t *T) Close(now bool) { t.closed = true; t.n = nil }`, map[string]Verdict{"T.Get": Unknown}, "",
		},
		"not for others to call": {
			`func (t *T) close() { t.closed = true; t.n = nil }`, map[string]Verdict{"T.Get": Unknown}, "",
		},
		"does not close": {
			`func (t *T) Close() { t.closed = t.s > 0; t.n = nil }`, map[string]Verdict{"T.Get": Unknown}, "",
		},
		"crashes itself": {
			`func (t *T) Close() { t.closed = true; panic("no") }`, map[string]Verdict{"T.Get": Unknown}, "",
		},
		"second one closes": {
			`func (t *T) Abort() { t.closed = false; t.n = nil }
			func (t *T) Close() { t.closed = t.s == 0; t.n = nil }`,
			map[string]Verdict{"T.Get": Confirmed}, "T.Close",
		},
		"harmless": {
			`func (t *T) Close() { t.closed = true }`, map[string]Verdict{"T.Get": Dropped, "T.Close": Dropped}, "",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := judged(t, src+tt.closer, test)
			for f, want := range tt.want {
				if got[f] == nil {
					t.Errorf("%s is not a candidate", f)
				} else if h := got[f].Harm; got[f].Verdict != want || (h == nil) != (tt.made == "") || h != nil && h.Made != tt.made {
					t.Errorf("%s: got %s, reason %q, not called: %q, harm %+v", f, got[f].Verdict, got[f].Reason, got[f].NoProbe(), h)
				}
			}
		})
	}
}

func TestGenericTypes(t *testing.T) {
	got := judged(t, `
import "cmp"
type T[K cmp.Ordered, V interface{ ~int | ~string }] struct { off bool; m map[K]*V }
func (t *T[K, V]) A(k K) V { if t.off { return *new(V) }; return *t.m[k] }
func (t *T[Q, V]) B(k Q) V { if t.off { return *new(V) }; return *t.m[k] }
func (t *T[A, B]) X(k A) B { return *t.m[k] }
func (t *T[A, B]) Y(f func(A) B, k A) B { _ = f(k); return *t.m[k] }
func Z[K cmp.Ordered, V ~int](t *T[K, V]) V { return *t.m[*new(K)] }
`, `import "testing"
func TestT(t *testing.T) {
	n := 3
	on := &T[string, int]{m: map[string]*int{"a": &n}}
	if on.A("a") != 3 || on.B("a") != 3 { t.Error("not 3") }
	if (&T[string, int]{off: true}).B("a") != 0 { t.Error("not 0") }
}`)
	for _, name := range []string{"T.X", "T.Y"} {
		if f := got[name]; f == nil || f.Verdict != Confirmed {
			t.Errorf("%s: got %+v", name, f)
		}
	}
}

func TestOnePackageTestsAnother(t *testing.T) {
	const user = `package %s_test
import ("testing"; "example.com/m")
func TestOpen(t *testing.T) { n := 7; if m.New(&n).A() != 7 { t.Error("not 7") } }
func TestOff(t *testing.T) { if m.New(nil).B() != 0 { t.Error("not 0") }; %s }
`
	const src = closing + "func New(n *int) *T { return &T{off: n == nil, n: n} }\n"
	crashes := `defer func() { if recover() == nil { t.Error("does not crash") } }(); m.New(nil).X()`
	tests := map[string]struct {
		own, user, second string
		verdict           Verdict
		reason            string
	}{
		"no tests of its own":        {"", "", "", Confirmed, ""},
		"tests that do not reach it": {`import "testing"; func TestNothing(t *testing.T) {}`, "", "", Confirmed, ""},
		"others want the crash":      {"", crashes, "", Dropped, "TestOff fails with the check added"},
		"its own want the crash": {
			`import "testing"; func TestX(t *testing.T) { defer func() { if recover() == nil { t.Error("does not crash") } }(); New(nil).X() }`,
			"", "", Dropped, "TestX fails with the check added",
		},
		"nobody has tests": {"", "-", "", Unknown, "the package has no tests"},
		"its own see it crash in a normal state too": {
			`import "testing"
			func TestOpen(t *testing.T) { t.Skip(); New(nil).X() }
			func TestA(t *testing.T) { if New(new(int)).A()+(&T{off: true}).B() != 0 || (&T{}).off { t.Error("not 0") }; func() { defer func() { _ = recover() }(); (&T{}).A() }() }`,
			"", "", Unknown, sameInNormal,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			files := map[string]string{"go.mod": "module example.com/m\n\ngo 1.21\n", "x.go": "package m\n" + src}
			if tt.own != "" {
				files["x_test.go"] = "package m\n" + tt.own
			}
			if tt.user != "-" {
				files["use/use_test.go"] = fmt.Sprintf(user, "use", tt.user)
			}
			for f, text := range files {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, f), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pkgs, err := scan.Load(dir, "", []string{"./..."}, t.Output())
			if err != nil {
				t.Fatal(err)
			}
			ix := scan.NewIndex(pkgs)
			cands := ix.Candidates(pkgs[0], scan.Options{MinSiblings: 2, MinShare: 0.3})
			fs, err := Package(t.Context(), ix, pkgs[0], cands, nil, Options{Timeout: 10 * time.Second, Probe: true, Verbose: t.Output()})
			if err != nil || len(fs) != 1 || fs[0].Func.Name != "T.X" {
				t.Fatalf("%d findings, error %v", len(fs), err)
			}
			if fs[0].Verdict != tt.verdict || !strings.Contains(fs[0].Reason, tt.reason) {
				t.Errorf("got %s, reason %q, not called: %q", fs[0].Verdict, fs[0].Reason, fs[0].NoProbe())
			}
		})
	}
}

// The package variable all needs T.A, whose edited text would need all.
func TestInitializationCycle(t *testing.T) {
	got := judged(t, closing+`
type U struct { off bool; n *int }
var all = []func(*U) int{(*U).A}
func (u *U) A() int { if u.off { return 0 }; return *u.n }
func (u *U) B() int { if u.off { return 0 }; return *u.n }
// file 2
func (u *U) X() int { return *u.n + len(all) }
`, `import "testing"`+closed)
	if f := got["T.X"]; f == nil || f.Verdict != Confirmed {
		t.Errorf("T.X: got %+v", f)
	}
	if f := got["U.X"]; f == nil || f.Verdict != Unknown || !strings.Contains(f.Reason, "initialization cycle") {
		t.Errorf("U.X: got %+v", f)
	}
}

func TestNilBehindAHelper(t *testing.T) {
	src := `
import "errors"
type T struct { n *int }
func valid(t *T) error { if t == nil || t.n == nil { return errors.New("bad") }; return nil }
func A(t *T) int { if err := valid(t); err != nil { return 0 }; return *t.n }
func B(t *T) int { if err := valid(t); err != nil { return 0 }; return *t.n }
func X(t *T) int { return *t.n }
`
	for value, want := range map[string]Verdict{"nil": Undecided, "&T{}": Confirmed} {
		got := judged(t, src, `import "testing"
func TestT(t *testing.T) { n := 1; if A(&T{n: &n})+B(&T{n: &n}) != 2 { t.Error("not 2") }; if A(`+value+`) != 0 { t.Error("not 0") } }`)
		if f := got["X"]; f == nil || f.Verdict != want {
			t.Errorf("%s: got %+v", value, f)
		}
	}
}

func TestOneCrashTwoChecks(t *testing.T) {
	ix, p, cands := module(t, `
type T struct { off bool; n *int }
func (t *T) A() int { if t.off || t.n == nil { return 0 }; return *t.n }
func (t *T) B() int { if t.off || t.n == nil { return 0 }; return *t.n }
func (t *T) X() int { return *t.n }
`, `import "testing"
func TestT(t *testing.T) { n := 1; if (&T{n: &n}).A()+(&T{n: &n}).B()+(&T{}).A()+(&T{off: true, n: nil}).B() != 2 { t.Error("not 2") } }`)
	fs, err := Package(t.Context(), ix, p, cands, nil, Options{Timeout: 10 * time.Second, Probe: true})
	if err != nil || len(fs) != 2 {
		t.Fatalf("%d findings, error %v", len(fs), err)
	}
	if fs[0].Verdict != Confirmed || fs[1].Verdict != Dropped || !strings.HasPrefix(fs[1].Reason, "same crash as without") {
		t.Errorf("got %s %q and %s %q", fs[0].Verdict, fs[0].Reason, fs[1].Verdict, fs[1].Reason)
	}
}

// The siblings run with their caller's lock held, so a function that takes the
// lock itself waits for that caller, not for ever.
func TestWaitsForTheCallersLock(t *testing.T) {
	const src = `
import "sync"
type T struct { mu sync.Mutex; off, ran bool; c chan bool }
func (t *T) A() int { t.mu.Lock(); defer t.mu.Unlock(); return t.a() }
func (t *T) B() int { t.mu.Lock(); defer t.mu.Unlock(); return t.b() }
func (t *T) a() int { if t.off { return 0 }; return cap(t.c) + 1 }
func (t *T) b() int { if t.off { return 0 }; return cap(t.c) + 2 }
`
	for name, tt := range map[string]struct {
		x       string
		verdict Verdict
		reason  string
	}{
		"waits":     {`func (t *T) X() { t.mu.Lock(); t.ran = cap(t.c) == 0; t.mu.Unlock() }`, Unknown, "it had to wait for the function that called the sibling"},
		"deadlocks": {`func (t *T) X() { t.ran = <-t.c }`, Confirmed, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := judged(t, src+tt.x, `import "testing"
func TestT(t *testing.T) { c := make(chan bool); close(c); if (&T{c: c}).A()+(&T{c: c}).B()+(&T{off: true}).A()+(&T{off: true}).B() != 3 { t.Error("not 3") } }`)
			if f := got["T.X"]; f == nil || f.Verdict != tt.verdict || f.Reason != tt.reason {
				t.Errorf("got %+v", f)
			}
		})
	}
}

// Tests that never finish cannot remove what they wrote.
func TestLeavesNoTemporaryFiles(t *testing.T) {
	tmp := t.TempDir()
	ix, p, cands := module(t, closing, `import ("os"; "testing")`+closed+`
		func TestStuck(t *testing.T) { if _, err := os.MkdirTemp("", "left"); err != nil { t.Fatal(err) }; select {} }`)
	t.Setenv("TMPDIR", tmp)
	fs, err := Package(t.Context(), ix, p, cands, nil, Options{Timeout: 3 * time.Second, Probe: true})
	if err != nil || len(fs) != 1 || fs[0].Verdict != Confirmed {
		t.Fatalf("%d findings, error %v", len(fs), err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) > 0 {
		t.Errorf("left %v, error %v", left, err)
	}
}
