# Study

How often is a confirmed finding right?

- `tuned.txt`: modules Amiss was changed in response to. Several were picked
  because an earlier experiment had found crashes in them, so rates measured
  here say nothing about new code.
- `heldout.txt`: modules fixed, with versions, before Amiss was ever run on
  them.
- `heldout2.txt`: a second such list, made after the first had given too few
  findings for a rate, and before Amiss was run on any of it.
- `heldout3.txt`: a third, made after the findings from the first two led to a
  change: a crash that needs a nil receiver or argument no longer counts as
  confirmed.
- `heldout4.txt`: a fourth, made after the first two lists were used to find out
  why so many modules got no verdict, and before Amiss was run on any of it.
- `heldout5.txt`: a fifth, made after `heldout4` led to a change, and before
  Amiss was run on any of it. It is a broader pick than the others: more
  modules that parse, format or compute, fewer that open and close things.
- `heldout6.txt`: a sixth, made on 2026-12-23 after Amiss learned to follow
  causes and to use the arguments tests pass, and before it was run on any of
  it. Nobody chose these: they are a random 400 (fixed seed) of the modules that
  the other lists' modules require, in their latest releases, without cloud
  service clients and other modules of a kind that is mostly generated.
- `heldout7.txt`: a seventh, another random 400 of those modules, none of them in
  `heldout6`, made after private helpers lost their vote and before that version
  was run on it.
- `heldout8.txt`: an eighth, another random 400 of those modules, picked the
  same way but with a new filter for generated ones, none of them in another
  list under the same name. It was made on 2026-12-24 after Amiss learned to try outvoted functions, and before it
  was run on any of it.
- `run.sh` runs a list and keeps every candidate with its verdict and reason.
- `verdicts.csv`: every finding that was ever confirmed, and every undecided
  one from the set-aside lists, up to `heldout5`.
- `verdicts6.csv`: the same for `heldout6`.
- `verdicts8.csv`: the confirmed ones of `heldout8`. Its undecided ones were not
  read.

The other lists were made on 2026-12-22 from the latest releases, by hand, from
well-known Go modules.

`heldout` and `heldout2` have been tuned on, so only the others say how Amiss
does on code it has not seen. One finding in `heldout4` was wrong, and its cause
was fixed. `heldout5` measures Amiss before it followed causes. `heldout6`
measures it since. Each change after that has a section of its own.

## Outvoted functions, last: heldout8

Amiss used to leave a function alone if more than half of the similar ones lack
the check too. Now it tries those after all others, and reports only a crash or
a hang. As they come last, one run gives both counts: what is confirmed without
them, and what they add.

| Modules | Confirmed without them | Added | Modules with an added one |
| --- | --- | --- | --- |
| tuned on, 40 | 23 | 11 | 4 |
| `heldout8`, 400 | 4 | 1 | 1 |

The one added in `heldout8` is real: in tonistiigi/fsutil, `LSetxattr` panics on
a closed root, where `Mknod` returns `os.ErrClosed` and a test asks for that. The
other four are all genuine crashes, one of them real and three arguable.

The 11 are genuine crashes too, but come from only four modules: six are one
missing check in go-memdb, for reading from a write transaction that has ended,
three are a closed transaction in bbolt, and one each is in memberlist and bleve.
Only the one in memberlist was read as real: `UpdateNode` without a timeout never
returns after `Shutdown`. The rest are arguable, as the caller goes on using what
it ended. All but the one in bleve were reproduced through the public API.

So this makes no false alarm here, and adds little: one finding in 400 modules.
What it costs is time. There are about five to seven times as many functions to
try, and with 240 seconds for a module 11 of the 400 ran out of it, most before
the outvoted functions had their turn. 9891 of 16616 of those were therefore not
tried, nine in ten of them in four modules. 14 modules do not load.

One reader, Claude, decided these labels. There was no second reading, and no
person has checked them. `heldout8` was run at the commit that made the outer of
two findings give way to the inner one. A later change gives each run of the
tests a folder of its own for temporary files; the modules with an added finding
were run again with it, and give the same ones.

## Private helpers have no vote: heldout7

Amiss used to ask whether half of all similar functions have the check. In
nats-server 2.14.9 that hid `fileStore.MultiLastSeqs`, which a later release
gave the check for a closed store: 20 functions have it, but private helpers,
which leave it to their callers, outvoted them. Now a private helper without
the check does not count against it.

