package trial

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func reproduced(t *testing.T, src, tests string) map[string]*Finding {
	t.Helper()
	ix, p, cands := module(t, src, tests)
	fs, err := Package(t.Context(), ix, p, cands, nil, Options{Timeout: 10 * time.Second, Probe: true, Repro: true, Verbose: t.Output()})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*Finding{}
	for _, f := range fs {
		if out[f.Func.Name] == nil {
			out[f.Func.Name] = f
		}
	}

	return out
}

const reproSource = `
import ("errors"; "strings")
type T struct { closed bool; n *int }
type Name string
type Info interface{ Len() int }
type info struct { t *T }
func (i info) Len() int { return *i.t.n }
func New() (*T, error) { n := 1; return &T{n: &n}, nil }
func (t *T) Close() error { if t.closed { return errors.New("twice") }; t.closed = true; t.n = nil; return nil }
func (t *T) A() error { if t.closed { return errors.New("closed") }; *t.n = 2; return nil }
func (t *T) B() error { if t.closed { return errors.New("closed") }; *t.n = 3; return nil }
`

func TestReproduces(t *testing.T) {
	tests := map[string]struct {
		more, test string
		want       string // the body of the test
		patch      string // or the call in the source, and the test to run
	}{
		"after a method": {
			`func (t *T) X() int { return *t.n }`,
			`func TestT(t *testing.T) {
	v, err := New()
	if err != nil { t.Fatal(err) }
	if err := v.A(); err != nil { t.Fatal(err) }
	if v.B() != nil { t.Fatal("B") }
	if v.X() != 3 { t.Fatal("X") }
}`,
			"v, _ := New(); v.Close(); v.X()", "",
		},
		"closed by the test": {
			`func (t *T) X() int { return *t.n }`,
			`func TestT(t *testing.T) {
	w, _ := New()
	if w.A() != nil || w.B() != nil { t.Fatal() }
	v, err := New()
	if err != nil { t.Fatal(err) }
	err = v.Close()
	if err != nil { t.Fatal(err) }
	if err = v.B(); err == nil { t.Fatal("B") }
}`,
			"v, _ := New(); v.Close(); v.X()", "",
		},
		"with the test's own argument": {
			`func (t *T) X(s []string) int { m := 0; for range s { m += *t.n }; return m }`,
			`func TestT(t *testing.T) {
	v, _ := New()
	if v.A() != nil || v.B() != nil { t.Fatal() }
	list := strings.Split("a b", " ")
	if v.X(list) != 6 { t.Fatal("X") }
}
var _ = strings.Split`,
			`v, _ := New(); list := strings.Split("a b", " "); v.Close(); v.X(list)`, "",
		},
		"with a value a test passed elsewhere": {
			`func (t *T) X(s Name) int { if s == "" { return 0 }; return *t.n }`,
			`func TestT(t *testing.T) {
	v, _ := New()
	if v.A() != nil || v.B() != nil { t.Fatal() }
	v.Close()
	if v.B() == nil { t.Fatal("B") }
}
func TestX(t *testing.T) { check(t, "a\tb") }
func check(t *testing.T, s Name) { v, _ := New(); if v.X(s) != 1 { t.Fatal("X") } }
`,
			`v, _ := New(); v.Close(); v.X("a\tb")`, "",
		},
		"a result that crashes": {
			`func (t *T) X() (Info, error) { return info{t}, nil }`,
			`func TestT(t *testing.T) { v, _ := New(); if v.A() != nil || v.B() != nil { t.Fatal() } }`,
			"v, _ := New(); v.Close(); got, _ := v.X(); got.Len()", "",
		},
		"in a loop": {
			`func (t *T) X() int { return *t.n }`,
			`func TestT(t *testing.T) {
	for _, s := range []string{"a", "b"} {
		t.Run(s, func(t *testing.T) {
			v, _ := New()
			if err := v.A(); err != nil { t.Fatal(err) }
			if err := v.B(); err != nil { t.Fatal(err) }
		})
	}
}`,
			`for _, s := range []string{"a", "b"} { t.Run(s, func(t *testing.T) { v, _ := New(); v.Close(); v.X() }) }`, "",
		},
		"never in the test's hands": {
			`func (t *T) X() int { return *t.n }
			func use() error { v, _ := New(); if err := v.A(); err != nil { return err }; return v.B() }`,
			`func TestT(t *testing.T) { if use() != nil { t.Fatal() } }`,
			"", "if !(t.closed) { t.Close(); t.X() } TestT",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head := "import \"testing\"\n"
			if strings.Contains(tt.test, "strings.") {
				head += "import \"strings\"\n"
			}
			f := reproduced(t, reproSource+"var _ = strings.Cut\n"+tt.more, head+tt.test)["T.X"]
			if f == nil || f.Verdict != Confirmed || f.Repro == nil {
				t.Fatalf("got %+v", f)
			}
			r := f.Repro
			oneLine := func(s string) string { return strings.Join(strings.Fields(s), " ") }
			if tt.patch != "" {
				if got := oneLine(strings.ReplaceAll(r.Patch, "Close()", "Close();")) + " " + r.Run; got != tt.patch || r.Test != "" {
					t.Errorf("got %q in %s, want %q", got, r.In, tt.patch)
				}
			} else {
				_, body, _ := strings.Cut(r.Test, "func TestAmiss(t *testing.T) {")
				body = strings.TrimSuffix(strings.TrimSpace(body), "}")
				if got, want := strings.Fields(body), strings.Fields(strings.ReplaceAll(tt.want, ";", "")); !slices.Equal(got, want) {
					t.Errorf("got\n%s", r.Test)
				}
			}
			if !strings.Contains(r.Output, "invalid memory address") || !strings.Contains(r.Output, "x.go:") {
				t.Errorf("output %q", r.Output)
			}
			if !r.Fixed {
				t.Error("the check was not seen to cure it")
			}
		})
	}
}

