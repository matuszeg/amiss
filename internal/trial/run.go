package trial

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// died stands for the test process ending without finishing its tests.
const died = "(the tests crash)"

// result is one run of the test binary.
type result struct {
	failed   map[string]bool
	times    map[string]time.Duration // by top-level test
	timedOut bool
	output   string
	events   [][]string // what amissProbe logged
	took     time.Duration
}

var (
	failLine = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)
	timeLine = regexp.MustCompile(`(?m)^--- \w+: (\S+) \(([\d.]+s)\)`)
)

// switches says which edit is on and which candidate to call in which state.
type switches struct {
	on    string
	probe string
	state bool     // the check's condition, true in the bad state
	maker string   // number of the method to bring a normal value into the bad state with
	back  bool     // put back the fields that the maker set to nil, and only those
	trace bool     // note which test reaches which edit
	tests []string // nil runs all
}

func (b *bench) run(ctx context.Context, sw switches, limit time.Duration) (result, error) {
	log := filepath.Join(b.dir, "events")
	if err := os.Remove(log); err != nil && !errors.Is(err, os.ErrNotExist) {
		return result{}, err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, limit+5*time.Second)
	defer cancel()
	args := []string{"-test.short", "-test.v", "-test.timeout=" + limit.String()}
	if sw.tests != nil {
		args = append(args, "-test.run=^("+strings.Join(sw.tests, "|")+")$")
	}
	// Tests that are ended halfway leave their files behind, which can fill the
	// disk. The name is short because a socket's path has a limit.
	tmp, err := os.MkdirTemp("", "am")
	if err != nil {
		return result{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	cmd := exec.CommandContext(ctx, b.bin, args...)
	cmd.Dir = b.host.Dir
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp,
		"AMISS_ON="+sw.on, "AMISS_PROBE="+sw.probe,
		"AMISS_STATE="+strconv.FormatBool(sw.state), "AMISS_OUT="+log, "AMISS_MAKER="+sw.maker, "AMISS_ARGS="+b.argsFile())
	if sw.back {
		cmd.Env = append(cmd.Env, "AMISS_BACK=1")
	}
	if sw.trace {
		cmd.Env = append(cmd.Env, "AMISS_TRACE=1")
	}
	// Tests start processes of their own; end them with the run.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	err = cmd.Run()
	if parent.Err() != nil {
		return result{}, parent.Err()
	}
	r := result{failed: map[string]bool{}, times: map[string]time.Duration{}, output: out.String(), took: time.Since(start)}
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) &&
		ctx.Err() == nil {
		return r, err
	}
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	r.timedOut = ctx.Err() != nil || strings.Contains(r.output, "panic: test timed out after")
	for _, m := range failLine.FindAllStringSubmatch(r.output, -1) {
		r.failed[m[1]] = true
	}
	for _, m := range timeLine.FindAllStringSubmatch(r.output, -1) {
		r.times[m[1]], _ = time.ParseDuration(m[2])
	}
	if err != nil && !strings.HasSuffix(strings.TrimSpace(r.output), "FAIL") {
		r.failed[died] = true
	}
	data, err := os.ReadFile(log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	for line := range strings.Lines(string(data)) {
		r.events = append(r.events, strings.Split(strings.TrimSuffix(line, "\n"), "\t"))
	}

	if b.verbose != nil {
		fmt.Fprintf(b.verbose, "%s: on=%q probe=%q state=%t maker=%q %d tests: %.1fs, %d failed, timed out: %t\n",
			b.host.PkgPath, sw.on, sw.probe, sw.state, sw.maker, len(sw.tests), r.took.Seconds(), len(r.failed), r.timedOut)
	}

	return r, nil
}

// reach lists, for each edit, the tests that get to it, quickest first.
type reach map[string][]string

// keepArgs writes down the first value that is not zero a traced run noted for
// each argument, for later runs to use.
func (b *bench) keepArgs(events [][]string) error {
	b.kept = map[string]string{}
	var out strings.Builder
	for _, e := range events {
		if len(e) == 3 && e[0] == "arg" && b.kept[e[1]] == "" {
			b.kept[e[1]], _ = strconv.Unquote(e[2])
			out.WriteString(e[1] + "\t" + e[2] + "\n")
		}
	}

	return os.WriteFile(b.argsFile(), []byte(out.String()), 0o600)
}

// trace turns the events of a traced run into a reach. times holds the
// binary's tests; an edit reached outside a test's own goroutine counts as
// reached by all of them.
func trace(events [][]string, times map[string]time.Duration) reach {
	out := reach{}
	for _, e := range events {
		if len(e) == 3 && e[0] == "at" {
			out[e[1]] = append(out[e[1]], e[2])
		}
	}
	for id, names := range out {
		if slices.ContainsFunc(names, func(n string) bool { _, ok := times[n]; return !ok }) {
			names = slices.Collect(maps.Keys(times))
		}
		out[id] = slices.Compact(byTime(names, times))
	}

	return out
}

// byTime sorts tests quickest first, and by name where that is equal.
func byTime(names []string, times map[string]time.Duration) []string {
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(times[a], times[b]), cmp.Compare(a, b))
	})

	return names
}

// quick splits tests, quickest first, into those that finish within a few
// seconds, at least one, and the rest.
func quick(tests []string, times map[string]time.Duration) ([]string, []string) {
	var total time.Duration
	for i, n := range tests {
		total += times[n]
		if i == maxTests || i > 0 && total > 3*time.Second {
			return tests[:i], tests[i:]
		}
	}

	return tests, nil
}

// list returns the names of the binary's tests and examples.
func (b *bench) list(ctx context.Context) (map[string]time.Duration, error) {
	cmd := exec.CommandContext(ctx, b.bin, "-test.list=.*")
	cmd.Dir = b.host.Dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list tests: %w", err)
	}
	names := map[string]time.Duration{}
	for name := range strings.Lines(string(out)) {
		name = strings.TrimSpace(name)
		if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Example") || strings.HasPrefix(name, "Fuzz") {
			names[name] = 0
		}
	}

	return names, nil
}
