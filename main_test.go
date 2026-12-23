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
