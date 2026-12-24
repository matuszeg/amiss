package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matuszeg/amiss/internal/trial"
)

func runJSON(t *testing.T, wantCode int, args ...string) map[string]item {
	t.Helper()
	var out, errs bytes.Buffer
	if code := run(t.Context(), append([]string{"-json"}, args...), &out, &errs); code != wantCode {
		t.Fatalf("exit code %d, want %d\n%s%s", code, wantCode, out.String(), errs.String())
	}
	var items []item
	if err := json.Unmarshal(out.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	got := map[string]item{}
	for _, it := range items {
		if strings.HasSuffix(it.Check, "closed") {
			got[it.Function] = it
		}
	}

	return got
}

func TestVerdicts(t *testing.T) {
	before, err := os.ReadFile("testdata/store/store.go")
	if err != nil {
		t.Fatal(err)
	}
	got := runJSON(t, 1, "-min-share=0.3", "-C", "testdata/store")

	tests := map[string]struct {
		verdict trial.Verdict
		reason  string
		harm    string
		silent  bool
	}{
		"Store.Size":   {verdict: trial.Confirmed, harm: "nil pointer dereference"},
		"Store.Close":  {verdict: trial.Confirmed, harm: "close of closed channel"},
		"Store.Wait":   {verdict: trial.Confirmed, harm: "chan receive"},
		"Store.Info":   {verdict: trial.Confirmed, harm: "nil pointer dereference"},
		"Store.Flush":  {verdict: trial.Confirmed, harm: "unlock of unlocked mutex"},
		"Store.Count":  {verdict: trial.Dropped, reason: "same crash as Store.Size", harm: "nil pointer dereference"},
		"Store.Double": {verdict: trial.Confirmed, harm: "nil pointer dereference"},
		"Store.peek":   {verdict: trial.Undecided, reason: "only this package can call it", harm: "nil pointer dereference"},
		"Store.Remove": {verdict: trial.Unknown, reason: "it can call os.Remove"},
		"Store.Save":   {verdict: trial.Undecided, silent: true},
		"Store.Len":    {verdict: trial.Dropped, reason: "no error to return"},
		"Store.Check":  {verdict: trial.Dropped, reason: "already returns an error"},
		"Store.Must":   {verdict: trial.Dropped, reason: "panics on purpose"},
		"Store.First":  {verdict: trial.Dropped, reason: "already returns an error"},
		"Store.Reopen": {verdict: trial.Dropped, reason: "no error to return"},
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			it, ok := got[name]
			if !ok {
				t.Fatal("not a candidate")
			}
			if it.Verdict != want.verdict || !strings.Contains(it.Reason, want.reason) || it.Silent != want.silent {
				t.Errorf("got %+v", it)
			}
			if want.harm == "" {
				if it.Harm != nil {
					t.Errorf("harm %+v", it.Harm)
				}

				return
			}
			if it.Harm == nil || !strings.Contains(it.Harm.Message, want.harm) || it.Harm.Test != "TestClosed" {
				t.Errorf("harm %+v, want %q in TestClosed", it.Harm, want.harm)
			}
		})
	}

	for name := range got {
		if _, ok := tests[name]; !ok {
			t.Errorf("unexpected candidate %s", name)
		}
	}
	after, err := os.ReadFile("testdata/store/store.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the source was changed")
	}
	if left, _ := filepath.Glob("testdata/store/zz_*"); len(left) > 0 {
		t.Errorf("files left behind: %v", left)
	}
}

// The same functions lack a look at what Close sets to nil.
func TestCauses(t *testing.T) {
	var out, errs bytes.Buffer
	run(t.Context(), []string{"-C", "testdata/store"}, &out, &errs)
	for _, name := range []string{"Size", "Wait", "Info", "Double"} {
		want := ": confirmed: Store." + name + ` does not check "s.data == nil"; Store.data is nil after Store.Close, and 11 of 20 functions look out for that`
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s%s", want, out.String(), errs.String())
		}
	}
}

func TestSameResultTwice(t *testing.T) {
	var a, b bytes.Buffer
	run(t.Context(), []string{"-all", "-C", "testdata/store"}, &a, os.Stderr)
	run(t.Context(), []string{"-all", "-C", "testdata/store"}, &b, os.Stderr)
	if a.String() != b.String() {
		t.Errorf("two runs differ:\n%s\n%s", a.String(), b.String())
	}
}

