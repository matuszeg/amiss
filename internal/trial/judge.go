package trial

import (
	"cmp"
	"context"
	"fmt"
	"go/types"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matuszeg/amiss/internal/scan"
)

// Verdict is what running a candidate showed.
type Verdict string

const (
	// Confirmed: called in the state the check is for, the function crashed
	// or hung; called in any other state it did not, and with the check
	// added it no longer does.
	Confirmed Verdict = "confirmed"
	// Undecided: called in that state the function reported success, where the
	// tests make a sibling report an error; or it crashed, but only its own
	// package can call it, or only when handed nil. Often that is fine.
	Undecided Verdict = "undecided"
	// Dropped: something showed the check is not needed.
	Dropped Verdict = "dropped"
	// Unknown: the tests could not tell.
	Unknown Verdict = "unknown"
)

// Finding is a candidate with its verdict.
type Finding struct {
	*Try
	Verdict Verdict
	Reason  string
	// Harm describes the crash or hang of a confirmed finding.
	Harm *Harm
	// Silent is set when the function was called in the bad state and
	// reported nothing wrong.
	Silent bool
	// Needs is a test that fails when Needed loses its check.
	Needs  string
	Needed *scan.Guard
	// Partial says which tests could not be used, or is empty.
	Partial string
	// Repro shows the harm of a confirmed finding without this tool, or is nil.
	Repro *Repro

	host *scan.Package     // whose tests settled it
	kept map[string]string // the plain arguments those tests passed
	// tests are some that call the function, or a sibling, in a normal state,
	// and ran the ones that ran when the harm was seen.
	tests, ran []string
}

// Harm is what happened when the function ran in the bad state.
type Harm struct {
	Kind    string   `json:"kind"` // "panic", "hang" or "fatal error"
	Message string   `json:"message"`
	Frames  []string `json:"frames"` // innermost first
	// Made is the method that was called first to bring the value into that
	// state, or empty when a test did.
	Made string `json:"made,omitempty"`
	Test string `json:"test"` // the test that made the value
	// Read is set when the function returned: the method of what it returned
	// that then crashed.
	Read string `json:"read,omitempty"`

	onNil bool // the receiver or argument the check is about was nil
}

// Options for running a package's tests.
type Options struct {
	Tags    string
	Timeout time.Duration
	Probe   bool
	Repro   bool      // look for a test that shows each confirmed finding
	Verbose io.Writer // nil, or where to log each run
}

// maxUsers is how many other packages' tests are tried when the package's own
// cannot tell, and maxMakers how many methods to bring a value into a state.
const (
	maxUsers  = 3
	maxMakers = 3
)