This was measured by what it adds, so only modules where the list of candidates
changes were run, with the version before and after:

| Modules | Candidates before | After | Modules that change | New confirmed |
| --- | --- | --- | --- | --- |
| tuned on, 35 | 2054 | 2181 | 13 | 0 |
| `heldout7`, 400 | 1162 | 1227 | 9 | 0 |

So it makes no new false alarm there, and finds nothing new either. It says
nothing about how often a finding in `heldout7` is right, since the other 391
modules were only scanned. The nine did have confirmed findings that both
versions make, seven in libopenapi 0.46.0, once that module got more than the
usual 240 seconds. All are genuine crashes of `SpecIndex` or `Rolodex` after
`Release`, read as arguable by one reader, because its comment says to call it
when nobody uses the value any more. `fileStore.MultiLastSeqs` itself is now a candidate
but gets no verdict: it can reach a call that removes files, and Amiss does not
call such functions.

## Following causes: heldout6

Of the 400 modules, 281 have no candidate, 4 do not load because their go.mod
names folders that are not published, and 96 of the other 115 get a verdict.
There are 4 confirmed findings in 2 modules:

| Finding | How it was found | First reader | Second reader |
| --- | --- | --- | --- |
| protocompile `NodeInfo.RawText` | similar functions | real | real |
| tchannel-go `fragmentingWriter.Flush` | similar functions | arguable | real |
| tchannel-go `THttpClient.ReadByte` after `Close` | cause | real | real |
| tchannel-go `THttpClient.RemainingBytes` after `Close` | cause | real | real |

All four are genuine crashes. But they are few, and three are not news.
protocompile is in `heldout5` under an older name, with the same crash. The two
of `THttpClient` are in a copy of Apache Thrift, and another copy is in a module
used for tuning. About a dozen of the 400 are such new names of modules in
other lists. So this list shows that following causes made no false alarm. It
does not show that it finds much in modules like these, many of which are small
helpers with nothing to close.

One thing speaks for the findings from outside: later releases of Apache Thrift
have the very check in `ReadByte` that Amiss suggests.

They also have one in `Write`, `WriteByte` and `WriteString`, which crash after
`Close` too. Those Amiss leaves undecided, because too few functions look out
for that state. The 124 undecided findings come from 30 causes or checks. Both
readers call 3 of those real, all in that copy of Thrift, and the second reader
10 more, mostly crashes after `Close` where the first put the blame on the
caller. So undecided findings with a cause are worth more than those without,
of which one in 179 was real. The rule was not changed for it: that would take
another fresh list.

This was run on 2026-12-23 at commit b6dc6b7, as described at the end. The disk
was nearly full for part of the run, so the 17 modules with candidates that ran
then were run again, and count with their second result. It changed no confirmed
finding.

## Results before it followed causes

| List | Modules | Confirmed | Real | Arguable | Wrong |
| --- | --- | --- | --- | --- | --- |
| heldout5, with the fix | 415 | 4 | 3 | 1 | 0 |
| heldout4 | 149 | 4 | 3 | 0 | 1 |
| heldout3 | 205 | 7 | 5 | 2 | 0 |
| *these three, untouched* | 769 | 15 | 11 | 3 | 1 |
| heldout | 50 | 5 | 3 | 2 | 0 |
| heldout2 | 139 | 6 | 2 | 4 | 0 |

- **Real**: it crashes in a state that ordinary use of the public API reaches,
  if perhaps in the wrong order, such as closing twice; and the similar
  functions handle that state.
- **Arguable**: it does crash, but only for a caller who passed invalid input
  or skipped the setup.
- **Wrong**: the state cannot reach this function, what was seen comes from how
  Amiss called it, or the check means something else there.

On the untouched lists 14 of 15 are genuine crashes and 11 are worth fixing.
Those 11 are in 8 modules. With the fix alone, on `heldout5`, all 4
are genuine crashes and 3 are worth fixing. Both are small samples: there is
about one finding in fifty modules.

The wrong one: in paho.golang the function without the check takes a lock, and
the sibling runs while its caller holds that lock. Called from there the
function waits, which looked like a hang. Amiss now lets the test go on and
looks whether the call then ends.

Of the 179 undecided findings in the five lists, one is real: in zerolog
1.35.1, `Event.Object` writes null for a nil object, while `Event.Objects` and
`Array.Object` reach a private function that crashes on it. 112 only crash when
handed nil and were put in a group by rule, not read one by one (`nil` in
`read_as`). The rest were read: they are harmless, repeat a confirmed one, or
need a caller's mistake. This is why undecided findings are hidden by default.