func TestWithoutProbeNothingIsConfirmed(t *testing.T) {
	for name, it := range runJSON(t, 0, "-probe=false", "-C", "testdata/store") {
		if it.Verdict == trial.Confirmed || it.Harm != nil {
			t.Errorf("%s: %+v", name, it)
		}
	}
}

func TestExitCodes(t *testing.T) {
	tests := map[string]struct {
		args []string
		code int
	}{
		"help":       {[]string{"-h"}, 0},
		"bad flag":   {[]string{"-nope"}, 2},
		"no module":  {[]string{"-C", t.TempDir()}, 2},
		"scan only":  {[]string{"-scan", "-C", "testdata/store"}, 0},
		"clean code": {[]string{"-C", "."}, 0},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var out, errs bytes.Buffer
			args := tt.args
			if name == "clean code" {
				args = append(args, "./internal/scan")
			}
			if code := run(t.Context(), args, &out, &errs); code != tt.code {
				t.Errorf("exit code %d, want %d: %s%s", code, tt.code, out.String(), errs.String())
			}
		})
	}
}

func TestChecksThatNeedImports(t *testing.T) {
	var out, errs bytes.Buffer
	run(t.Context(), []string{"-json", "-C", "testdata/store"}, &out, &errs)
	var items []item
	if err := json.Unmarshal(out.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	// Both checks prevent the one crash, so only the first is reported.
	seen := map[trial.Verdict]int{}
	for _, it := range items {
		if it.Function != "Ring.Sum" {
			continue
		}
		seen[it.Verdict]++
		if it.Harm == nil || it.Harm.Test != "TestRing" {
			t.Errorf("%s: %+v", it.Check, it)
		}
	}
	if seen[trial.Confirmed] != 1 || seen[trial.Dropped] != 1 {
		t.Errorf("got %v, want one confirmed and one dropped", seen)
	}
}

func TestNilAloneIsNotConfirmed(t *testing.T) {
	var out, errs bytes.Buffer
	run(t.Context(), []string{"-json", "-C", "testdata/store"}, &out, &errs)
	var items []item
	if err := json.Unmarshal(out.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Function == "Opt.Three" {
			if it.Verdict != trial.Undecided || it.Harm == nil || !strings.Contains(it.Reason, "handed nil") {
				t.Errorf("got %+v", it)
			}

			return
		}
	}
	t.Error("Opt.Three is not a candidate")
}

func TestReports(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "reports")
	var out, errs bytes.Buffer
	if code := run(t.Context(), []string{"-C", "testdata/store", "-report", dir}, &out, &errs); code != 1 {
		t.Fatalf("exit code %d\n%s", code, errs.String())
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil || len(files) != 7 {
		t.Fatalf("%v, %v", files, err)
	}
	for _, f := range files {
		if !strings.Contains(errs.String(), f+": has a test that shows it") {
			t.Errorf("nothing on %s in\n%s", f, errs.String())
		}
	}
	tests := map[string][]string{
		"Store.Size": {
			"# `Store.Size` panics after `Store.Close`\n",
			"which sets `Store.data` to nil. `Store.Get`, `Store.Set`, `Store.Delete`, `Store.Keys` and 7 more check for that state.",
			"\ts := Open()\n\ts.Close()\n\ts.Size()\n}\n```",
			"\nexample.com/store.(*Store).Size(...)\n\tstore.go:114\n```",
			"```go\nif s.data == nil {\n\treturn 0\n}\n```\n\nWith it, the crash above is gone and the package's tests give the same results as before.",
			"---\n\nFound and written up by [Amiss]", "temporarily changes the code to call that function in the state the check is for, to see whether it crashes or hangs.",
			"comes from the project's own tests; arguments without a fitting value there are made up.",
		},
		"Store.Wait": {"# `Store.Wait` hangs after `Store.Close`\n", "With it, it no longer hangs"},
		"Store.Info": {"# `Size` of what `Store.Info` returns panics after `Store.Close`\n", "\tgot, _ := s.Info()\n\tgot.Size()\n"},
		"Ring.Sum":   {"# `Ring.Sum` panics when `r.off`\n", "`Ring.A` and `Ring.B` check for that first.", "go test -timeout 10s -run '^TestAmiss$' ."},
	}
	for name, want := range tests {
		text, err := os.ReadFile(filepath.Join(dir, "example.com-store."+name+".md"))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if !strings.Contains(string(text), w) {
				t.Errorf("%s: no %q in\n%s", name, w, text)
			}
		}
	}
}

