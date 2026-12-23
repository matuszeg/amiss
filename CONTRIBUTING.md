# Contributing

## Reporting a false alarm

Open an issue with the module and its version, the package, and what
`amiss -all ./that/package` printed. Say why the state cannot reach the
function, or why the check does not belong there. A crash or hang of Amiss
itself, or a check it should have found, is just as welcome.

## Changing the code

```bash
go test -race ./...
golangci-lint run ./...
```

CI runs both, on Linux and macOS. A fix for a false alarm or a missed check
needs a test with a small module that shows it; most of them are in
`internal/trial/trial_test.go`.

- `internal/scan` reads the source: checks, siblings, candidates.
- `internal/trial` builds the tests with the edits in them, runs them and
  decides the verdict.
- `docs/method.md` defines the terms and the steps. A change to how a verdict
  is reached changes that file too.

## The study

`study/heldout*.txt` are lists of modules that Amiss was first run on after its
rules were settled. Do not tune on a list and then quote a rate from it. If a
finding there leads to a change, say so in `study/README.md`, and measure the
change on a new list.