On the tuned list, 10 of 11 confirmed findings are real. That list was partly
chosen for its crashes.

## How often there is a verdict

Of the 958 set-aside modules, 500 have no candidate: every function has the
checks its siblings have. There is nothing to judge there. Seven could not be
loaded: three need a C library, three refer to folders that are not published,
and one is for AIX. Of the 451 others, 385 (85%) get at least one verdict.

What the changes made after the first run of `heldout3` did, with the same
tests:

| List | Got a verdict before | After |
| --- | --- | --- |
| heldout3, not looked at while changing Amiss | 67 of 91 | 78 of 95 |
| heldout4, never seen | | 65 of 72 |
| heldout5, never seen | | 149 of 175 |

The numbers of modules differ because more of them load now, and because the
first run had 100 seconds for each module and the second 240.

Why 55 in these three lists get none, five that do not load included:

| Reason | Modules |
| --- | --- |
| no test, and no method without arguments, brings a value into the bad state | 21 |
| Amiss cannot make the call: no sibling has the values, or type parameters | 8 |
| the machine or the published files: a server, a C library, missing folders, or code that does not build | 9 |
| the module has no tests for it | 13 |
| no test notices when the check is taken away | 2 |
| out of time, or no test finishes in time | 2 |

So 9 of the 55 are not about Amiss or the tests. In 34, no test gets near the
state, which is itself worth knowing about them.

## Who read the findings

One reader, Claude, decided each label, from the source and, where the reason
says "reproduced", from a crash made without Amiss.

A second reader then judged every finding that is confirmed in a set-aside
list now or was in version 0d533eb, and some undecided ones that were mixed in,
43 rows in all. It was given the finding, the code and what Amiss saw, but not
the first label, nor that some were there as a control. It made the crashes
again through the public API where it could. The two readers agree on every
confirmed finding, and differ on four undecided ones:

| Finding | First | Second |
| --- | --- | --- |
| cel-go `Issues.ReportErrorAtID` | arguable | real: `Compile` returns nil issues when all is well |
| goose `Provider.Close` | harmless | wrong: the check is about something else |
| validator `RegisterTranslation` | arguable | harmless: an empty tag only leaves an unused entry |
| opcua `EncryptUserPassword` | harmless | wrong: the check would send a password unprotected |

The second reader is a fresh session of the same kind of model, so the two may
share blind spots. No person has checked the labels.

Its closest calls among the confirmed ones: arrow `Binary.ValueOffsets` would be
arguable if an empty array without offsets counts as invalid (the module's own
`Validate` accepts it), and rosedb `Close` is safe through the top-level package
and only crashes for direct users of `index`.

## What one finding led to

In arrow-go 18.9.0, `Binary.ValueOffsets` crashes on an array with no rows whose
offsets buffer is empty. Looking into it by hand turned up a worse crash with
the same missing check, in `GetSpanOffsets`, which Amiss did not report. That
one happens in a goroutine that arrow-go starts, so the caller cannot recover
from it:

- `compute.FilterArray` and `FilterRecordBatch` crash on any string, binary or
  list input with no rows, whatever its offsets buffer. An array fresh from a
  builder or an empty slice is enough.
- `compute.TakeArray` crashes only if the offsets buffer is empty too.

It was reported to the project in private first, and this study left the module
out meanwhile. The project treats it as an ordinary bug, not a vulnerability,
found that `Filter` is hit more widely than the report said, and is fixing both
in [apache/arrow-go#1981](https://github.com/apache/arrow-go/pull/1981).

## How it was run

On Linux, 4 modules at a time, 240 seconds for each and `-timeout 20s`. In
`verdicts.csv`, `first_run` is the verdict by the version of the day the list
was first run (0ce75d2 for `heldout4`, 2ba7d2a for `heldout5`). `at_2ba7d2a` is the verdict by the
version with the fix above, which was only run again on modules with a finding,
except that all of `heldout5` was run with it.
The table gives those, plus the wrong one, which that version no longer
reports. Slow modules get further when the machine is less busy: two of the
findings in `heldout3`, in arrow, only came up in the last run.

The commits named here are from before this repository was published, so its
history does not have them. The first commit here has the code of 2ba7d2a.
