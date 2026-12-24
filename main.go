// Command amiss finds functions that lack an early-exit check their
// siblings have, and runs the module's tests to tell a forgotten check from
// one that was left out on purpose.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/matuszeg/amiss/internal/scan"
	"github.com/matuszeg/amiss/internal/trial"
)

const usage = `Usage: amiss [flags] [packages]

Finds functions that lack an early-exit check most of their siblings have,
such as "if the index is closed, return", or that use a field which another
method sets to nil, and shows what goes wrong. Where most siblings lack the
check too, it only reports a crash or hang.

It runs your tests many times and calls your functions from inside them with
values the tests created, so run it where running your tests is safe.
Your files are never changed.

Exit status: 0 nothing confirmed, 1 at least one confirmed, 2 an error.

Flags:
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

type config struct {
	dir     string
	tags    string
	timeout time.Duration
	jobs    int
	json    bool
	all     bool
	scan    bool
	probe   bool
	verbose bool
	report  string
	opt     scan.Options
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var c config
	fs := flag.NewFlagSet("amiss", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, usage)
		fs.PrintDefaults()
	}
	fs.StringVar(&c.dir, "C", ".", "run as if started in `dir`")
	fs.StringVar(&c.tags, "tags", "", "build `tags`")
	fs.DurationVar(&c.timeout, "timeout", time.Minute, "longest one run of a package's tests may take; of a slower package only the quick tests are used")
	fs.IntVar(&c.jobs, "j", 2, "packages to test at the same time")
	fs.BoolVar(&c.json, "json", false, "print every candidate and its verdict as JSON")
	fs.BoolVar(&c.all, "all", false, "also print candidates that are undecided, were dropped or could not be judged")
	fs.BoolVar(&c.scan, "scan", false, "list candidates without running any test")
	fs.BoolVar(&c.probe, "probe", true, "call the functions in the state the check is for; without it nothing can be confirmed")
	fs.StringVar(&c.report, "report", "", "write a bug report for each confirmed finding into `dir`")
	fs.BoolVar(&c.verbose, "v", false, "log each test run to standard error")
	fs.IntVar(&c.opt.MinSiblings, "min-siblings", 2, "functions that must have the check")
	fs.Float64Var(&c.opt.MinShare, "min-share", 0.5, "share of the sibling functions that must have the check; below it, only a crash or hang counts")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}

		return 2
	}
	patterns := fs.Args()
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	items, findErr := find(ctx, c, patterns, stderr)
	if findErr != nil {
		fmt.Fprintln(stderr, "amiss:", findErr)
		if len(items) == 0 {
			return 2
		}
	}
	if c.json {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(items); err != nil {
			fmt.Fprintln(stderr, "amiss:", err)

			return 2
		}
	} else {
		printText(stdout, items, c)
	}
	if c.report != "" {
		if err := writeReports(ctx, stderr, items, c); err != nil {
			fmt.Fprintln(stderr, "amiss:", err)

			return 2
		}
	}
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "amiss: interrupted; the list is not complete")

		return 2
	}
	if findErr != nil {
		return 2
	}
	if slices.ContainsFunc(items, func(i item) bool { return i.Verdict == trial.Confirmed }) {
		return 1
	}

	return 0
}

func find(ctx context.Context, c config, patterns []string, stderr io.Writer) ([]item, error) {
	pkgs, err := scan.Load(c.dir, c.tags, patterns, stderr)
	if err != nil {
		return nil, err
	}
	ix := scan.NewIndex(pkgs)
	opt := trial.Options{Tags: c.tags, Timeout: c.timeout, Probe: c.probe, Repro: c.report != ""}
	if c.verbose {
		opt.Verbose = stderr
	}
	first := make([][]*scan.Candidate, len(pkgs))
	for i, p := range pkgs {
		first[i] = ix.Candidates(p, c.opt)
	}
	if c.scan {
		items := []item{}
		for _, cand := range slices.Concat(first...) {
			items = append(items, newItem(&trial.Finding{Try: &trial.Try{Candidate: cand}, Verdict: "candidate", Reason: cand.Doubt}))
		}

		return items, nil
	}
	found := make([][]*trial.Finding, len(pkgs))
	errs := make([]error, len(pkgs))
	judge := func(cands [][]*scan.Candidate) {
		slots := make(chan struct{}, max(1, c.jobs))
		var wg sync.WaitGroup
		for i, p := range pkgs {
			if len(cands[i]) == 0 || errs[i] != nil {
				continue
			}
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				fs, err := trial.Package(ctx, ix, p, cands[i], found[i], opt)
				found[i] = append(found[i], fs...)
				errs[i] = err
			})
		}
		wg.Wait()
	}
	judge(first)
	// Checks that most similar functions lack come last, after all packages had
	// their turn: they are many, and few of them matter.
	if c.probe {
		outvoted := make([][]*scan.Candidate, len(pkgs))
		for i, p := range pkgs {
			outvoted[i] = ix.Outvoted(p, c.opt)
		}
		judge(outvoted)
	}
	items := []item{}
	for _, f := range slices.Concat(found...) {
		items = append(items, newItem(f))
	}
	rank := map[trial.Verdict]int{trial.Confirmed: 0, trial.Undecided: 1, trial.Unknown: 2, trial.Dropped: 3}
	slices.SortStableFunc(items, func(a, b item) int { return cmp.Compare(rank[a.Verdict], rank[b.Verdict]) })

	return items, errors.Join(errs...)
}

// item is one candidate as printed.
type item struct {
	Verdict  trial.Verdict `json:"verdict"`
	Reason   string        `json:"reason,omitempty"`
	Module   string        `json:"module"`
	Package  string        `json:"package"`
	File     string        `json:"file"`
	Line     int           `json:"line"`
	Function string        `json:"function"`
	Check    string        `json:"check"`
	Siblings []string      `json:"siblings"`
	Lacking  int           `json:"lacking"`
	Outvoted bool          `json:"outvoted,omitempty"` // more similar functions lack the check than have it
	Cause    string        `json:"cause,omitempty"`
	Add      string        `json:"add,omitempty"`
	Harm     *trial.Harm   `json:"harm,omitempty"`
	Silent   bool          `json:"silent,omitempty"`
	Needed   string        `json:"needed_in,omitempty"`
	Test     string        `json:"needed_by,omitempty"`
	NotRun   string        `json:"not_run,omitempty"`
	Partial  string        `json:"partial,omitempty"`
	Repro    *repro        `json:"repro,omitempty"`

	after, field string // the method that sets the field to nil, with a cause
}

func newItem(f *trial.Finding) item {
	p := f.Func.Pkg
	rel := func(name string) string {
		if r, err := filepath.Rel(p.ModuleDir, name); err == nil && !strings.HasPrefix(r, "..") {
			return filepath.ToSlash(r)
		}

		return name
	}
	it := item{
		Verdict: f.Verdict, Reason: f.Reason, Module: p.Module.Path, Package: p.PkgPath, File: rel(f.Func.File), Line: f.Func.Line,
		Function: f.Func.Name, Check: f.Check(), Lacking: f.Lacking, Outvoted: f.Outvoted, Add: f.Paste.Text,
		Silent: f.Silent, Test: f.Needs, NotRun: f.NoProbe(), Partial: f.Partial, Repro: newRepro(f.Repro, rel),
	}
	for _, g := range f.Siblings {
		it.Siblings = append(it.Siblings, g.Func.Name)
	}
	if c := f.Cause; c != nil {
		by := c.By[0].Name
		if f.Harm != nil && f.Harm.Made != "" {
			by = f.Harm.Made
		}
		it.after, it.field = by, c.Type+"."+c.Field
		it.Cause = it.field + " is nil after " + by
		for _, h := range c.Handled {
			it.Siblings = append(it.Siblings, h.Name)
		}
	}
	if f.Needed != nil {
		it.Needed = f.Needed.Func.Name
	}
	if f.Harm != nil {
		h := *f.Harm
		h.Frames = nil
		for _, fr := range f.Harm.Frames {
			part := strings.Split(fr, "|")
			if len(part) == 3 {
				fr = part[0] + " " + rel(part[1]) + ":" + part[2]
			}
			h.Frames = append(h.Frames, fr)
		}
		it.Harm = &h
	}

	return it
}

func printText(w io.Writer, items []item, c config) {
	n := map[trial.Verdict]int{}
	for _, it := range items {
		if it.Outvoted && it.Harm == nil {
			continue // most functions lack the check, and nothing says that is wrong
		}
		n[it.Verdict]++
		if c.all || c.scan || it.Verdict == trial.Confirmed {
			it.print(w)
		}
	}
	if c.scan {
		fmt.Fprintf(w, "%d candidates\n", len(items))

		return
	}
	fmt.Fprintf(w, "%d confirmed, %d undecided, %d dropped, %d the tests could not judge\n",
		n[trial.Confirmed], n[trial.Undecided], n[trial.Dropped], n[trial.Unknown])
}

func (it item) print(w io.Writer) {
	have := len(it.Siblings)
	switch {
	case it.Cause == "":
		fmt.Fprintf(w, "%s:%d: %s: %s does not check %q; %d of %d similar functions do (%s)\n",
			it.File, it.Line, it.Verdict, it.Function, it.Check, have, have+it.Lacking, some(it.Siblings, 4))
	case have == 0:
		fmt.Fprintf(w, "%s:%d: %s: %s does not check %q; %s\n", it.File, it.Line, it.Verdict, it.Function, it.Check, it.Cause)
	default:
		fmt.Fprintf(w, "%s:%d: %s: %s does not check %q; %s, and %d of %d functions look out for that (%s)\n",
			it.File, it.Line, it.Verdict, it.Function, it.Check, it.Cause, have, have+it.Lacking, some(it.Siblings, 4))
	}
	if it.Reason != "" {
		fmt.Fprintf(w, "    %s\n", it.Reason)
	}
	if h := it.Harm; h != nil {
		fmt.Fprintf(w, "    called when that is true: %s: %s\n", h.Kind, h.Message)
		for _, f := range h.Frames[:min(3, len(h.Frames))] {
			fmt.Fprintf(w, "        %s\n", f)
		}
		if h.Test != "" {
			if h.Made != "" {
				fmt.Fprintf(w, "    on a value from %s, after calling %s\n", h.Test, h.Made)
			} else {
				fmt.Fprintf(w, "    state taken from %s\n", h.Test)
			}
		}
	}
	if it.Silent {
		fmt.Fprintf(w, "    called when that is true, it reported nothing wrong\n")
	}
	if it.Needed != "" {
		what := it.Test + " fails"
		if strings.HasPrefix(it.Test, "(") {
			what = strings.Trim(it.Test, "()")
		}
		fmt.Fprintf(w, "    without the check in %s, %s\n", it.Needed, what)
	}
	if it.Partial != "" {
		fmt.Fprintf(w, "    %s\n", it.Partial)
	}
	if it.Verdict == trial.Confirmed || it.Verdict == trial.Undecided {
		fmt.Fprintf(w, "    add:\n        %s\n", strings.ReplaceAll(it.Add, "\n", "\n        "))
	}
	fmt.Fprintln(w)
}

func some(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}

	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}