func TestReproducesHang(t *testing.T) {
	t.Parallel()
	f := reproduced(t, reproSource+"var _ = strings.Cut\nfunc (t *T) X() { if t.n == nil { select {} } }",
		`import "testing"
func TestT(t *testing.T) { v, _ := New(); if v.A() != nil || v.B() != nil { t.Fatal() }; v.X() }`)["T.X"]
	if f == nil || f.Verdict != Confirmed || f.Repro == nil || !strings.Contains(f.Repro.Output, "timed out") || !f.Repro.Fixed {
		t.Fatalf("got %+v", f)
	}
}

func TestTidy(t *testing.T) {
	tests := map[string]struct{ text, out, want string }{
		"import":            {"import (\n\t\"fmt\"\n\t\"os\"\n)", `x.go:2:2: "fmt" imported and not used`, "import (\n\t\"os\"\n)"},
		"named import":      {"import (\n\tf \"fmt\"\n)", `x.go:2:2: "fmt" imported as f and not used`, "import (\n)"},
		"variables":         {"a, b, c := f()", "x.go:1:1: declared and not used: a\nx.go:1:4: declared and not used: b", "_, _, c := f()"},
		"nothing new":       {"_ := f()", "x.go:1:3: no new variables on left side of :=", "_ = f()"},
		"only assigned":     {"n, err = f()", "x.go:1:4: undefined: err", "n, _ = f()"},
		"used":              {"n = f(err)", "x.go:1:7: undefined: err", "n = f(err)"},
		"out of range":      {"a := 1", "x.go:9:9: declared and not used: a", "a := 1"},
		"nothing to change": {"a := 1", "ok", "a := 1"},
	}
	for name, tt := range tests {
		if got := tidy(tt.text, tt.out); got != tt.want {
			t.Errorf("%s: got %q, want %q", name, got, tt.want)
		}
	}
}
