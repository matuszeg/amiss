# Amiss

An omission testing tool for Go: it finds the check you forgot.

Say seven methods of a type start with "if it is closed, return an error" and
one does not. Coverage and mutation testing only look at code that is there, so
neither notices. Amiss does, and then finds out whether it matters:

1. It looks for an early-exit check that most similar functions have and one
   lacks. Similar means: same receiver type, or a parameter of the same type.
   It also follows the cause: it reads which methods leave a field nil, and
   which others use that field without looking. No method name has a meaning of
   its own.
2. It waits, inside your own tests, for a value to be in the state the check is
   for (here, a closed store) and calls the function on it. If no test gets
   there, it first calls your own method that brings that about, such as `Close`,
   on a value a test made. Arguments are the ones your tests pass, where it can. If the
   function crashes or hangs, the same call on a normal value does not, and the
   crash goes away with the check added, the finding is **confirmed**.
3. It adds the check and runs the tests. If one fails, the check was left out
   on purpose and the finding is dropped.
4. If nothing crashed but the function reported success in that state, where a
   test makes a similar function report an error, the finding is **undecided**.
   So is a crash in a function that only its own package can call, one that
   needs a nil receiver or argument, or one in a state that few
   methods of the type look out for: that type may not be meant to be used then. Most of these turn out to be fine, so they
   only show with `-all`.
5. Last come the functions that lack a check which a few similar ones have, but
   most do not. For those only a crash or hang counts.

The same code gives the same findings, except where your tests themselves
behave differently from run to run. There is no AI in it.

## Try it

You need Go 1.27 or later, on Linux or macOS.

```console
$ go install github.com/matuszeg/amiss@latest
$ cd your/module
$ amiss
```

Name packages to look at less than the whole module: `amiss ./internal/store`.
This is the start of what it says about the example in this repository:

```console
$ amiss -C testdata/store
ring_sum.go:4: confirmed: Ring.Sum does not check "r.off"; 2 of 3 similar functions do (Ring.A, Ring.B)
    called when that is true: panic: runtime error: index out of range [0] with length 0
        example.com/store.(*Ring).Sum ring_sum.go:5
    state taken from TestRing
    without the check in Ring.A, the tests crash
    add:
        if r.off {
        	return 0, errors.New("off")
        }

store.go:111: confirmed: Store.Size does not check "s.data == nil"; Store.data is nil after Store.Close, and 11 of 20 functions look out for that (Store.Get, Store.Set, Store.Delete, Store.Keys and 7 more)
    called when that is true: panic: runtime error: invalid memory address or nil pointer dereference
        example.com/store.(*Store).Size store.go:114
    on a value from TestUse, after calling Store.Close
    add:
        if s.data == nil {
        	return 0
        }
```

[How it decides, step by step](docs/method.md).

## Reporting what it finds

`amiss -report dir` also writes a bug report for each confirmed finding, ready
to paste into an issue: what crashes and after what, how to see it, the
similar functions, and the check to add. No AI writes it; the same finding
gives the same text. For the example above:

````markdown
# `Store.Size` panics after `Store.Close`

`Store.Size` in `example.com/store` panics (runtime error: invalid memory address or nil pointer dereference) if it is called after `Store.Close`, which sets `Store.data` to nil. `Store.Get`, `Store.Set`, `Store.Delete`, `Store.Keys` and 7 more check for that state.

## To reproduce

With example.com/store v1.0.0, go1.27.5, linux/amd64, save this as `amiss_repro_test.go`:

```go
package store

import (
	"testing"
)

func TestAmiss(t *testing.T) {
	s := Open()
	s.Close()
	s.Size()
}
```
...
````

The test is one of the project's own, cut down to what the crash needs. Amiss
runs it on the unchanged source, where it must crash in the same place, and
with the check added, where it must not. If the project's tests never hold the
value themselves, the report instead gives a few lines to put into one of its
functions and the test to run then. And if that does not work either, it says
which test to start from. Amiss tells you which of the three you got.

What is left for you: see whether it was reported before and still happens on
the main branch, whether someone could cause it from outside (then report it
privately), and what the project asks of a report. Amiss knows what crashed,
not why it matters to anyone.

## How often it is right

Before it followed causes, on 769 open source modules it was not tuned on, it
confirmed 15 findings: 14 are genuine crashes, 11 of them worth fixing. One was a
false alarm, whose cause is fixed. Since it does, on 400 others, it confirmed 4,
all genuine crashes, 3 of them worth fixing. Since it also tries functions that
most similar ones agree with, it confirmed 5 on another 400: all genuine crashes,
2 of them worth fixing. So expect few findings, and take the ones you get
seriously.
[The study](study/README.md) lists them all.

## Before you run it

It runs your tests many times, and it calls your functions from inside them
with values the tests made. Run it only where running your tests is safe. It
does not call functions that can remove files, start programs or exit, as far
as it can see from the source. Your files are never changed: every edit goes
through the go command's `-overlay`. Tests are often ended halfway, though, so
files that they write and normally remove can stay behind, except in the
folder for temporary files.

## Flags

| Flag | Default | |
| --- | --- | --- |
| `-C dir` | `.` | run as if started there |
| `-tags` | | build tags |
| `-timeout` | `1m` | longest one run of a package's tests may take; of a slower package only the quick tests are used |
| `-j` | `2` | packages tested at the same time |
| `-scan` | off | list candidates without running any test |
| `-probe=false` | | do not call functions; nothing can be confirmed |
| `-all` | off | also show what is undecided, was dropped or could not be judged, and why |
| `-json` | off | everything, as JSON |
| `-report dir` | | write a bug report for each confirmed finding into `dir` |
| `-min-siblings` | `2` | functions that must have the check |
| `-min-share` | `0.5` | share of the similar functions that must have it; private helpers without it are not counted. Below it only a crash or hang counts |
| `-v` | off | log each test run |

Exit status: 0 nothing confirmed, 1 something confirmed, 2 an error or an
interrupted run.

## What it cannot see

- A check no other function has, unless it is about a field that is nil.
- A state that no test creates and no method without arguments, such as
  `Close`, brings about.
- Packages without tests, unless another package's tests in the module use them.
- Generated files, packages that use cgo, and, for step 2, functions with type
  parameters of their own (methods of generic types are fine).
- Tests that take longer than `-timeout` or crash by themselves; a finding says
  when some were left out.

A finding is a crash that really happened, but whether the project means to
handle that state is for you to judge.

## Contributing

False alarms are the most useful thing you can report. See
[CONTRIBUTING.md](CONTRIBUTING.md).

## License

[Apache 2.0](LICENSE)
