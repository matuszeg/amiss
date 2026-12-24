package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/matuszeg/amiss/internal/trial"
)

// repro is a finding's trial.Repro as printed.
type repro struct {
	Test   string `json:"test,omitempty"`  // a whole test file
	Patch  string `json:"patch,omitempty"` // or a statement
	In     string `json:"in,omitempty"`    // for the start of this function
	File   string `json:"file"`            // in this file
	Run    string `json:"run"`             // the command
	Made   string `json:"made,omitempty"`  // the method called to get into the state
	Output string `json:"output"`          // what it printed
	Fixed  bool   `json:"fixed,omitempty"` // the check was seen to cure it
}

func newRepro(r *trial.Repro, rel func(string) string) *repro {
	if r == nil {
		return nil
	}
	pkg := "."
	if dir := rel(r.Dir); dir != "." {
		pkg = "./" + dir
	}

	return &repro{
		Test: r.Test, Patch: r.Patch, In: r.In, Made: r.Made, File: rel(r.File), Output: r.Output, Fixed: r.Fixed,
		Run: "go test -timeout 10s -run '^" + r.Run + "$' " + pkg,
	}
}

const unknownVersion = "VERSION"

// moduleVersion asks git which version of the module is in dir.
func moduleVersion(ctx context.Context, dir string) string {
	cmd := exec.CommandContext(ctx, "git", "describe", "--tags", "--always", "--dirty")
	cmd.Dir = dir
	out, err := cmd.Output()
	if v := strings.TrimSpace(string(out)); err == nil && v != "" {
		return v
	}

	return unknownVersion
}

// writeReports writes a bug report for each confirmed finding into dir, and
// says on w what is in them and what is left to do.
func writeReports(ctx context.Context, w io.Writer, items []item, c config) error {
	items = slices.DeleteFunc(slices.Clone(items), func(i item) bool { return i.Verdict != trial.Confirmed })
	if len(items) == 0 {
		fmt.Fprintln(w, "no reports: nothing is confirmed")

		return nil
	}
	if err := os.MkdirAll(c.report, 0o755); err != nil {
		return err
	}
	version := moduleVersion(ctx, c.dir)
	fmt.Fprintln(w, "\nbug reports:")
	used := map[string]int{}
	for _, it := range items {
		// A function can crash in two ways, each with a report of its own.
		name := fileName(it)
		if used[name]++; used[name] > 1 {
			name += "-" + strconv.Itoa(used[name])
		}
		name = filepath.Join(c.report, name+".md")
		if err := os.WriteFile(name, []byte(it.report(version)), 0o644); err != nil {
			return err
		}
		how := "has a test that shows it"
		switch {
		case it.Repro == nil:
			how = "NO WAY TO SHOW IT: you have to write a program that does, from what the report says"
		case it.Repro.Test == "":
			how = "shows it by a change to the source: a short program would be better, and is yours to write"
		}
		fmt.Fprintf(w, "    %s: %s\n", name, how)
	}
	fmt.Fprint(w, `before you send one:
    - look whether it has been reported, and whether the main branch still does it
    - ask whether someone could cause it from outside; if so, report it privately
    - read the project's rules for reports
    - read it as if you had written it: Amiss knows what crashed, not why it matters
`)
	if version == unknownVersion {
		fmt.Fprintf(w, "    - replace %s by the version you ran it on, which Amiss could not find out\n", unknownVersion)
	}

	return nil
}

func fileName(it item) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}

		return '-'
	}, it.Package+"."+it.Function)
}