func TestReportWithoutTest(t *testing.T) {
	it := item{
		Verdict: trial.Confirmed, Module: "example.com/m", Package: "example.com/m/p", Function: "T.X", Check: "t.off", Siblings: []string{"T.a", "T.B"},
		Add: "if t.off {\n\treturn\n}", Harm: &trial.Harm{Kind: "fatal error", Message: "all goroutines are asleep", Made: "T.Off"},
	}
	patch := &repro{Patch: "if t.off {\n\tt.X()\n}", In: "T.B", File: "p/t.go", Run: "go test ./p", Output: "fatal error\n"}
	tests := map[string]struct {
		repro *repro
		want  []string
	}{
		"nothing": {nil, []string{
			"# `T.X` ends the program after `T.Off`\n", "after `T.Off`, when `t.off`. `T.B` and `T.a` check for that first.", "call it on a value after `T.Off`.\n",
		}},
		"a change to the source": {patch, []string{"put this at the start of `T.B` in `p/t.go`", "and run `go test ./p`"}},
	}
	for name, tt := range tests {
		it.Repro = tt.repro
		got := it.report("v1.2.3")
		for _, w := range append(tt.want, "With example.com/m v1.2.3, go") {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %q in\n%s", name, w, got)
			}
		}
	}
}

// Most methods lack the check, so only the one that crashes counts.
func TestOutvoted(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.21\n",
		"x.go": `package m

type T struct {
	closed bool
	n      *int
}

func (t *T) A() int { if t.closed { return 0 }; return *t.n }
func (t *T) B() int { if t.closed { return 0 }; return *t.n }
func (t *T) Crash() int { return *t.n }
func (t *T) Around() int { return t.Crash() }
func (t *T) K() int { if t.n == nil { return 0 }; return *t.n }
func (t *T) L() int { if t.n == nil { return 1 }; return *t.n }
func (t *T) M() int { if t.n == nil { return 2 }; return *t.n }
`,
		"x_test.go": `package m

import "testing"

func TestOpen(t *testing.T) { n := 7; if (&T{n: &n}).A() != 7 { t.Error("not 7") } }
func TestClosed(t *testing.T) { if (&T{closed: true}).B() != 0 { t.Error("not 0") } }
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := runJSON(t, 1, "-C", dir)
	want := map[string]struct {
		verdict trial.Verdict
		reason  string
	}{
		"T.Crash":  {trial.Confirmed, ""},
		"T.Around": {trial.Dropped, "same crash as T.Crash"},
		"T.K":      {trial.Dropped, "no error to return"},
		"T.L":      {trial.Dropped, "no error to return"},
		"T.M":      {trial.Dropped, "no error to return"},
	}
	if len(got) != len(want) {
		t.Errorf("%d functions, want %d", len(got), len(want))
	}
	for name, w := range want {
		if it := got[name]; !it.Outvoted || it.Verdict != w.verdict || !strings.Contains(it.Reason, w.reason) {
			t.Errorf("%s: got %+v", name, it)
		}
	}
	runJSON(t, 0, "-probe=false", "-C", dir)

	var out, errs bytes.Buffer
	run(t.Context(), []string{"-all", "-C", dir}, &out, &errs)
	if s := out.String(); !strings.Contains(s, "T.Crash does not check \"t.closed\"; 2 of 7 similar functions do") || strings.Contains(s, "T.K") ||
		!strings.Contains(s, "1 confirmed, 0 undecided, 1 dropped, 0 the tests could not judge") {
		t.Errorf("got\n%s%s", s, errs.String())
	}
}

func TestTwoReportsOnOneFunction(t *testing.T) {
	dir := t.TempDir()
	it := item{
		Verdict: trial.Confirmed, Package: "example.com/m", Function: "T.X", Check: "t.off", Siblings: []string{"T.A"},
		Harm: &trial.Harm{Kind: "panic", Message: "no"},
	}
	var out bytes.Buffer
	if err := writeReports(t.Context(), &out, []item{it, it}, config{dir: ".", report: dir}); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*.md")); len(files) != 2 {
		t.Errorf("got %v", files)
	}
}
