# Omission testing: the method and its terms

Mutation testing asks whether the tests would notice if code that exists were
wrong. Omission testing asks about code that does not exist: a check most
similar functions have and one lacks. Was it forgotten, and does that matter?

## Terms

- **Check**: a condition near the start of a function (within its first eight
  statements) that, when true, makes the function return or panic at once. It
  is about the receiver or parameters only, and evaluating it changes nothing.
  In `if a || b { return }`, `a` and `b` are two checks.
- **Subject**: the values the check reads, found through helper functions too.
  The subject of `if s.isClosed()` may be `s.closed`.
- **Siblings**: functions of one package with the same check. Two checks are
  the same when they read alike after the receiver and parameters are named by
  type. Only functions on the same receiver type, or with a parameter of the
  same type, are compared.
- **Candidate**: a function that could have the check and does not. It uses the
  receiver or parameter, does not itself decide on the subject, and at least
  half of the similar functions have the check. Functions that only the package
  itself can call and that lack it are not counted: a helper may leave the
  check to its callers.
- **Outvoted**: a function that would be a candidate if fewer similar functions
  lacked the check too. At least two have it, which shows that the project knows
  the state, but not that this function should mind it. So only harm counts.
- **Cause**: a field that can be nil, and why: some method sets it to nil, by
  itself or through others it calls. It is read from the code; no name such as
  `Close` means anything to the tool. A method that others can call, and that uses the field without looking whether
  it is nil, is a candidate too, whatever its siblings do. Slices are left out,
  since a nil one is as good as an empty one. So is a field that is nil because
  nothing has set it yet: using a value before setting it up is the caller's
  mistake, and in a trial on known modules every such finding was one.
- **Reckons with it**: another function of the type, not one that sets the field
  to nil, compares that field with nil, or starts with a check on a flag that the method which sets it to nil also sets.
- **Doubt**: a reason in the source why a candidate is weak, such as calling a
  function that has the check. Running it can still confirm a weak candidate.
- **Bad state**: the check's condition is true. For a cause: the field is nil.
- **Normal state**: no check of the sibling is true.
- **Probe**: a call to the candidate from the start of a sibling, on the values
  a test just passed to that sibling. The values are therefore ones that a test
  of the project really produces. With a cause, the call is made from the
  candidate itself and up to seven other methods of the type. Arguments that
  the sibling does not have are, if they are plain values (strings, bytes,
  numbers, booleans), the first ones that are not zero that a test passes to
  the candidate; else they are made up.
- **Own call**: a probe from the start of the candidate itself, when a test
  calls it: its own value and all of its own arguments, with a maker called just
  before.
- **Maker**: an exported method, with no arguments or only a context, that
  writes what the check reads or, with a cause, sets the field to nil. `Close`
  is one for `if s.closed`, if that is what it does.
- **Harm**: the probe panics, hangs for five seconds, or ends the process; or
  what it returned without an error panics when read. A call that ends once
  the sibling's own caller goes on, or that waits for a lock when the tests
  end, has not hung: it waited for what that caller held.

## Steps

For each candidate:

1. **Reach.** If nothing can call it without checking first, drop it. If its
   callers hand over values they made themselves, nobody can see from the
   source what state those are in: go on, but it stays undecided at most.
2. **Probe in the bad state.** If it returns an error every time, or panics on
   purpose (its own module calls `panic`), it handles the state: drop it. If no
   test brings a value into the bad state, call a maker on a value in a normal
   state first, and go on only if the check is then true. The finding names it.
   If the arguments had to be made up and nothing happened, try the own call:
   buntdb 1.4.0's `Load` crashes on a closed database only when there is
   something to load, which its own test provides.
3. **Control.** Probe in a normal state. Harm in the bad state counts only if
   some normal call succeeds and none fails in the same place.
4. **Cure.** Probe in the bad state with the check added. The function must be
   called again and do no harm.
   With a cause, there is one more: call the method that sets the field to nil,
   put back the fields it sets to nil, and only those, and probe. If it fails in
   the same place, something else that method did is the reason: drop it.
5. **Need.** (Not with a cause.) Remove the check from the siblings, one at a time, until a test
   fails. This shows that the project cares about the check.
6. **Intent.** Add the check to the candidate and run the tests that reach it.
   If one fails, twice, and passes without the check, the check was left out on
   purpose: drop it.

The package's own tests are used first. Where they cannot tell, so are those of
up to three other packages of the module that import it.

A function may lack two checks that both prevent one crash; only the first is
reported. Causes come last: a function with a confirmed finding is not tried
again for them. Outvoted functions come after that, when every package has had
its turn, and only if nothing is confirmed for them yet. The steps are the same,
but without harm they are dropped, and they never become undecided for reporting
success.

| Verdict | Means |
| --- | --- |
| confirmed | harm, with control and cure, and no test against the check |
| undecided | no harm, but it reports success where a sibling, by a test, must report an error; or harm in a function only its own package can call, which may never do so in the bad state; or harm for a check on one value that only the package can name, such as `if t == none`; or harm when its callers make the value themselves; or harm only when the receiver or an argument is nil itself, which may be the caller's mistake; or harm with a cause that only one of the public methods using the field reckons with, or fewer than a quarter of them, since then the type may not be meant to be used in that state; or when only a test, not a method, left the field nil |
| dropped | something showed the check is not needed |
| unknown | the tests could not tell |

*Need* is required for undecided but not for confirmed: a crash with a control
and a cure stands without it.

## What a confirmed finding claims

That this function, on a value one of the project's tests creates, perhaps
after a call to the project's own `Close` or the like, crashes or hangs; that it does not on a value where the checks do not apply; and
that the siblings' check, or a look at the field, would prevent it. It does not claim that the project's own
callers ever do this, or that the maintainers want it handled.

## What limits it

- A check that no other function has can only be found through a cause: a field
  that is nil. A closed channel, a stale index or a wrong mode is not followed.
- What sets a field is read from the source of the type's own package. A field
  set through an interface or a function value is not seen.
- There is no probe if no test and no maker produces the bad state. A check
  that uses the sibling's own arguments has no maker.
- Being watched slows tests down. Those that then no longer finish are left
  out, and the finding says so.
- Made-up arguments are plain: an empty reader, a zero, a new struct. A crash
  that needs a richer one is missed, unless a test calls the function on a
  value in a normal state and a maker does the rest.
- All of a package's edits are compiled together. If they give a package
  variable an initialization cycle, they are split until the ones that cause it
  stand alone; those are unknown.
- Edits and probes run one at a time, in the project's own test process, so a
  test that depends on time or order can still mislead.