// Package judges every candidate of one package. earlier holds what is known
// about other candidates of it: a crash found there is not reported again.
func Package(ctx context.Context, ix *scan.Index, p *scan.Package, cands []*scan.Candidate, earlier []*Finding, opt Options) ([]*Finding, error) {
	dir, err := os.MkdirTemp("", "amiss-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	b, err := prepare(ix, p, cands, dir)
	if err != nil {
		return nil, err
	}
	b.verbose = opt.Verbose
	if len(b.tries) == 0 {
		return nil, nil
	}
	out := make([]*Finding, 0, len(b.tries))
	// The strongest candidates come first, in case the run is cut short.
	slices.SortStableFunc(b.tries, func(a, b *Try) int { return cmp.Compare(a.rank(), b.rank()) })
	for _, t := range b.tries {
		if !opt.Probe {
			t.probes, t.self, t.noProbe = nil, nil, "it was not called, because of -probe=false"
		} else if call := ix.Exits(t.Func); call != "" {
			t.probes, t.self, t.noProbe = nil, nil, "it was not called, because it can call "+call
		}
		if len(t.probes) > 0 {
			t.makers = slices.DeleteFunc(ix.Makers(t.Candidate, maxMakers), func(m *scan.Func) bool { return ix.Exits(m) != "" })
			for _, m := range t.makers {
				var fields []string
				if t.Cause != nil {
					fields = append(ix.Nils(m), t.Cause.Field)
				}
				t.undo = append(t.undo, fields)
			}
		}
		out = append(out, &Finding{Try: t, Verdict: Unknown, Reason: "interrupted"})
	}
	if err := b.write(); err != nil {
		return nil, err
	}
	all := append(slices.Clone(earlier), out...)
	var before []*judge
	for i, host := range append([]*scan.Package{p}, ix.Users(p, maxUsers)...) {
		open := slices.DeleteFunc(slices.Clone(out), func(f *Finding) bool { return f.Verdict != Unknown })
		if len(open) == 0 || ctx.Err() != nil {
			break
		}
		j, why, err := newJudge(ctx, b, host, i, opt)
		if err != nil {
			return nil, err
		}
		if i == 0 && strings.Contains(why, "initialization cycle") && len(cands) > 1 {
			// One candidate's edits are to blame; do not give up the others.
			return halves(ctx, ix, p, cands, earlier, opt)
		}
		for _, f := range open {
			if i := slices.IndexFunc(all, func(g *Finding) bool {
				return (f.Cause != nil || f.Outvoted) && g.Func == f.Func && g.Verdict == Confirmed
			}); i >= 0 {
				f.Verdict, f.Reason = Dropped, "it already crashes without "+strconv.Quote(all[i].Check())

				continue
			}
			if j == nil {
				if i == 0 {
					f.Reason = why
				}

				continue
			}
			if err := j.settle(ctx, f, before); err != nil {
				return nil, err
			}
		}
		if j != nil {
			before = append(before, j)
		}
	}
	merge(earlier, out)
	for _, f := range out {
		if opt.Repro && f.Verdict == Confirmed && ctx.Err() == nil {
			if f.Repro, err = f.reproduce(ctx, opt); err != nil {
				return nil, err
			}
		}
	}

	return out, nil
}

// rank puts weak candidates after the others, and last the ones that need no
// siblings: many of those are functions that already had their turn.
func (t *Try) rank() int {
	switch {
	case t.Cause != nil && !t.Cause.Usual:
		return 3
	case t.Cause != nil:
		return 2
	case t.Doubt != "":
		return 1
	}

	return 0
}

func halves(ctx context.Context, ix *scan.Index, p *scan.Package, cands []*scan.Candidate, earlier []*Finding, opt Options) ([]*Finding, error) {
	var out []*Finding
	for _, half := range [][]*scan.Candidate{cands[:len(cands)/2], cands[len(cands)/2:]} {
		fs, err := Package(ctx, ix, p, half, append(slices.Clone(earlier), out...), opt)
		if err != nil {
			return nil, err
		}
		out = append(out, fs...)
	}

	return out, nil
}

// newJudge builds and times the tests of host. Without a judge it says why
// those tests are of no use.
func newJudge(ctx context.Context, shared *bench, host *scan.Package, n int, opt Options) (*judge, string, error) {
	own := *shared
	own.host, own.bin = host, filepath.Join(shared.dir, "tests"+strconv.Itoa(n))
	if err := own.build(ctx, opt.Tags); err != nil {
		return nil, err.Error(), nil
	}
	if _, err := os.Stat(own.bin); err != nil {
		return nil, "the package has no tests", nil
	}
	j := &judge{bench: &own, limit: opt.Timeout, known: map[string]bool{}, needs: map[*scan.Guard]string{}}
	var err error
	if j.times, err = own.list(ctx); err != nil {
		return nil, err.Error(), nil
	}
	if why, err := j.baseline(ctx); err != nil || why != "" {
		if ctx.Err() != nil {
			return nil, "interrupted", nil
		}

		return nil, why, err
	}
	// A run that is much slower than the tests normally are has hung.
	j.limit = min(opt.Timeout, 3*j.took+15*time.Second)
	if own.verbose != nil && j.partial != "" {
		fmt.Fprintf(own.verbose, "%s: %s\n", host.PkgPath, j.partial)
	}

	return j, "", nil
}

// settle replaces f, on which no verdict was reached yet, by what j's tests
// say. before holds the judges that were asked already: their tests cannot tell
// whether the function needs the check, but may still tell that it must not
// have it.
func (j *judge) settle(ctx context.Context, f *Finding, before []*judge) error {
	if f.Reason == sameInNormal {
		return nil // whatever other tests say, the state is not to blame
	}
	try := *f.Try
	if len(try.probes) > 0 {
		try.noProbe = ""
	}
	got, err := j.judge(ctx, &try)
	switch {
	case ctx.Err() != nil:
		f.Reason = "interrupted"

		return nil
	case err != nil:
		return err
	}
	if got.Verdict == Unknown && len(before) > 0 {
		return nil // the reason the package's own tests gave says more
	}
	if got.Verdict == Confirmed || got.Verdict == Undecided {
		for _, b := range before {
			broken, err := b.breaks(ctx, f.id)
			if err != nil && ctx.Err() == nil {
				return err
			}
			if broken != "" {
				got.Verdict, got.Reason = Dropped, leftOut(broken)
			}
		}
	}
	got.Partial, got.host, got.kept = j.partial, j.host, j.kept
	for _, id := range []string{f.id + self, f.id} {
		tests := j.normal(id)
		got.tests = append(got.tests, tests[:min(3, len(tests))]...)
	}
	*f = *got

	return nil
}

const sameInNormal = "it fails the same way in a normal state"

func leftOut(test string) string {
	return "left out on purpose: " + test + " fails with the check added"
}

// merge keeps one finding for each crash. A function may lack two checks that
// both prevent it. And when a function only crashes inside another one that
// lacks the same check, the other is the one to fix, also when it was found
// later.
func merge(earlier, fs []*Finding) {
	confirmed := func(f *Finding) bool { return f.Verdict == Confirmed }
	// inside reports whether a crashed in a call to b's function.
	inside := func(a, b *Finding) bool {
		if len(b.Harm.Frames) == 0 || len(b.Harm.Frames) >= len(a.Harm.Frames) || a.Harm.site() != b.Harm.site() {
			return false
		}
		own, _, _ := strings.Cut(b.Harm.Frames[len(b.Harm.Frames)-1], "|")

		return slices.ContainsFunc(a.Harm.Frames, func(f string) bool { return strings.HasPrefix(f, own+"|") })
	}
	all := append(slices.Clone(earlier), fs...)
	for i, f := range all {
		if !confirmed(f) {
			continue
		}
		for _, g := range all[:i] {
			if confirmed(g) && g.Func == f.Func && g.Harm.site() == f.Harm.site() {
				f.Verdict, f.Reason = Dropped, "same crash as without "+strconv.Quote(g.Check())

				break
			}
		}
		if !confirmed(f) {
			continue
		}
		for _, g := range all {
			if g == f || !confirmed(g) {
				continue
			}
			// With two checks to choose from, the one that more functions have wins.
			if inside(f, g) && (f.Key() == g.Key() || f.Cause != nil || f.Outvoted) || f.Outvoted && !g.Outvoted && inside(g, f) && f.Key() != g.Key() {
				f.Verdict, f.Reason = Dropped, "same crash as "+g.Func.Name

				break
			}
		}
	}
}

type judge struct {
	*bench
	limit time.Duration
	took  time.Duration
	reach reach
	times map[string]time.Duration

	partial string
	known   map[string]bool        // tests that fail without any edit
	needs   map[*scan.Guard]string // the test each check's removal breaks
}

// maxTests is how many tests one run names at most: the names are one argument
// of the test binary, whose length the system limits.
const maxTests = 1000

// baseline runs the tests as they are, twice: to learn how long each takes and
// which fail anyway, then to see which reach the edits. When the whole set
// takes too long or ends the process, the tests that did finish are used. It
// returns why the package cannot be judged, if it cannot.
func (j *judge) baseline(ctx context.Context) (string, error) {
	var tests []string
	for i := range 2 {
		r, err := j.run(ctx, switches{trace: i == 1, tests: tests}, j.limit)
		if err != nil {
			return "", err
		}
		cut := r.timedOut || r.failed[died]
		for name := range r.failed {
			j.known[name] = true
		}
		if i == 1 {
			j.took = r.took
			if cut {
				// Being watched slows tests down; go on with those that finished.
				delete(j.known, died)
				total := len(j.times)
				j.keepFinished(r)
				if len(j.times) == 0 {
					return "none of the package's tests finish in time", nil
				}
				if j.partial == "" {
					j.partial = partial(len(j.times), total)
				}
			}
			j.reach = trace(r.events, j.times)
			if err := j.keepArgs(r.events); err != nil {
				return "", err
			}

			break
		}
		all := len(j.times)
		if !cut {
			for name := range j.times {
				j.times[name] = r.times[name]
			}

			continue
		}
		j.keepFinished(r)
		delete(j.known, died)
		if len(j.times) == 0 {
			return "none of the package's tests finish in time", nil
		}
		// Half the time, so that the second run is not cut short too.
		var total time.Duration
		for _, name := range j.byTime() {
			total += j.times[name]
			if len(tests) == maxTests || len(tests) > 0 && total > j.limit/2 {
				delete(j.times, name)
			} else {
				tests = append(tests, name)
			}
		}
		j.partial = partial(len(tests), all)
	}

	return "", nil
}

func partial(used, all int) string {
	return fmt.Sprintf("only %d of %d tests were used; the rest take too long or crash on their own", used, all)
}

// keepFinished forgets the tests that a run which was cut short did not finish.
func (j *judge) keepFinished(r result) {
	for name := range j.times {
		took, finished := r.times[name]
		// The test that ends the process counts as failed, not as finished.
		if !finished || r.failed[name] {
			delete(j.times, name)
		} else {
			j.times[name] = took
		}
	}
}

func (j *judge) byTime() []string { return byTime(slices.Collect(maps.Keys(j.times)), j.times) }

func (j *judge) judge(ctx context.Context, t *Try) (*Finding, error) {
	f := &Finding{Try: t}
	drop := func(v Verdict, why string) (*Finding, error) {
		f.Verdict, f.Reason = v, why

		return f, nil
	}
	if t.Doubt == scan.CallersCheck {
		return drop(Dropped, t.Doubt)
	}
	if len(t.probes) > 0 {
		done, err := j.probe(ctx, f)
		if err != nil || done {
			return f, err
		}
	}
	if f.Harm == nil && t.Doubt != "" {
		return drop(Dropped, t.Doubt)
	}
	if f.Harm == nil && f.noProbe != "" {
		return drop(Unknown, f.noProbe)
	}
	if f.Harm == nil && t.Outvoted {
		return drop(Dropped, "it does not crash in that state, and most similar functions lack the check too")
	}
	if f.Harm == nil && t.Cause != nil {
		return drop(Dropped, "it does no harm in that state")
	}
	for i, g := range t.Siblings {
		// A crash stands on its own; do not search every sibling for more.
		if j.drops[g] == "" || f.Harm != nil && i >= 3 {
			continue
		}
		name, err := j.needed(ctx, g)
		if err != nil {
			return nil, err
		}
		if name != "" {
			f.Needs, f.Needed = name, g

			break
		}
	}
	if f.Harm == nil && f.Needs == "" {
		return drop(Unknown, "no test notices when a sibling loses the check")
	}
	broken, err := j.breaks(ctx, t.id)
	if err != nil {
		return nil, err
	}
	if broken != "" {
		return drop(Dropped, leftOut(broken))
	}
	switch {
	case f.Harm != nil && !t.Func.Exposed():
		return drop(Undecided, "only this package can call it, and may never do so in that state")
	case f.Harm != nil && t.Doubt == scan.CallersOwn:
		return drop(Undecided, t.Doubt)
	case f.Harm != nil && t.Cause == nil && t.Siblings[0].IsOwn():
		return drop(Undecided, "the check is about one value that only this package can name")
	case f.Harm != nil && t.Cause != nil && !t.Cause.Usual && len(t.Cause.Handled) > 0:
		return drop(Undecided, "few functions reckon with that state, so using the value then may be the caller's mistake")
	case f.Harm != nil && t.Cause != nil && !t.Cause.Usual:
		return drop(Undecided, "no other function reckons with that state, so using the value then may be the caller's mistake")
	case f.Harm != nil && t.Cause != nil && f.Harm.Made == "":
		return drop(Undecided, "the field may be nil because the test never set it")
	case f.Harm != nil && (t.Cause == nil && t.Siblings[0].IsNil() || f.Harm.onNil):
		return drop(Undecided, "it only crashes when handed nil, which may be the caller's mistake")
	case f.Harm != nil:
		return drop(Confirmed, "")
	}

	return drop(Undecided, "")
}

// needed returns a test that fails without g's check, or "".
func (j *judge) needed(ctx context.Context, g *scan.Guard) (string, error) {
	if name, ok := j.needs[g]; ok {
		return name, nil
	}
	name, err := j.breaks(ctx, j.drops[g])
	j.needs[g] = name

	return name, err
}

// breaks returns a test that fails, twice, with one edit switched on, and
// passes without it.
func (j *judge) breaks(ctx context.Context, id string) (string, error) {
	first, rest := quick(j.reach[id], j.times)
	for _, tests := range append([][]string{first}, slices.Collect(slices.Chunk(rest, maxTests))...) {
		if len(tests) == 0 {
			continue
		}
		if name, err := j.breaksAny(ctx, id, tests); name != "" || err != nil {
			return name, err
		}
	}

	return "", nil
}

func (j *judge) breaksAny(ctx context.Context, id string, tests []string) (string, error) {
	var names []string
	for i := range 2 {
		failed, err := j.failures(ctx, switches{on: id, tests: tests})
		if err != nil {
			return "", err
		}
		if i > 0 {
			failed = slices.DeleteFunc(failed, func(n string) bool { return !slices.Contains(names, n) })
		}
		if len(failed) == 0 {
			return "", nil
		}
		names = failed
	}
	// Tests can depend on ones that ran before them, and only some ran.
	without, err := j.failures(ctx, switches{tests: tests})
	if err != nil {
		return "", err
	}
	names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(without, n) })
	if len(names) == 0 {
		return "", nil
	}

	return names[0], nil
}