// report writes the finding up for the people who maintain the code.
func (it item) report(version string) string {
	var b strings.Builder
	h := it.Harm
	does := map[string]string{"panic": "panics", "hang": "hangs", "fatal error": "ends the program"}[h.Kind]
	after := cmp.Or(it.after, h.Made)
	if it.Repro != nil {
		after = cmp.Or(after, it.Repro.Made)
	}
	when := "when `" + it.Check + "`"
	if after != "" {
		when = "after `" + after + "`"
	}
	what := "`" + it.Function + "`"
	if h.Read != "" {
		what = "`" + h.Read + "` of what `" + it.Function + "` returns"
	}
	fmt.Fprintf(&b, "# %s %s %s\n\n", what, does, when)

	fmt.Fprintf(&b, "%s in `%s` %s", what, it.Package, does)
	if h.Kind != "hang" {
		fmt.Fprintf(&b, " (%s)", h.Message)
	}
	subject := "it"
	if h.Read != "" {
		subject = "`" + it.Function + "`"
	}
	if it.after != "" {
		fmt.Fprintf(&b, " if %s is called after `%s`, which sets `%s` to nil.", subject, it.after, it.field)
	} else if after != "" {
		fmt.Fprintf(&b, " if %s is called after `%s`, when `%s`.", subject, after, it.Check)
	} else {
		fmt.Fprintf(&b, " if %s is called when `%s`.", subject, it.Check)
	}
	if n := len(it.Siblings); n > 0 {
		names := quoted(it.Siblings, 4)
		verb := "check"
		if n == 1 {
			verb = "checks"
		}
		if it.after != "" {
			fmt.Fprintf(&b, " %s %s for that state.", names, verb)
		} else {
			fmt.Fprintf(&b, " %s %s for that first.", names, verb)
		}
	}

	fmt.Fprintf(&b, "\n\n## To reproduce\n\nWith %s %s, %s, %s/%s", it.Module, version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	switch r := it.Repro; {
	case r == nil:
		from := "a value in that state"
		if h.Made != "" {
			from = "a value after `" + h.Made + "`"
		}
		if h.Test != "" {
			from += ", such as the one in `" + h.Test + "`"
		}
		fmt.Fprintf(&b, ": call it on %s.\n\n```\n%s: %s\n%s\n```\n", from, h.Kind, h.Message, strings.Join(h.Frames, "\n"))
	case r.Test != "":
		fmt.Fprintf(&b, ", save this as `%s`:\n\n```go\n%s```\n\nand run `%s`:\n\n```\n%s```\n", r.File, r.Test, r.Run, r.Output)
	default:
		fmt.Fprintf(&b, ", put this at the start of `%s` in `%s`:\n\n```go\n%s\n```\n\nand run `%s`:\n\n```\n%s```\n", r.In, r.File, r.Patch, r.Run, r.Output)
	}

	fmt.Fprintf(&b, "\n## Possible fix\n\nThe same check at the start of `%s`:\n\n```go\n%s\n```\n\n", it.Function, it.Add)
	var seen []string
	if it.Repro != nil && it.Repro.Fixed {
		seen = append(seen, "the crash above is gone")
		if h.Kind == "hang" {
			seen[0] = "it no longer hangs"
		}
	}
	if it.Partial == "" {
		seen = append(seen, "the package's tests give the same results as before")
	}
	if len(seen) > 0 {
		fmt.Fprintf(&b, "With it, %s.\n\n", strings.Join(seen, " and "))
	}
	b.WriteString("---\n\n" + howFound)

	return b.String()
}

// howFound ends each report. A reader whose tests all pass wants to know how
// they can show a crash.
const howFound = "Found and written up by [Amiss](https://github.com/matuszeg/amiss). " +
	"It looks for a check that similar functions have and one lacks, then temporarily changes the code to call that function " +
	"in the state the check is for, to see whether it crashes or hangs. " +
	"The value in that state comes from the project's own tests; arguments without a fitting value there are made up.\n"

func quoted(names []string, n int) string {
	names = slices.Clone(names)
	slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(hidden(a), hidden(b)) })
	for i := range names {
		names[i] = "`" + names[i] + "`"
	}
	switch {
	case len(names) > n:
		return some(names, n)
	case len(names) > 1:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}

	return names[0]
}

// hidden is 1 for what only its own package can call, to name that last.
func hidden(name string) int {
	short := name[strings.LastIndex(name, ".")+1:]
	if short != "" && short[0] >= 'a' && short[0] <= 'z' {
		return 1
	}

	return 0
}
