package scan

import (
	"slices"
	"strings"
	"testing"
)

// What X lacks, if anything, when T has the methods in src besides Use, which
// needs t.n.
func TestCauses(t *testing.T) {
	const reset = "func (t *T) Reset() { t.n = nil }\n"
	tests := map[string]struct {
		src  string
		want string // condition, methods; and who looks out for it
	}{
		"set to nil":                    {reset, "t.n == nil after Reset"},
		"set to nil in a helper":        {"func (t *T) Reset() { t.reset() }\nfunc (t *T) reset() { t.n = nil }", "t.n == nil after Reset reset"},
		"set to nil by a function":      {"func (t *T) Reset() { reset(t) }\nfunc reset(t *T) { t.n = nil }", "t.n == nil after Reset"},
		"set to nil with others":        {"func (t *T) Reset() { t.i, t.n = 0, nil }", "t.n == nil after Reset"},
		"set again":                     {"func (t *T) Reset() { t.n = nil; t.n = new(int) }", ""},
		"set again after a helper":      {"func (t *T) Reset() { t.reset(); t.n = new(int) }\nfunc (t *T) reset() { t.n = nil }", "t.n == nil after reset"},
		"set to nil last":               {"func (t *T) Reset() { t.n = new(int); t.n = nil }", "t.n == nil after Reset"},
		"another field":                 {"func (t *T) Reset() { t.m = nil }", ""},
		"another value":                 {"func (t *T) Reset() { u := &T{}; u.n = nil }", ""},
		"not nil":                       {"func (t *T) Reset() { t.i = 0 }", ""},
		"a slice":                       {"func (t *T) Reset() { t.l = nil }\nfunc (t *T) X() { t.l[0] = 1 }", ""},
		"somebody looks":                {reset + "func (t *T) A() { if t.n != nil { println(*t.n) } }", "t.n == nil after Reset, A looks"},
		"a flag goes with it":           {"func (t *T) Reset() { t.n = nil; t.off = true }\nfunc (t *T) A() { if t.off { return }; println(*t.n) }", "t.n == nil after Reset, A looks"},
		"a flag that means the reverse": {"func (t *T) Reset() { t.n = nil; t.off = false }\nfunc (t *T) A() { if t.off { return }; println(*t.n) }", "t.n == nil after Reset"},
		"inside another field":          {"func (t *T) Reset() { t.in.n = nil }\nfunc (t *T) X() { println(*t.in.n) }", "t.in.n == nil after Reset"},
		"behind a pointer":              {"func (t *T) Reset() { t.p.n = nil }\nfunc (t *T) X() { println(*t.p.n) }", "t.p != nil && t.p.n == nil after Reset"},
		"not set at first":              {"func (t *T) Load() { t.k = new(int) }\nfunc (t *T) X() { println(*t.k) }", ""},
	}
	uses := map[string]struct {
		body string
		want bool
	}{
		"reads":             {"println(*t.n)", true},
		"passes it on":      {"f(t.n)", true},
		"writes through it": {"*t.n = 1", true},
		"in a condition":    {"if *t.n > 0 { println() }", true},
		"in a helper":       {"t.help()", true},
		"looks first":       {"if t.n != nil { println(*t.n) }", false},
		"only looks":        {"println(t.n == nil)", false},
		"sets it":           {"t.n = new(int); println(*t.n)", false},
		"does not use it":   {"println(t.i)", false},
	}
	const head = `type In struct { n *int }
		type T struct { n, k *int; i int; m map[int]int; l []int; off bool; in In; p *In }
		func f(*int) {}
		func (t *T) help() { println(*t.n) }
		`
	check := func(t *testing.T, src, want string) {
		t.Helper()
		ix, pkgs := load(t, "", head+src)
		got := ""
		for _, c := range ix.Candidates(pkgs[0], Options{MinSiblings: 9}) {
			if c.Func.Name != "T.X" {
				continue
			}
			names := func(fs []*Func) string {
				var out []string
				for _, f := range fs {
					out = append(out, strings.TrimPrefix(f.Name, "T."))
				}

				return strings.Join(out, " ")
			}
			got += c.Check() + " after " + names(c.Cause.By)
			if len(c.Cause.Handled) > 0 {
				got += ", " + names(c.Cause.Handled) + " looks"
			}
		}
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(tt.src, ") X()") {
				tt.src += "\nfunc (t *T) X() { println(*t.n) }"
			}
			check(t, tt.src, tt.want)
		})
	}
	for name, tt := range uses {
		t.Run(name, func(t *testing.T) {
			want := ""
			if tt.want {
				want = "t.n == nil after Reset"
			}
			check(t, reset+"func (t *T) X() { "+tt.body+" }", want)
		})
	}
	t.Run("one for each way", func(t *testing.T) {
		check(t, "func (t *T) Reset() { t.n, t.m = nil, nil }\nfunc (t *T) X() { println(*t.n, t.m) }", "t.m == nil after Reset")
	})
	t.Run("it starts with the check itself", func(t *testing.T) {
		check(t, "func (t *T) Reset() { t.n = nil; t.off = true }\nfunc (t *T) X() { if t.off { return }; println(*t.n) }", "")
	})
}

func TestCausePastes(t *testing.T) {
	tests := map[string]struct {
		result string
		want   []string
	}{
		"nothing": {"", []string{"return\n}"}},
		"values":  {"(int, *T)", []string{"return 0, nil\n}"}},
		"others":  {"(T, [2]bool, bool, float64)", []string{"return T{}, [2]bool{}, false, 0\n}"}},
		"error":   {"(int, error)", []string{`return 0, errors.New("T.n is nil")` + "\n}", "return 0, nil\n}"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			ix, pkgs := load(t, "", "type T struct { n *int }\nfunc (t *T) Reset() { t.n = nil }\nfunc (x *T) X() "+tt.result+" { println(*x.n); panic(1) }")
			cands := ix.Candidates(pkgs[0], Options{MinSiblings: 2})
			if len(cands) != 1 {
				t.Fatalf("%d candidates", len(cands))
			}
			var got []string
			for _, p := range cands[0].Cause.Pastes(cands[0].Func) {
				if p.If != "if (x.n == nil)" {
					t.Errorf("the check is %q", p.If)
				}
				got = append(got, strings.TrimPrefix(p.Text, "if x.n == nil {\n\t"))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