// failures lists the tests that fail in one run but not on their own.
func (j *judge) failures(ctx context.Context, sw switches) ([]string, error) {
	r, err := j.run(ctx, sw, j.limit)
	if err != nil {
		return nil, err
	}
	if r.timedOut {
		return []string{"(the tests hang)"}, nil
	}
	var names []string
	for name := range r.failed {
		if !j.known[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	return names, nil
}

// probe calls the function in the bad state and compares with a normal one.
// It returns true when that alone settles the verdict.
func (j *judge) probe(ctx context.Context, f *Finding) (bool, error) {
	settle := func(v Verdict, why string) (bool, error) {
		f.Verdict, f.Reason = v, why

		return true, nil
	}
	bad, sw, made, err := j.badState(ctx, f.Try)
	if err != nil {
		return false, err
	}
	if len(bad.events) == 0 {
		f.noProbe = "no test puts a value in the state the check is for"

		return false, nil
	}
	harm := harmOf(bad)
	if harm == nil {
		reported, silent := count(bad, "error"), count(bad, "returned")
		if waited(bad) {
			reported, silent = 0, 0 // by then the state may be another
		}
		if reported > 0 && silent == 0 {
			return settle(Dropped, "it already returns an error in that state")
		}
		if silent > 0 && !f.Func.ReturnsError() {
			return settle(Dropped, "it does no harm in that state and has no error to return")
		}
		if silent == 0 {
			f.noProbe = "the tests ended while it ran, for a reason the tool cannot tell"
			if waited(bad) {
				f.noProbe = "it had to wait for the function that called the sibling"
			}
		}
		f.Silent = silent > 0

		return false, nil
	}
	harm.Made, harm.Read = made, readIn(harm.Frames, f.Func)
	if harm.Kind == "panic" && deliberate(bad, f.Func.Pkg.Module.Path) {
		return settle(Dropped, "it panics on purpose in that state: "+harm.Message)
	}
	if strings.Contains(harm.Message, "out of range") && slices.ContainsFunc(f.probes, func(p probe) bool { return p.guessed }) {
		f.noProbe = "the tool had to make up an index to call it with"

		return false, nil
	}
	if len(j.normal(sw.probe)) == 0 && len(j.normal(f.id+self)) > 0 {
		sw.probe = f.id + self // only its own tests call it on a normal value
	}
	normal := j.normal(sw.probe)
	if len(normal) == 0 {
		f.noProbe = "no test calls a sibling in a normal state"

		return false, nil
	}
	good, err := j.run(ctx, switches{probe: sw.probe, state: false, tests: normal}, j.limit)
	if err != nil {
		return false, err
	}
	if other := harmOf(good); other != nil && other.site() == harm.site() {
		return settle(Unknown, sameInNormal)
	}
	if count(good, "error")+count(good, "returned") == 0 {
		f.noProbe = "it could not be called successfully in a normal state either"

		return false, nil
	}
	if f.Cause != nil && made != "" {
		back := sw
		back.back = true
		r, err := j.run(ctx, back, j.limit)
		if err != nil {
			return false, err
		}
		if other := harmOf(r); other != nil && other.site() == harm.site() {
			return settle(Dropped, "it fails the same way with what "+made+" set to nil put back")
		}
	}
	sw.on = f.id
	fixed, err := j.run(ctx, sw, j.limit)
	if err != nil {
		return false, err
	}
	if !cured(fixed, f.Func.Pkg.Module.Path) {
		f.noProbe = "it still fails, or is not called at all, with the check added"

		return false, nil
	}
	f.Harm, f.ran = harm, sw.tests

	return false, nil
}

// normal lists quick tests in which the candidate can be called on a value in a
// normal state.
func (j *judge) normal(probe string) []string {
	tests, _ := quick(j.reach["false"+probe], j.times)

	return tests
}

// badState calls the function in the state the check is for: on a value that a
// test brought there or else, on a normal one, after calling a method that does.
// It returns that run, how to repeat it, and the method.
//
// A function that did no harm with arguments made up gets a second chance with
// the ones its own tests pass, if there is a method to bring the value into the
// state between the test's call and this one.
func (j *judge) badState(ctx context.Context, t *Try) (result, switches, string, error) {
	var (
		first     result
		firstWith switches
		firstMade string
	)
	try := func(sw switches, made string) (bool, error) {
		if len(sw.tests) == 0 {
			return false, nil
		}
		r, err := j.run(ctx, sw, j.limit)
		if err != nil || len(r.events) == 0 {
			return false, err
		}
		if len(first.events) == 0 || harmOf(r) != nil {
			first, firstWith, firstMade = r, sw, made
		}

		return !t.madeUp() || harmOf(first) != nil || count(first, "returned") == 0, nil
	}
	fromTest := func() (bool, error) {
		tests, _ := quick(j.reach["true"+t.id], j.times)

		return try(switches{probe: t.id, state: true, tests: tests}, "")
	}
	// Only a call shows that a method is why the field is nil: in a value that a
	// test made it may never have been set.
	later := t.Cause != nil
	var done bool
	var err error
	if !later {
		done, err = fromTest()
	}
	for _, id := range []string{t.id + self, t.id} {
		for i, m := range t.makers {
			if err != nil || done || id == t.id && len(first.events) > 0 {
				return first, firstWith, firstMade, err
			}
			done, err = try(switches{probe: id, maker: strconv.Itoa(i), tests: j.normal(id)}, m.Name)
		}
	}
	if err == nil && later && len(first.events) == 0 {
		_, err = fromTest()
	}

	return first, firstWith, firstMade, err
}

// madeUp reports whether any call of the candidate has an argument that no test
// passed.
func (t *Try) madeUp() bool {
	return slices.ContainsFunc(t.probes, func(p probe) bool { return p.madeUp })
}

// cured reports whether the function, in a run with the check added, was called
// and came back unharmed. The check itself may panic, if the siblings' does.
func cured(r result, module string) bool {
	if len(r.events) == 0 {
		return false
	}
	switch r.events[len(r.events)-1][0] {
	case "returned", "error":
		return true
	case "panic":
		return deliberate(r, module)
	}

	return false
}

func count(r result, kind string) int {
	n := 0
	for _, e := range r.events {
		if e[0] == kind {
			n++
		}
	}

	return n
}

// waited reports whether the last call waited for what the caller of the sibling
// held: it ended once the sibling had returned, or the tests ended too soon to
// see that but it was waiting for a lock.
func waited(r result) bool {
	for i, e := range r.events {
		if e[0] == "hang" {
			after := r.events[i+1:]

			return len(after) > 0 && after[0][0] != "stuck" || len(after) == 0 && strings.Contains(e[1], "Lock")
		}
	}

	return false
}

// harmOf reads how the last call ended, or nil if it returned.
func harmOf(r result) *Harm {
	if len(r.events) == 0 {
		return nil
	}
	h := &Harm{}
	for _, e := range r.events {
		if e[0] == "start" && len(e) > 1 {
			h.Test, h.onNil = e[1], false
		}
		h.onNil = h.onNil || e[0] == "nil"
	}
	if waited(r) {
		return nil
	}
	last := r.events[len(r.events)-1]
	if last[0] == "stuck" {
		last = r.events[len(r.events)-2]
	}
	switch last[0] {
	case "panic":
		h.Kind, h.Message = "panic", last[2]
		h.Frames = culprits(last[3:])
	case "hang":
		h.Kind, h.Message = "hang", strings.TrimSuffix(last[1], ":")
		if _, state, ok := strings.Cut(h.Message, " ["); ok {
			h.Message = strings.TrimSuffix(state, "]")
		}
		for i := 2; i+1 < len(last); i += 2 {
			at, _, _ := strings.Cut(strings.TrimSpace(last[i+1]), " +0x")
			name := last[i]
			if k := strings.LastIndex(name, "("); k > 0 {
				name = name[:k]
			}
			if strings.Contains(name, "amissCall_") {
				break
			}
			h.Frames = append(h.Frames, name+"|"+strings.Replace(at, ".go:", ".go|", 1))
		}
	case "start", "nil":
		// Neither returned nor recovered: the runtime ended the process.
		_, text, ok := strings.Cut(r.output, "fatal error: ")
		if !ok || r.timedOut {
			return nil
		}
		h.Kind = "fatal error"
		h.Message, _, _ = strings.Cut(text, "\n")
	default:
		return nil
	}

	return h
}

// culprits drops the panic machinery and the tool's own frames.
func culprits(frames []string) []string {
	frames = slices.Clone(frames)
	for i := range frames {
		// The compiler escapes a dot in a path's last element.
		frames[i] = strings.ReplaceAll(frames[i], "%2e", ".")
	}
	from := 0
	for i, f := range frames {
		if strings.HasPrefix(f, "runtime.") {
			from = i + 1
		} else if from > 0 {
			break
		}
	}
	frames = frames[from:]
	for i, f := range frames {
		if strings.Contains(f, "amissCall_") {
			return frames[:i]
		}
	}

	return frames
}

// readIn names the method that crashed if it was not called by f, but after f
// had returned.
func readIn(frames []string, f *scan.Func) string {
	if len(frames) == 0 {
		return ""
	}
	name, _, _ := strings.Cut(frames[len(frames)-1], "|")
	name = name[strings.LastIndex(name, ".")+1:]
	if name == f.Decl.Name.Name {
		return ""
	}
	for v := range f.Sig.Results().Variables() {
		if obj, _, _ := types.LookupFieldOrMethod(v.Type(), true, f.Pkg.Types, name); obj != nil {
			return name
		}
	}

	return ""
}

func (h *Harm) site() string {
	if len(h.Frames) == 0 {
		return h.Kind + h.Message
	}

	return h.Kind + h.Frames[0]
}

// deliberate reports whether the module's own code called panic.
func deliberate(r result, module string) bool {
	last := r.events[len(r.events)-1]
	frames := culprits(last[3:])

	return last[1] == "value" && len(frames) > 0 && strings.HasPrefix(frames[0], module)
}

// NoProbe says why the function was not run in the bad state, or "".
func (f *Finding) NoProbe() string { return f.noProbe }
