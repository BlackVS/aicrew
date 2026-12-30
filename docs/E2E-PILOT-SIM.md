# The pilot simulation

The pilot simulation runs the team cycle in containers, with no person or
agent typing into it. The design is [DESIGN-PILOT-SIMULATION.md](DESIGN-PILOT-SIMULATION.md).
This document says how to run it, and what each increment adds.

**I1** (task `01a17d9a-932b`) is the stack: every party installed and
joined the way the operator installs and joins it, and a smoke check.
**I3** (task `01a17d9a-bbff`) adds the stub reviewer and the stub CI, with
fixture pull requests that verify-delivery reads. **I2a** (task
`01a186ea-0457`) adds the scripted members' turns and the cycle up to the
submitted pull request. **I2b** (task `01a17d9a-f147`) takes the cycle to
DONE: the rework, the local review, the operator's merge and the delivery
record, twice in a row. **I4a** (task `01a17d9b-3a68`) adds the pilot
cases P1 to P5 and the skip-the-fault matrix. **I4b-1** (task
`01a18ccf-d95c`) adds the fault proxies and b4's fault cases F1, F2-begin,
F3, F6 and F7 on the compose stack. **I5** (task `01a17d9b-3a78`) adds
the run's report, its bounds and the CI workflow. **I6** (task
`01a17d9b-5c3b`) adds the upgrade scenario ([below](#the-upgrade-scenario)).
b4's other faults come in I4b-2.

The merge on the hub (task `01a2607b-3504`, MERGE-RULE.md): the
simulation's forge is Gitea, on which aicrewd's merge job merges nothing.
After each accept it leaves the pull request for a person with one
escalation of category `merge`, and the operator's merge first answers it
(`merge it yourself`); the cycle's checks expect exactly that one, answered
by the operator. The GitHub merge and its escalation run in process, as
`TestMergeScenario` in `internal/server`, a step of the `pilot-sim` job.

## Running it

On Linux with Docker, best on a host of its own (see "A dedicated host"
below). A Windows desktop works too, through WSL with Docker Desktop's
WSL integration switched on for the distribution, but there the run
competes with everything else on the desktop for memory.

```sh
[AICREW_SIM_SKIP_FAULT=CASE] [AICREW_SIM_IGNORE_MEMORY=1]
[AICREW_SIM_HANG=SCENARIO[:SECONDS]] scripts/pilot-sim.sh [-cases LIST] [-keep] [-out DIR]
[PILOTSIM_PREVIOUS=vX.Y.Z] scripts/pilot-sim.sh -upgrade [-keep] [-out DIR]
[AICREW_SIM_QUEUE_OFFER_SECONDS=N] [AICREW_SIM_QUEUE_LATE_SECONDS=N] [AICREW_SIM_QUEUE_STRICT=1] scripts/pilot-sim.sh -queue [-keep] [-out DIR]
```

- `-cases LIST` runs the chosen cases without the two cycles (see "Which
  run a pull request needs").
- `-upgrade` runs the upgrade scenario instead of the cycles and the cases
  (see "The upgrade scenario"). `PILOTSIM_PREVIOUS` overrides the release
  it upgrades from, for a run by hand.

- `-queue` runs the queue scenario instead of the cycles and the cases
  (see "The queue scenario").
- `-out` is where the staged image contexts, the logs and the reports go
  (default `.work/pilotsim` in the repository).
- `-keep` leaves the stack up after the run and prints two `docker
  compose` commands, each with its environment: `ps`, to look inside, and
  `down -v --remove-orphans`, which removes the stack with its volumes.
  Remove a kept stack with that second command, never with `down` alone,
  which leaves the volumes. Without `-keep` the stack and its volumes are
  removed at the end, green or not, and the run fails if anything of the
  project is left (see "On a shared Docker host"). Every run starts by
  removing a stack an earlier `-keep` left.
- `AICREW_SIM_SKIP_FAULT=CASE` runs only the case CASE belongs to, without
  CASE's fault. CASE is one of `P1` to `P5` (see "The pilot cases") or a
  part of a fault case, such as `F1-claim-request` (see "The fault
  cases", which lists them).
- Before it builds anything, the script removes a leftover stack and
  checks the host's available memory (`MemAvailable` in `/proc/meminfo`)
  against the 4096 MiB a run needs. With less it exits 2, naming both
  amounts. `AICREW_SIM_IGNORE_MEMORY=1` runs it anyway, deliberately.
- `AICREW_SIM_HANG=SCENARIO[:SECONDS]` hangs one scenario to test its
  bound (see "The bounds").

It needs Docker with Compose v2, the Go that `go.mod` declares or later, Python 3, `ps`, and network
access: the images install aimem from its GitHub release, and the hub
imports the ai-skills release archive, as an operator's hosts do.

The script exits 0 when the stack is healthy, the stubs' fixtures pass,
two cycles reach DONE with their delivery records and the pilot and fault cases pass; with
`-cases`, when the chosen cases pass instead of the cycles and all the cases; with
`-upgrade`, when the setup on the previous release, both cycles, the
upgrade and the reads of the first cycle pass. Otherwise it exits non-zero
and prints a line that names the scenario that failed (`pilot-sim: FAILED in
case-R1: ...`) and the last lines of every container's log. Either way the full
logs are in `DIR/logs/` and the report in `DIR/report.jsonl` (see "The
report").

### Which run a pull request needs

| When | The run |
| --- | --- |
| Before the merge of a pull request that changes the launcher or a case of the simulation | the smoke check and the changed cases: `scripts/pilot-sim.sh -cases LIST` |
| Before an aicrew release, once, at the release preparation | the whole simulation: the label `pilot-sim` on the release-preparation pull request, with its four jobs green ([DEVELOPMENT.md](DEVELOPMENT.md#releasing)). The script without a list is the first of the four |

- **A pull request that changes the launcher and no case** runs the cases
  that exercise the changed behaviour, at least one. Its description names
  them, with the reason for the choice. A reviewer may ask for a further
  case before the merge.
- The description says which cases ran, at which commit, and how long the
  run took.

```sh
scripts/pilot-sim.sh -cases R1
scripts/pilot-sim.sh -cases R1,P2
```

LIST is one or more names from the table below, with a comma alone between
them. The run is the setup, the smoke check, the stubs' fixtures, the
chosen cases and the check of the members' hub names. It leaves out the two
cycles, and the check that every documented step was executed. When the
cases have passed, a line names them and says that it was not the whole run.
That line is the summary of the cases and not the result: the teardown and
the report come after it and can still end the run with exit 1. The result is
the exit status.

**The order** is always that of the whole run, whatever order LIST has, and
the script says so when the two differ. Three places need it: E2 checks
that aicrewd's host has no architect directory, which E1 makes; R1 removes
the independent member, which U1, M1, F2 to F5, F8, L1 and L2 use; and P3
leaves two members held and a turn cost in the store.

**What a case needs.** The table has every case in that order, with the
time of a run of that case alone, from the start of the script to the end
of its teardown (measured on 2026-12-28, R1 on 2026-12-29, on a host with 6 vCPU and 16 GB,
with the images' layers cached; F2 before its part F2-grant, which took
44 seconds in a run on 2026-12-30). A case that needs an earlier one's work
makes it itself, or the script adds the case that does.

| Case | Alone | Needs beside the setup, the smoke check and the fixtures |
| --- | --- | --- |
| P2 | 8 min 02 s | nothing |
| P5 | 9 min 23 s | nothing |
| P4 | 7 min 54 s | nothing |
| E2 | 8 min 30 s | that E1 has not run |
| E1 | 8 min 35 s | nothing |
| O1 | 7 min 53 s | nothing |
| O2 | 3 min 27 s | an offer with a process pin; it makes one when the store has none |
| U1 | 5 min 07 s | no unacknowledged message of the independent member; it waits for that first |
| M1 | 3 min 45 s | nothing |
| P1 | 8 min 31 s | nothing |
| F1 | 8 min 25 s | nothing |
| F2 | 6 min 43 s | an offer with a process pin; it makes one when the store has none |
| F3 | 8 min 06 s | an offer with a process pin; it makes one when the store has none |
| F4 | 3 min 21 s | an offer with a process pin; it makes one when the store has none |
| F5 | 4 min 23 s | an offer with a process pin; it makes one when the store has none |
| F6 | 7 min 20 s | nothing |
| F8 | 12 min 34 s | nothing |
| F7 | 3 min 38 s | a case with an attempt; the script adds F4 when the list has none before it, and the time here includes F4 |
| L1 | 13 min 34 s | nothing |
| L2 | 3 min 16 s | nothing |
| R1 | 9 min 24 s | the independent member in the team |
| P3 | 4 min 49 s | nothing |

**A refused list.** No value, an empty list or an empty name in it, a space,
a name that is no case (`r1`, or a part of a case such as
`F1-claim-request`), a repeated name, a second `-cases`, and `-cases` with
`-upgrade`, `-queue` or `AICREW_SIM_SKIP_FAULT`: the script says which in
one line and exits 2 before it builds or starts anything.
`e2e/pilotsim/select.sh` holds the choice and the order, and
`e2e/pilotsim/select_test.sh` tests both without Docker.

**F7** scans what ran before it for the run's secrets. In a run of chosen
cases it therefore knows fewer of them, and the script names the cases
whose traces it scanned. The full scan for secrets is the whole run's.

### A dedicated host

A host that runs nothing else keeps the simulation from competing with an
operator's desktop. On a desktop, the agent harness running the
simulation can be stopped for low host memory while the stack itself
stays small.

**What it needs.** A Linux host (a VM is fine), with at least 2 vCPU and
6 GB of memory; 6 vCPU and 16 GB leave ample room. About 10 GB of free
disk covers the images, the Go build cache and the reports. Full runs
measured, sampled every 5 seconds:

| Phase | Memory |
| --- | --- |
| idle host | about 0.6 GB used |
| the Go build of this tree's binaries (the run's peak) | about 1.3 GB used on the host; one `compile` process up to 335 MiB |
| the stack, during the cycles and the cases | Gitea up to 301 MiB, each member up to 64 MiB, aimem up to 56 MiB, aicrewd up to 30 MiB, each stub up to 15 MiB |

Every compose service has a memory limit of at least twice its peak:
Gitea 768 MiB, each of the three members 512 MiB, aimem and aicrewd
256 MiB each, the stubs and sim-ca 128 MiB each, and the four fault
proxies 64 MiB each, 3.4 GiB in all. The 4096 MiB the script asks for is
those limits plus the build beside them. A full run
takes about 87 minutes with the three members (86 min 2 s and 87 min 18 s
on GitHub's hosted runner, 2026-12-23), and each new case adds to it.

**Setup.** On the host, as an ordinary user in the `docker` group:
- Docker Engine with the Compose v2 plugin (and buildx, which Compose
  builds with);
- git, Python 3 and curl;
- Go, the version `go.mod` declares or later. A distribution's Go is
  enough when it is recent enough; `GOTOOLCHAIN=auto` fetches a newer one
  when `go.mod` asks for it;
- outbound HTTPS to GitHub (the aimem and ai-skills releases, Go modules)
  and to Docker Hub (the base images and Gitea).

**Running there.** The script runs on the host from a checkout there, so
the build, the stack and the checks all stay off the desktop.
`DOCKER_HOST=ssh://` would leave the Go build and the checks on the
desktop, so it is not the way to use such a host. Over ssh, with a key
made for this host only:

```sh
ssh -i <key> <user>@<host> 'cd aicrew && git fetch -q && git checkout -q <branch> && git pull -q --ff-only'
ssh -i <key> <user>@<host> 'cd aicrew && mkdir -p ~/runs && setsid -f sh -c "scripts/pilot-sim.sh -out ~/runs/out-<name>; echo exit=\$?" > ~/runs/pilotsim-<name>.log 2>&1 < /dev/null'
ssh -i <key> <user>@<host> 'tail -n 3 ~/runs/pilotsim-<name>.log'
scp -r -i <key> <user>@<host>:runs/out-<name> .
```

`setsid -f` starts the run in a session of its own and returns at once,
so the run goes on when the ssh session ends. A trailing `&` instead
keeps the ssh session open until the run ends. The last
line of the log is the exit code, and the reports, the snapshots and the
containers' logs are in `out-<name>`.

### On a shared Docker host

A host whose Docker serves other projects too is shared: what one project
leaves there, another cannot tell from its own. The simulation's project
name on such a host is `pilotsim` (the `name` of
`e2e/pilotsim/compose.yaml`). Every agent and person working for this
project there keeps to these rules, in the runner and in any command run
by hand:

- **a. One name.** Everything belongs to the compose project `pilotsim`:
  its containers carry the compose project label, and its named volumes
  and its network carry the `pilotsim_` prefix and that label.
- **b. A label on what compose does not make.** A container started
  outside compose gets `--label project=pilotsim`. A volume made by hand
  gets that label and the `pilotsim_` prefix.
- **c. No anonymous volumes.**
  - A one-off container runs with `--rm`.
  - A container removed by hand goes with `docker rm -v`.
  - A stack whose data is disposable goes down with `docker compose down -v`.
  - Where an image declares a volume, compose mounts a named volume (or a
    tmpfs) over that path. The forge image declares `/data`, which the
    stack mounts as `gitea-data`.
- **d. Judge only one's own.** Cleanup and checks read only the
  project's own resources, by its label or prefix. They never compare the
  host's whole list of containers, volumes or images with a fixed list.
- **e. Nothing host-wide.** No `docker system prune`, `docker volume
  prune`, `docker image prune -a` or `docker builder prune`, and no
  removal of anything that does not carry the project's name or label.
- **f. Others' leftovers stay.** A leftover that is not the project's is
  left alone and reported, with its name, creation time and size, to
  whoever coordinates the host.

The runner checks a and c on its own resources only:
- After the members start, every volume a container of the stack mounts
  must carry the project's label, so an anonymous volume fails the run,
  naming the container and the path.
- Without `-keep`, after the final `down -v`, nothing carrying the
  project's label may be left (containers, volumes, the network), and
  none of the volumes it recorded from the mounts.

## The report

Each run writes `DIR/report.jsonl`, one JSON object per line in b4's
record shape (docs/E2E-REAL-AIMEM.md, "The report"), each with its `type`
and its time `at`:

- `run`: the aicrew commit, the aimem and ai-skills versions, the OS, the
  architecture, Docker's version, the Go of the report tool, and the
  skipped fault, the hung scenario or the chosen cases (`cases`) if any.
- `scenario`: one per scenario (`setup`, `smoke`, `fixtures`, `cycle-1`,
  `cycle-2`, then `case-P2` and on in the order the cases run), with its
  `result` (`PASS` or `FAIL`), its duration, its bound, and for a failure
  the reason.
- `step`: one per step snapshot, with its scenario, its name, its
  directory under `DIR` and its checks (`passed`, `failed`, or `none` for a
  snapshot no check reads).
- `store_diff`: one per step, beside it. `aicrewd` holds each table of
  aicrewd's store that changed since the step before (`against` names it):
  the rows it `gained` and `lost`, and the `changed` ones by their key,
  with each changed field before and after. `aimem` holds the same for
  aimem's reads of the step's task, against the last step that read the
  same task (`aimem_against`): the task's and the reservation's fields,
  and the comments and history entries. A list longer than 100 rows is cut
  there, with the rest counted in `gained_more`, `lost_more` or
  `changed_more`, and a text value longer than 300 bytes is cut with its
  length.
- `fault`: each fault, `armed` or (under `AICREW_SIM_SKIP_FAULT`)
  `left_out`, with its case and what it does.
- `observation`: each part checked expected-to-fail, with the gap's task.
- `skip_verdict`: under `AICREW_SIM_SKIP_FAULT`, `failed_as_expected` with
  the point where the case's absence showed, or `not_as_expected` with the
  reason.
- `summary`: the scenarios passed and failed, the steps, the exit code,
  `green`, the run's duration, the failure if any, and
  `secrets_redacted`.

A run is green when its exit code is 0: every scenario `PASS`, and under
`AICREW_SIM_SKIP_FAULT` the case's own scenario `FAIL` with the verdict
`failed_as_expected`. A red run's report ends at the failing scenario,
and the step before the failure carries its checks and its store diff.

The runner records events in `DIR/events.jsonl` as the run goes, and the
report tool, `e2e/pilotsim/cmd/simreport`, writes the report from them
and the step snapshots when the run ends, green or not. It checks every
record against this shape before it writes the report, and replaces any
of the run's known secrets (case F7's inventory) in a value with its
number. Its test runs it on a recorded red run: two step snapshots from
the lab host and the events of a scenario that failed at its second step.
Beside the report, the run copies every container's log to `DIR/logs/`
and each member home's `docs/`, `logs/` and `state/` to `DIR/homes/`; no
credential lives there. A step snapshot copies the files of each home its
checks read to `homes/ROLE/`; a file the home does not have is copied
empty, as the checks read it, and named in the snapshot's
`homes/missing.txt`, one `ROLE FILE` per line. A copy that fails
otherwise fails the run.

## The bounds

Every wait has its own timeout. Each scenario has a bound: the setup 30
minutes (it builds the binaries and the images), the smoke check 15, the
fixtures 10, each cycle 15, each case 20 and the hub names' check 5; the
upgrade and queue scenarios name theirs in their sections. A watchdog
beside the runner checks the open scenario's bound every 2 seconds. At the
bound it stops the runner's commands, a hung `docker compose exec`
included, and the run fails with the bound it crossed; the report and the
logs are written as on any failure, and the stack is removed unless
`-keep` is given.

The bounds guard against a hang, not a slow host. A scenario's bound is
more than twice what the scenario takes in a green run. The whole run has
no bound of its own: it grows with every case, and a run that goes from
scenario to scenario is healthy however long it takes. `report.jsonl`
gives each scenario's duration beside its bound. In CI the job's timeout
is the backstop, for what no scenario's bound ends, such as a teardown
that hangs. It is at least about twice what the job takes in a green run, and is
raised when the job has grown; a job it ends writes no report.

`AICREW_SIM_HANG=SCENARIO[:SECONDS]` tests this: the scenario (any after
the setup) starts with a command in sim-aicrewd that never returns, and
SECONDS, if given, is its bound. With `AICREW_SIM_HANG=cycle-1:60`, the
run fails about a minute into the first cycle, at "scenario cycle-1's
bound of 60s", and no container or volume is left.

## Failed commands

The runner's scripts run under errexit, pipefail and an ERR trap that
fails the run, but errexit does not see every failed command: a command in
a condition, a command substitution whose status nobody reads, or an
assignment that returns another command's status. In such a place a
failed command must not record a pass, or a fact as if the command had
answered. So the scripts take a value first, as `v=$(cmd) || fail "..."`,
and then use it. In the fault cases, where the failure or the empty
answer of a command is itself what a case observes (the replay of a
claim, the hub's answer to an edit, the calls a member made, the hold's
state), `observe KEY CMD...` records CMD's exit as the fact `KEY_status`
beside its output; `fact_of KEY CMD...` stops the run on a failure or an
empty answer no case observes.

`e2e/pilotsim/errexit_forms.py` finds these places. It reads a script's
lines as one script, splits it into its commands, inside command
substitutions too, and reports four forms:

- `cond`: a command in a condition: before `||` or `&&`, after a leading
  `!`, or between `if`, `elif`, `while` or `until` and its `then` or `do`;
  every member of a pipeline there, and every command inside a compound
  command that stands there: a `{ }` group, a `( )` subshell, `if`, a
  `for`, `while` or `until` loop, or `case`, nested ones included and also
  when the compound command spans lines, as in `{ v=$(f); g "$v"; } || fail`.
- `arg`: a `$( )`, `<( )`, `>( )` or backtick substitution whose status
  nobody reads: in an argument, an assignment-shaped argument such as
  `echo count=$(false)`, a string, a redirection, a `[ test ]`, a `for`
  list, a `case` word or an unquoted here-document.
- `list`: an assignment that returns another command's status: two
  substitutions in one command of assignments, or `local`, `export`,
  `declare` or `readonly` with a substitution.
- `unread`: a line whose `$( )`, `<( )` or `(( ))` the check finds not
  closed inside the line. The check reads the rest of the script without
  that line, and reports the line itself, so such a gap fails the lint.
  The same holds for a
  line where text the check does not split into commands starts and never
  ends: a quote, an ANSI-C string `$'...'` or a backtick that does not
  close before the end of the file, a here-document whose delimiter line
  never comes (also one opened on the file's last line), and a `<<` with
  no word after it. A here-document opens only where bash opens one, not
  inside `(( ))` or `$(( ))`, where `<<` is a shift, and its delimiter is
  the whole word after `<<`, its quotes removed. Its body ends at the first
  line that equals that word exactly; only `<<-` drops the line's leading
  tabs first.

It does not report three shapes that are harmless by construction: a test
in a condition (`[`, `[[`, `test`, `true`, `false`, `:`, `read` or
`(( ))`) with no substitution in that command; `NAME=$( )` as a command of
its own, alone or before `||`; and a substitution of one simple command
named in its list `CANNOT_FAIL` (`date`, `dirname`, `pwd`, `printf`, and
the runner's `mhome` and `reservation_path`). It reads lines, not function
bodies: a function that runs inside `$( )` runs without errexit, so each of
its steps but the last returns on its own failure (`|| return`), which the
check cannot see. It reads a command's first word as its name, so it does
not see through a prefix such as `time`: `time { f; g; } || h` is not
reported.

The check is a heuristic reader, not a Bash parser, and it has known
limits: three shapes it reads otherwise than bash, so that it can lose the
lines after them without a report.

1. A `#` comment directly after `|`, `&` or a subshell's `)`, such as
   `f |# it's`: bash starts a comment there, the check does not, and a
   later stray quote (an apostrophe in a comment such as `# don't`) can
   close the quote it opens.
2. A nested subshell written `((` without a space, such as `((cd x); y)`:
   bash reads two subshells, the check an arithmetic command that does
   not close.
3. In a here-document with an unquoted delimiter, a line that ends in an
   odd number of trailing backslashes: bash joins it with the next line
   before it compares the delimiter, so `a \` followed by `EOF` does not
   end the body, while the check compares each line and ends it there,
   then reads the rest of the body as commands.

The lint reports each of them and fails, naming the limit and the line
(`FILE:LINE: stated limit N, ...`), so a runner script cannot gain one
unseen. It finds the first on the raw lines, inside quotes, comments and
here-documents too, and the other two where it opens an arithmetic span
(`((` or `$((`) or a here-document body; a `((` still open at the end of
its line is reported, since there it cannot tell. The first also matches
`$(f)#x`, which bash reads as one word: write a space before such a
comment, write `( (` for a nested subshell, and quote the delimiter of a
here-document whose lines end in a backslash. That none of the runner's
scripts has these shapes is the lint itself, run from the repository's
root:

```sh
python3 e2e/pilotsim/errexit_forms.py --baseline e2e/pilotsim/errexit_baseline.tsv
```

A single quote inside a double-quoted `${ }`, such as `"${y:-'a'}"`, is
not a limit: the runner's scripts are bash, and bash pairs such quotes
(5.2.37 and 5.3.9 were run; an unpaired one, `"${y:-it's}"`, is a syntax
error there), as the reader does, also when the quote spans lines.
`errexit_forms_test.py` holds each limit with a sample and a near miss,
and the paired quotes with `${ :-}`, `${ #}` and `${ /}`.

Every other place it reports in the runner's scripts (`scripts/pilot-sim.sh`
and `cases.sh`, `mail.sh`, `faults.sh`, `queue.sh`, `restart.sh` and
`restart_test.sh` in `e2e/pilotsim/`) is in its baseline,
`e2e/pilotsim/errexit_baseline.tsv`, with the pattern that says why it is
harmless:

- `H2`, a checked branch or a predicate: the failure goes to the handler
  after `||` (`fail`, `exit`, `return`, a status kept, or a deliberate
  `|| true`), to the other branch of `if`, `while`, `until` or `!`, or is
  the predicate's false answer; the condition is one command, a wrapper of
  one command, or a function whose every step is checked.
- `H4`, diagnostics written after the verdict is fixed (`collect`, `fail`,
  `finish`, the watchdog): a failure loses a log, not a verdict.
- `H6`, text only: a message's words, a value a constant's words make, or
  a deliberate fallback value.
- `H7`, a comparison or an input that fails safe: an empty result does not
  match the expected value (`[ "$(cmd)" = value ]`, `expect_out`), or
  makes the command it feeds fail, so the run fails instead of passing.

`scripts/check-repo.sh` runs the lint, `python3
e2e/pilotsim/errexit_forms.py --baseline e2e/pilotsim/errexit_baseline.tsv`,
which fails on a reported place the baseline does not hold, on an entry no
place matches any more, and on an entry without one of these patterns. An
entry is the file and the line's text, not its line number, so a move does
not change it. After a change to a script, regenerate the baseline with
`python3 e2e/pilotsim/errexit_forms.py --write-baseline
e2e/pilotsim/errexit_baseline.tsv`: it keeps each held entry's pattern and
writes a new place as `NEW`, which the lint refuses until the place is
changed or a pattern with its reason replaces `NEW`.
`e2e/pilotsim/errexit_forms_test.py` holds the check's table of shapes.

## In CI

`.github/workflows/pilot-sim.yml` runs the simulation nightly on main, by
hand (`workflow_dispatch`) on any branch, and on a pull request that
carries the label `pilot-sim`, the gate the e2e (real aimem) workflow
uses. It never runs on every push. The job's timeout is 180 minutes, the
backstop of "The bounds". It keeps `DIR` as the artifact
`pilot-sim` for 14 days: the report, the events, the step snapshots, the
logs and the homes, without the staged binaries.

A second job, `pilot-sim-upgrade`, runs `scripts/pilot-sim.sh -upgrade`
on a runner of its own, so the nightly run takes no longer. It runs under
the same label and has the same not-requested check of its own
(`pilot-sim-upgrade (not requested)`). Its checkout is the whole history
with the tags, which the choice of the previous release reads. Its timeout is
45 minutes. Its artifact is `pilot-sim-upgrade`. On a host of its own, run the two one
after the other, never together: each needs the memory above.

A fourth job, `pilot-sim-queue`, runs the queue scenario in strict mode
(`scripts/pilot-sim.sh -queue` with `AICREW_SIM_QUEUE_STRICT=1`, [below](#the-queue-scenario))
on a runner of its own, under the same label and with its own
not-requested check (`pilot-sim-queue (not requested)`). It fails when the
second of two READY tasks, or a task filed on an empty board, is not
offered within the scenario's bound, or when the empty wait was not quiet
(a member that ran a turn there, or a turn mark that cannot be read). Its timeout is 120 minutes, and its
artifact `pilot-sim-queue` holds `queue-two/record.md` and
`queue-late/record.md` with the rest of the run's output.

## What I1 builds

`e2e/pilotsim/compose.yaml` runs one network and these containers:

| Container | What it is | How it is installed |
| --- | --- | --- |
| `sim-ca` | a one-shot job: the run's throwaway CA, a certificate for each service, and their SPKI pins | `simca` (`e2e/pilotsim/cmd/simca`), on the CA code the b4 harness uses (`e2e/testca`) |
| `sim-aimem` | `aimem serve`, the hub | the tested aimem release (`internal/agent/supported.json`), installed on the first start by that release's `install-hub.sh` in its install-only mode (`AIMEM_NO_SERVICE=1`) from the staged asset (`AIMEM_PREBUILT_DIR`, checked against the release's `SHA256SUMS`); the container then runs the serve command the installer prints on its last line. The introspection credential's file is added to the env file by hand, as aimem's hub runbook says |
| `sim-aicrewd` | `aicrewd -config …` | `install-aicrewd.sh` with `AICREW_NO_SERVICE=1` and `AICREW_PREBUILT_DIR`, from this tree's binaries; the container runs the command it prints |
| `sim-gitea` | Gitea 1.27 with TLS from the run's CA | the pinned image, configured by its own CLI and API |
| `sim-hands`, `sim-ci` | the stub reviewer and the stub CI ([below](#the-stub-reviewer-and-the-stub-ci)) | `simstub` (`e2e/pilotsim/cmd/simstub`) in one image, `e2e/pilotsim/stub/` |
| `sim-px-aimem`, `sim-px-crew`, `sim-px-peer`, `sim-px-hub`, `sim-px-forge` | the fault proxies ([below](#the-fault-cases)) | `simproxy` (`e2e/pilotsim/cmd/simproxy`) in one image, `e2e/pilotsim/proxy/` |
| `sim-coordinator`, `sim-worker`, `sim-indep` | one member home each, `aicrew-agent serve`; `sim-indep` is an independent member, whose steps the fault cases drive ([below](#the-direct-steps)) | `boot.sh` with `AICREW_PREBUILT_DIR`; aimem's verifying boot script taken at the tested tag, as `aicrew-agent check` instructs; no ai-skills; then docs/BRING-UP.md's preflight and join (member.sh, [below](#where-the-simulation-differs-from-the-document)), which installs the skills from the hub inside the team's conversation, as on a person's hosts (BRING-UP.md, step 6). Only the upgrade scenario's previous release, which has no such path, installs ai-skills from its release archive checked against `SHA256SUMS`, as that release's homes had them |

The member's client is `aicrew-simclient` (`e2e/pilotsim/cmd/aicrew-simclient`),
installed as `claude` on the image's `PATH`, where a member finds its
client. It answers what `aicrew-agent check`, serve's model probe and the
turn loop ask:
- `--version` gives the tested Claude Code release;
- `mcp list` and the init event show what the home wires. The client finds
  it the way Claude Code does, and checks the aimem server with a real MCP
  initialize;
- the model probe gets one finished turn, with no model call;
- a turn runs the role's script ([the cycle](#the-cycle)).

Anything else exits 2 ("not simulated").

TLS is real everywhere:
- aicrewd and the hub pin each other's SPKI;
- the members trust aicrewd by `spki_sha256`; they and the hub reach
  aicrewd through a fault proxy that presents aicrewd's own key;
- the members' aimem checks the hub's certificate against the run's CA
  and its name: it reaches the hub through `sim-px-aimem`, which presents
  the hub's certificate, issued with `sim-px-aimem` as a second name;
- Gitea's certificate chains to the run's CA, which every container trusts
  through `SSL_CERT_FILE`, and the members' git through `GIT_SSL_CAINFO`.

## The operator's steps

`scripts/pilot-sim.sh` plays the operator, each step with the product's own
command on the host it belongs to. Where [BRING-UP.md](BRING-UP.md) writes
the step, the runner runs the document's own line: each is marked there
with a step id (`<!-- run: ID -->`, which leaves the rendered page as it
was), and the runner reads it with `e2e/docsteps` and fills in its
placeholders. A scenario declares the ids it runs
(`e2e/docsteps/scenarios.json`), and a full run fails at its end when it
did not run one of them; `go test ./e2e/docsteps` checks that the
scenarios together run every marked line but the exemptions below, and
parses every `aicrew` and `aicrew-agent` line with this tree's binaries.

The document's "Check:" sentences are asserted the same way. Each carries a
check marker right after the word (`Check: <!-- check: ID -->`), and
`e2e/docsteps/checks.json` names the scenarios that assert it, the Go
tests that assert a part no scenario can reach (a conflict in the rerun of
join, a failing preflight, step 8's Windows lines), or its exemption with
the reason. The one exemption is `service-running`, step 7's `service
status`: the simulation's members run without a service manager (below).
The runner records a check in `OUT/checks.ran` once its assertion held,
mostly through `e2e/pilotsim/bringup.py` on what the document's line
printed; a member keeps what each of its lines printed in `/sim/in/ID.out`
(`member/doclines.sh`). The upgrade scenarios bring the team up with the
previous release, which the document does not describe, so they declare
only the checks of the hub's aimem and of the upgrade's rerun of join,
which is this tree's. A full run fails at its end when it did not assert a
check its scenario declares (`docstep asserted`), and `go test
./e2e/docsteps` fails on a sentence without a marker, on a marker that
nothing asserts and that is not exempt with a reason, on an exemption
without a reason, on a named test that `go test ./...` does not run on
a pull request's systems, Linux and Windows (`go list` says which files), and on a scenario that no run verifies: the scenarios
are those the scripts' `docsteps_verify` calls name. Each check of
`bringup.py` compares the output with the value the run knows (the team,
the labels, the run's start, the staged agent's build as `go version -m`
reads it, the client the image installs, the skills in the member's home
and the ai-skills release, the architect directory and the credential
file the seat reads, the pull request that waits and its repository, the
agent each join names), check's text is compared line by line with the
report its `--json` gives, and `bringup_test.py` gives each clause a
well-formed wrong output: a value changed, a line or row added beside the
right one, or a field the product sets as a state (an escalation's answer,
a blocker's reason).

The simulation uses the document's names: the team `crew`, aicrewd's hub
alias and the members' `main`, the aimem users `crew-coordinator`,
`crew-worker` and `crew-independent`, and each member home at join's
default, `~/aicrew/agents/LABEL`.
1. In Gitea:
   - the `operator` account, one account per member and one per stub
     (`sim-hands`, `sim-ci`), each with its own token;
   - the repositories `pilot` (the team's) and `fixture` (the stubs'
     fixtures), with the members and the stubs as collaborators and the
     labels `review-this`, `hands-reviewing` and `hands-reviewed`, as a
     real reviewer's site has them;
   - the public repository `process`, the project's process set
     (`e2e/pilotsim/hub/process/`), from which the hub imports the set and
     the members' automations read their points.
2. On the hub: `aimem tasks on`, `aimem process select` (the `process`
   repository's commit), `aimem project repo set`, and
   `aimem identity peer provision`. The peer's credential directory is then
   copied to aicrewd's host.
3. On aicrewd's host:
   - `aicrew status`, `aicrew hub add`, then a restart of aicrewd;
   - `aicrew team setup`, the document's grant run by the hub's admin,
     then setup again;
   - `aicrew team toolchain --team-name crew --project pilot --toolchain dev-go`,
     the toolchain step of docs/BRING-UP.md, with its check: `aicrew team
     show` must name `dev-go` for the project. It runs before any member
     joins, so each worker's launcher records the selection when it starts;
   - `aicrew hub-credential issue` for the hub's introspection credential.
4. Each stub's token in its own `/sim/in`, then the scenario file.
5. `aicrew team pause` for the bring-up, then per member:
   - an aimem user and a user token, `aicrew invitation issue`;
   - the member's input files, among them the document's lines it runs:
     `aicrew-agent version`, `aimem version`, `claude --version`, the
     preflight and join;
   - the simulation's CA in the member's system trust;
   then `aimem access list` and `aicrew invitation list`.
6. After the smoke check, each member's `aicrew-agent join --home HOME`
   on its linked home, `aicrew status`, and `aicrew team resume`.

Every input a person would give is a file written before the member
starts: the invitation code, the aimem token, the forge token and the
hub's CA, under the names the document gives them (`invite.code`,
`member.token`, `forge.token`, `hub-ca.pem`). Each is owner-only in the
member's `/sim/in`, and the script then writes `ready` there. The member
runs the document's lines there. The member joins with them and removes them, then runs serve. As
an installed member's service does, the container starts serve again
10 seconds after a failure, but not after a clean stop or exit 2: a
member whose session refresh meets the hub away for longer than its old
handle lives (case F8-long) comes back once the hub does. A clean stop ends the container. After
exit 2, and after the stop of the service in case R1, the container stays up
with serve stopped, as a host stays up when
its service stops, so check and an instruction still run in the home; the
smoke check fails at once on member.sh's line for it.

No secret is printed or passed as an argument. A token or code goes from
the container that makes it to the one that reads it through a pipe.

### Where the simulation differs from the document

Each difference is in one place in the scripts, named in the table.

| Difference | Where | Why |
| --- | --- | --- |
| join and its rerun run with `AICREW_NO_SERVICE=1` | `member/member.sh`, `mrejoin` in `scripts/pilot-sim.sh` | the containers have no systemd user manager; member.sh restarts serve as the installed service would |
| join runs with `AICREW_BASE` naming the export, when the member was installed from it | `member/member.sh` | the upgrade scenario's previous release is installed from the aiforge export, as on a closed network |
| the simulation's CA is added to each member's system trust | the members' loop in `scripts/pilot-sim.sh` | the document's `ca_dns` trusts the system roots; a host on a private CA has it there |
| aimem-timed is `/usr/local/bin/aimem`, ahead of the real aimem on PATH | `member/Dockerfile`, `member/aimem-timed` | join in the document's form records no aimem command, and the fault cases' gates need the wrapper |
| sim-indep joins with the document's pinned alternative (`spki_sha256`) | `member_lines` in `scripts/pilot-sim.sh` | one scenario runs the alternative the document marks |
| the below-minimum run's first join is the simulation's own | `member/member.sh` | its start, aicrew v0.11.0, predates the document's form (no preflight); it runs no member line of the document |
| aicrew-agent check runs with `--json`, and once more as written to compare the two | `mcheck` and `mcheck_text` in `scripts/pilot-sim.sh` | the runner reads the report; the flag is document text (step 9) |
| step 8's architect machine is sim-architect, its user the image's `sessiond`, and the operator's SSH login the image's `ops` | `e2e/pilotsim/aicrewd/Dockerfile`, `architect_init` in `e2e/pilotsim/cases.sh` | sim-architect runs aicrewd's image for its `aicrew`; the login exists only for the carrying ([The escalation case](#the-escalation-case)) |
| step 8 runs with the document's pinned alternative (`spki_sha256`) | `architect_init` in `e2e/pilotsim/cases.sh` | sim-architect has no simulation CA in its system trust |

Step 8's Windows lines run in CI's Windows test job, not in the
simulation, whose containers are Linux (`e2e/docsteps/scenarios.json`
declares them as `go-test-windows`). `TestWindowsArchitectInit` runs the
directory's PowerShell line as the document writes it against a temporary
home, and reads `creds\` with `icacls`: the user, SYSTEM and
Administrators, none inherited, and a protected list.
`TestWindowsArchitectCarry` runs the carrying with Windows' OpenSSH client
against a local OpenSSH server that `scripts/ci-windows-sshd.ps1` sets up
on the runner, standing in for aicrewd's host. It carries a throwaway file
and reads its rights with `icacls`: each of the three inherited from
`creds\`. No copy is left on the server.

The marked lines no scenario runs, each with its reason (also in
`e2e/docsteps/docsteps_test.go`), are still parsed:
- `aicrew-agent service restart` and `service status`: no systemd user
  manager in the members' containers;
- `loginctl enable-linger`: a systemd login setting of a real host;
- `aicrew-agent session leave`: named only in join's
  `skills_conversation` reason, which needs the hub to refuse a
  conversation for a session the home recorded earlier, a hub fault no
  harness injects.

### What the document check covers

`go test ./e2e/docsteps` reads every line of docs/BRING-UP.md that runs
`aicrew`, `aicrew-agent` or `aimem`, wherever the tool's name stands in
it: in a fenced block or an inline span, after `sudo -iu USER`, a
variable's assignment or shell punctuation (a command substitution, a
pipe), a substitution or backquotes inside double quotes included. It
over-approximates rather than parses shell: any word that
is the tool's name counts, so a lookup such as `command -v aicrew` would
ask for a marker or an exemption. Each such line is marked, or repeats a
marked line. An inline span that starts with the tool's name and has no
flag and no placeholder (`aicrew team setup`) names a command: it needs
no marker, and for `aicrew` and `aicrew-agent` its whole verb sequence
must be one the tool's usage names, with a word after it only where the
usage has a placeholder. A marked line's verbs must complete its usage
line's verb sequence.

Other programs' lines are outside the check, and no scenario has to run
them. `claude --version` is marked anyway and run by every member
(`client-version`), and `loginctl enable-linger` is marked and exempted
(above). The others are:
- the host checks of "What a member's host needs": `uname -sm`,
  `useradd -m`, `command -v curl git jq python3`, `go version`,
  `git --version`, `npm --version`, `systemctl --user status`,
  `loginctl show-user`, `df -h ~`, `free -m`, `go test ./...`;
- the installers and the client's set-up: the `boot.sh` one-liner,
  `npm install -g @anthropic-ai/claude-code@…`, `npm config set prefix`;
- the hub admin's credential file, made with `sed` and removed with
  `rm -f` around the grant;
- `sudo -iu sessiond` and `su - USER`, the shells the commands run in;
- `claude auth status` and `claude mcp list`, which the page names to
  explain what the preflight and the client report.

## The smoke check

- Each member's serve logs that its turn loop runs: the model probe passed,
  and the member is in session.
- `aicrew-agent check --json` exits 0 in each home, and
  `e2e/pilotsim/smoke.py` reads its report. It requires:
  - aimem supported;
  - the client supported, with its aimem MCP server connected and no
    required skill missing;
  - the turn model available;
  - the last contact with aicrewd one of a member in session;
  - a verified forge credential;
  - ai-skills supported at the tested release, as the record its
    installer writes (`.ai-skills.json`) names it, and installed where the
    client reads it.

  The reports are kept as `DIR/check-<role>.json`. In the upgrade
  scenario this check runs on the previous release, whose `check` knows
  only its own tested set, so there aimem and ai-skills may also be
  `newer` (`smoke.py check … previous`); everything else is required as
  above, and the check after the upgrade requires `supported`. Each check
  prints its mode on its line in the log.
- `aicrew status` lists the three members, each holding a session
  (`DIR/status.json`).
- `verify_delivery.py --help` runs from the coordinator's skill directory.

## The stub reviewer and the stub CI

Both are `simstub`, in `sim-hands` (`simstub hands`) and `sim-ci`
(`simstub ci`). Each reads only its own Gitea token and the scenario file,
`/sim/scenario/scenario.json`, which they share. A stub reads the file
again on every poll, so the runner changes a verdict or a CI state by
replacing it:

```json
{
  "repos": ["operator/pilot", "operator/fixture"],
  "poll_seconds": 1,
  "hands": {"verdict": "READY_FOR_HUMAN_MERGE", "first_verdict": "", "review_seconds": 0},
  "ci": {"state": "success", "context": "sim-ci"}
}
```

Every field but `repos` has the default shown. `hands.verdict` may be
`RETURN_TO_IMPLEMENTATION`. `hands.first_verdict`, when set, is the verdict
of a pull request's first review, one with no `[hands-bot review]` comment
yet; later reviews take `hands.verdict`. `ci.state` may be any Gitea commit
state.

The runner also writes a `generation`, one higher each time. A stub writes
the generation it loads to `/sim/scenario/<mode>.ack` before the poll that
uses it, and the runner waits for both acks before its next step. A stub
polls one at a time, so by then no poll that read the old scenario is
still running. Without that wait, a CI poll that started before the change
could still post the old state on a head the runner creates after it.

`sim-hands` follows the external-review label protocol:
1. On an open pull request labelled `review-this`, it puts
   `hands-reviewing` on, then takes `review-this` off, so the pull request
   always carries one of the protocol's labels.
2. After `review_seconds` it reads the head again.
   - If the head moved, it posts nothing and takes `hands-reviewing` off,
     so the pull request can be requested again.
   - Otherwise it posts one comment headed
     `[hands-bot review] reviewed at head <full SHA>`, in the oh-code-review
     layout, with a `VERDICT` line followed by the verdict. Then it puts
     `hands-reviewed` on and takes `hands-reviewing` off.

`sim-ci` posts one commit status under its context on every branch head
that has none: the pull requests' heads and, after a merge, the merge
commit.

## The stubs' fixtures

After the smoke check, the script opens pull requests on `fixture` as the
operator and checks them:
1. **Confirmed.** Both stubs serve the pull request, the coordinator's
   account posts a local review headed `[oh-code-review (high) review]`,
   and `operator` merges it. verify-delivery runs unchanged from the
   coordinator's skill directory, with `--api-base` and
   `--review-author local=sim-coordinator --review-author external=sim-hands`.
   It must return `confirmed` with the evidence kinds `reviewed_head`,
   `human_merge` and `post_merge_ci`.
2. **A failed CI.** The scenario sets `ci.state` to `failure`, and the same
   steps must give `not_confirmed`, with `post_merge_ci` failed.
3. **A moved head.** With `review_seconds` at 15, a commit is pushed while
   `hands-reviewing` is on. Neither head gets a review, and the labels come
   off. A new `review-this` is then served at the new head, with one review.

The verify-delivery results are kept as `DIR/verify-<number>.json`.

## The cycle

After the fixtures, the script runs the cycle twice on the same stack: each
time one task from the board to DONE, with no typed input. Each turn of a
member is the client's turn mode (`e2e/pilotsim/cmd/aicrew-simclient/turn.go`).
It reads the role and the attempt from the brief on standard input, and the
messages from `aicrew-agent inbox --json`. It acts only through the
product's surfaces: aicrew-agent's steps and its `clone` and `forge pr`
commands, git in the worktree, and the home's aimem MCP server. It acks
the messages it read, records
what it did in `docs/HANDOFF.md`, and ends with one stream-json `result`
line, an error result when its script fails. It never sleeps: a turn with
nothing to do ends, and the launcher's next message starts the next one.

- **The coordinator**:
  - reads each task a board change or a READY list names. It skips a task
    with an open attempt (`aicrew-agent attempts`). It triages a BACKLOG or
    READY task to READY, with its next action and a comment, through
    `triage_task` and `add_task_comment`. Then it offers the task to the
    first worker that `aicrew-agent members` shows with the project's
    repository verified at write access, with
    `aicrew-agent step offer --repository URL --process`. The URL comes
    from `project_repository`; `--process` fills the process pin and its
    instruction digest from the hub's selection.
  - on a submit announcement, records the result and its number in its
    handoff, posts the local review at the pull request's full head SHA
    (`forge pr review --repository URL --head SHA`, which writes the header
    `[oh-code-review (high) review] reviewed at head SHA`), and
    accepts the result with the `review` step. No member surface names a
    result's number yet (task `01a188f9-4d9a`), so the coordinator counts
    the attempt's submit announcements: the nth is result n.
  - runs no delivery check: after the merge the coordinator's launcher,
    the real `aicrew-agent serve`, runs the installed verify-delivery
    script against sim-gitea and takes `confirm-delivery` with its evidence
    (CREW-CONTRACT.md, "A coordinator's delivery check"). The coordinator
    joins with `--reviewer sim-gitea:3000=sim-hands`, as BRING-UP.md's
    step names it. A turn notes an accepted attempt as the launcher's, and
    on aicrewd's message that the attempt was finalized posts the mirrors
    that waited for the worker's hold on the task.
  - answers a worker's blocked report with the `answer` step.
- **The worker**, on aicrewd's message that the delivery of its accepted
  result was confirmed, finalizes it (`finalize`) with that message's
  result; without the message it waits.
- **Both follow their home's guidance on the delivery**, as a person's
  client reads it: the confirm-delivery step in the home's `docs/ROLES.md`.
  The two items above hold where it gives the check to the launcher. A
  home of an earlier release (the upgrade scenario's first cycle) gives it
  to the coordinator's turn: there the stand-in coordinator runs the
  installed verify-delivery script with the home's forge credential,
  takes `confirm-delivery` with its evidence and `finalize` in the same
  turn, and the stand-in worker leaves the accepted attempt to it. Before
  each run of the script it appends `verify-delivery run for <pull
  request URL>.` to its handoff and syncs the file, so a run is on record
  whatever it answers, and also when the turn ends before a verdict. After
  the upgrade the scenario reads the coordinator's handoff, failing when
  it cannot, and fails on that line for the second cycle's pull request. A
  `docs/ROLES.md` with neither wording fails the turn and says so, and the
  stand-in's unit test reads both wordings from where the product keeps
  them (this tree's managed text, and a copy of v0.11.3's in
  `e2e/pilotsim/cmd/aicrew-simclient/testdata`).
- **The worker** accepts an offer with the instruction digest the offer
  carries. In each turn of its running attempt it first reads the turn's
  settings (the file the launcher passes with `--settings`) and fails the
  turn when their allow and deny rules would not admit `go test ./...`:
  "the turn's settings deny `go test ./...`: no toolchain is selected for
  the project (`aicrew team toolchain`, docs/BRING-UP.md)". It makes the
  worktree with `aicrew-agent clone` and, in that turn only, runs
  `go version` there in the turn's environment, which fails the turn when
  it does not run (the member image has Go from the distribution's
  package). This proves the selection, the settings it gives the worker's
  turn and the tool's presence on the worker's host; the simulation still
  runs no project tests. A run without the selection fails while it waits
  for the worker's pull request; the runner's failure output ends with
  each member's last turn errors, read from its `logs/turns.jsonl`, where
  that message stands. Then it commits one file, pushes with the home's own
  credential, opens the pull request with `aicrew-agent forge pr open`, and
  adds `review-this`. The worker posts its pull request's text and its
  reviews as the guidance has a worker do: from files it writes in its
  worktree and never adds (`pr-body.md`, `comment.md`, `review.md`), with
  `--body-file FILE`. On a home whose `docs/ROLES.md` does not name
  `forge pr review` (an earlier release, whose wait counts such a file as
  uncommitted work), it opens the pull request on standard input, as it
  did then. When the forge does not answer the open in the command's 20
  seconds, as on a loaded host, the same turn notes the measured time in
  its handoff and runs the same command once more, as the worker's guidance
  says. That answers with the pull request the forge made all the same, or
  opens one. A second failure fails the turn, and with it the run. Later
  turns read the pull request with `forge pr show` and wait while
  `review-this` or `hands-reviewing` is on.
  A `RETURN_TO_IMPLEMENTATION` from sim-hands at the head, or failed
  checks once the review is done, gets a new commit, the stale
  `hands-reviewed` taken off and a new `review-this`. Once sim-hands's
  review at the head is READY and the checks passed, the worker follows
  its guidance. Where `aicrew-agent check` lists `gates-green` in its
  effective set, it posts its own review at the head and does not submit:
  the launcher's `gates-green` marks the pull request ready and submits
  the attempt, and its record of that submit is in the home's
  `logs/automations.jsonl`, which the snapshots copy. The review is posted
  as the first team's worker did on pull request #279: first through
  `forge pr comment` with a header of its own
  (`[worker review] reviewed at head SHA`), which the command must refuse
  while naming `forge pr review`, then through `forge pr review` in the
  worktree, which writes the header the gates read at the worktree's
  commit. Where `gates-green` is not in the set, and in case F1, whose
  faults are on the worker's own submit, the worker submits through
  `work` (intent `submit`) first and posts its review after, so that the
  automation finds the attempt submitted and does nothing. On a home whose
  `docs/ROLES.md` does not name `forge pr review`, the upgrade scenario's
  first cycle on the previous release, the worker submits itself, posts
  no review of its own, and the coordinator posts its review through
  `forge pr comment`, as before. In the `rework` phase it resumes
  through `work` first, and in the `blocked` phase it waits for the
  coordinator's answer and then resumes the same way.

The cycle's checks take who submits from the run's facts, never from the
worker's notes. Each snapshot holds the worker's `aicrew-agent check
--json` report and its `docs/ROLES.md`, and the checks read those of the
attempt's own time: the cycle's `submit` snapshot where the cycle took
one, so a re-check of the first cycle after the upgrade reads the
previous release's, else the snapshot's own. The launcher submits where
the home's release has the guidance that leaves it the submit (its
`docs/ROLES.md` names `forge pr review`, as the stand-in reads it; v0.11.4
and later) and the report lists `gates-green`, not disabled, but in case
F1, where the worker submits itself on every release. No build commit or
version is compared, so the rule holds as releases are published: a home
of v0.11.3 or earlier submits itself, and one of v0.11.5, the next
release or this tree leaves it to the launcher. A snapshot with no
readable report or no `docs/ROLES.md` fails the check ("who submits is
not known"). `python3 e2e/pilotsim/cycle_test.py` tests the rule. The
checks read only the notes of the attempt's own pull request.

The script gives the members no input of its own. `--process` needs an
aimem with `aimem process pin` that reads under the team session, 0.10.18
or later.

The scenario makes sim-hands return each pull request's first review and
take 50 seconds over every review, more than three of the launcher's turn
gaps: a worker waiting on its gates gets no continuation turn and is never
stalled or blocked (docs/DESIGN-CONTROL-PLANE.md, 1.8). A turn that finds
its pull request waiting on the external review or on the launcher's
submit notes it. The note on the external review gets the mark "(a
continuation turn)" when the turn loop started the turn as a
continuation, but only where the launcher's wait applies by a narrower
condition than the launcher's own:
- no check failed and no external review is at the head;
- the worktree's HEAD is the pull request's head and no tracked file is
  changed;
- the last note on the pull request is not a push made while the review
  ran (P2), which no `forge pr` command reported to the launcher, nor a
  `forge pr` command whose report says the launcher was not told (its
  `watch` says "not watched"): the stand-in notes that with the
  command.

Elsewhere the launcher is right to give the turn. The note on the
launcher's submit is never marked: that wait is bounded, and past the
bound a continuation is right. From the `pull` step on, the cycle's
checks fail on a mark where the worker's report of the attempt's own
time names this run's build. That is the wait with the body files in
the worktree (task 01a20b66-0f78). The wait on the launcher's submit
with the files shows in the cycle's outcome instead: the attempt is
never stalled and the launcher submits. A home of an earlier release
counts those files as uncommitted work and does not wait, and its marks
are not checked.

The operator files the task READY through the hub's API: a coordinator is
woken by a change to READY, not by a new BACKLOG task. The script holds
each step's state with `aicrew member pause`, waits until the paused
member's turn has ended (`state/turns.json` names no running turn, and
`logs/turns.jsonl` gains none over two seconds), takes a read-only
snapshot, checks it, and resumes the member. The steps:

| Step | Held | What it shows |
| --- | --- | --- |
| offer | worker | the attempt offered, the reservation held for the coordinator |
| accept | worker | the attempt running, the reservation transferred to the worker |
| pull | worker | the watched pull request; the coordinator is held from here |
| rework | worker | sim-hands returned an older head, and the worker pushed a new one |
| submit | worker, coordinator | one result; the task in REVIEW with the pull request among its candidate refs |
| review | coordinator | the local review READY at the head, the result accepted |
| merge | coordinator | merged by `operator`, sim-ci's success on the merge commit |
| done | none | the attempt closed and finalized, the task DONE, the reservation ended |

The done step waits for more than the finalize. The finalize's lifecycle
message wakes the coordinator again, seconds after the finalizing turn has
ended, so the runner waits until the members have acked every message
about the task and their turns have ended, each wait bounded at 120
seconds.

A member that is not held at a step may be inside a turn that read a
message and acks it before the turn ends: the coordinator at offer,
accept and pull, and the worker at review and merge. So the store copy of each
snapshot that `cycle.py check` reads (every step, and the upgrade
scenario's snapshots it reads again) is retaken once a second until no
message to the coordinator or the worker about the attempt or the task is
delivered and not acked (`cycle.py quiet`). The last copy starts within 60
seconds of the wait's start, and its own retries of a copy that changed as
it was read may take a few seconds more. The check reads that same copy
with the same predicate, so a message delivered after it cannot fail the
check, and one still not acked in the last copy fails it as before. A case's own snapshots are taken without the wait: cases P1
and U1 expect such a message.

The merge is the runner's, as the Gitea `operator` person account.
`e2e/pilotsim/cycle.py` checks each snapshot against its step's row:
- aicrewd's store (a copy): the attempt's state and phase, its steps (all
  committed, no `release`), receipts, results, the accepted, delivered and
  finalized result, the watched pull request, the messages about the task,
  each acked once a turn read it, the members' turn reports, no member
  hold, no escalation on the task (case E1's one, answered by the
  architect, excepted) and none open, and an audit in which the operator's
  calls are the script's own and the members' are member operations;
- aimem: the task's state, the triage comment, a history that never went
  through BLOCKED or CANCELLED, and the reservation's holder;
- the forge: sim-hands's RETURN of the older head and its READY at the
  head, the coordinator's READY at the head, the merge and its CI;
- both homes: every turn in `logs/turns.jsonl` finished, none running and
  no hold in `state/turns.json`, `logs/guard.jsonl` empty, and the
  handoffs recording the pull request, the rework, the submit, the
  acceptance and the finalize;
- the coordinator's turn records of this tree's build: from the first that
  has `changed_nothing` on, each has it, and each message a turn read
  among its `causes` has a row of DESIGN-COORDINATOR-TURNS.md, section 2.1
  (an earlier release's records, in the upgrade scenario, come first).

The last check is the delivery record. The script runs verify-delivery
itself, as the coordinator ran it, and its `confirmed` evidence
(`reviewed_head`, `human_merge`, `post_merge_ci`) must be the attempt's
delivery and terminal evidence and among the task's evidence refs.

The launcher's delivery check runs here against sim-gitea only. The unit
tests in `internal/agent/delivery_test.go` run the launcher against a
stand-in script that prints a preset verdict, so they verify the
launcher's side and none of the check's own rules: the argument list and
environment for GitHub, Gitea and GitLab; each verdict and fault; the
retries of the confirm step; and the day's bound on pending reads. Not
covered by either: the check's own reading of GitHub (its trust by author
association) and of GitLab, which the verify-delivery skill's tests own;
the interpreter on Windows (`python`) and a host without one; and a check
that answers not confirmed on a real forge, with the escalation that
follows.

The snapshots stay in `DIR/cycle-<n>/<step>/`.

## The queue scenario

`scripts/pilot-sim.sh -queue` asks what the team does between one task's
delivery and the next task's offer (task `01a23faf-49a1`, the first of the
feature "The team works a queue"). After the stack, the smoke check and the
fixtures it runs `e2e/pilotsim/queue.sh` in place of the cycles and the
cases, in two parts, with no member paused:

- **queue-two.** The operator files two READY tasks at once. The task the
  coordinator offers first is T1, the other T2. The runner does what it
  does in a cycle and nothing else: it merges each pull request as the
  operator once the coordinator accepted its result. After T1's delivery
  it watches for T2's offer, and judges it by the store's own times: T2 is
  `offered` when its first attempt was created within
  `AICREW_SIM_QUEUE_OFFER_SECONDS` (600 by default), the part's named
  bound, of T1's confirmed delivery, `offered late` after it, else `not
  offered`. A T2 with an attempt is carried the same way.
- **queue-late.** The board is empty after the last delivery: a T2 the
  team never took is cancelled by the operator first, and the record says
  so. The runner waits `AICREW_SIM_QUEUE_LATE_SECONDS` (300), counting the
  turns each member runs meanwhile, then files one task READY, judges its
  offer the same way from the task's creation on the board, and carries
  it. The creation time is the hub's own, from the task's ID (aimem's IDs
  are UUIDv7, whose first 48 bits are the milliseconds of their making),
  so the filing request's own latency does not count against the bound.

As scenarios, `queue-two` is bounded to 60 minutes and the offer's 10, and
`queue-late` to 30 minutes, the wait's 5 and the offer's 10.

A store read that fails is never taken for an offer, and times are
compared in whole nanoseconds. Each part writes its record before any
verdict of its own: a part that stops on the way (a filing or a merge the
hub or the forge refused, no offer of either task, an offer never
accepted, a delivery that never comes) is recorded with the step it
stopped at, which `record.md` names on its second line, and then the part
fails. Each part reads its records
only at its end: aicrewd's store, each home's
turn records, handoff, automation records, `docs/ROLES.md` and
`logs/sim-inputs.jsonl`, and each task with its history and comments from
the hub. `e2e/pilotsim/queuerecord.py` writes `DIR/queue-two/record.md` and
`DIR/queue-late/record.md` from them: the timeline from the first
delivery's confirmation to the next task's first worker turn (each message
aicrewd wrote, with when it was delivered and acked, each settled step,
each member's turn with its trigger and causes, and the runner's own
actions), the count of each member's turns in that window, and, for the
coordinator's first turn after the delivery, whether the next task's ID
was in its prompt, its inbox or its `docs/ROLES.md`, with the prompt and
the inbox quoted.

The stand-ins' turns run no model: a turn in the record is a turn a model
would have spent. For this scenario the stand-in coordinator keeps no
memory of its own. aicrewd refuses an offer to a busy worker with
`agent_busy`; the stand-in notes the refusal and acks the message that
named the task, so a later offer comes only from what the product gives a
later turn. Every turn of a stand-in that reads its inbox appends its
prompt and that inbox to the home's `logs/sim-inputs.jsonl`; the worker
of case P4, which stalls without reading it, appends nothing.

A failed command in `queue.sh` is seen as in the runner's other scripts
(see "Failed commands").

The parts record what the team did and do not fail the run on a missing
offer; the run fails when the stack does or a task stops on the way. With `AICREW_SIM_QUEUE_STRICT=1` a part
whose next task is not `offered` (within the bound) fails, which makes the
scenario a test of two tasks in a row, and queue-late also fails unless
the empty wait was quiet: every member the runner starts reads `idle` with
the same turn count before and after the wait. A turn that ended there
changes the count, one still running reads `running` (also when it spans
both marks), and a mark that cannot be read is not a quiet wait. Each fails
after its record is written. CI runs the scenario this way in the job
`pilot-sim-queue` ("In CI", above).

## The upgrade scenario

`scripts/pilot-sim.sh -upgrade` answers the question a release has to
answer before it is tagged: does it upgrade from the last one? It runs the
setup, the smoke check and the fixtures as above, but on the previous
release; then one cycle, the upgrade, a second cycle, and a last read of
the first cycle.

**The previous release** is the newest `vX.Y.Z` tag merged into HEAD that
does not sit on HEAD itself and was published (`simupgrade previous`,
`e2e/pilotsim/cmd/simupgrade`). On a release's own commit, which is main
right after the release, that is the release before it. Nothing has to be
moved after a release. A tag is published when its release's `SHA256SUMS`
downloads, anonymously, from the URL the run fetches it from next. A tag
whose release run failed answers 404: it is passed over, and the run's log
names it ("passed over vX.Y.Z: no published release"). Any other answer
fails the run, naming the tag, so an unreachable forge never changes the
release the run starts from. `PILOTSIM_PREVIOUS=vX.Y.Z` overrides it for a run
by hand. Without such a tag (a shallow clone, for one), or when one of
that release's assets cannot be downloaded, the run fails and names the
tag; it never skips.

**The previous release is not built.** The runner downloads its release
assets, as its installers would (`SHA256SUMS`, `install-aicrewd.sh`,
`boot.sh` and the three Linux binaries), and lays them out as an aiforge
export (`MANIFEST`, `aicrew/<tag>/`). Beside it the export holds the tested
aimem release (`aimem/<tag>/`: `SHA256SUMS`, `boot.sh`, `install.sh`,
`aimem-opencode.ts` and the Linux binary), as a real export holds all its
products. sim-aicrewd and each member install from it with `AICREW_BASE`,
by that release's own installers, which check every file against its
`SHA256SUMS`, and each member joins with `AICREW_BASE` too, the documented
join in a closed network: the home records the export as `export_base`,
and its check's instructions name the export. The settings are I1's. The
coordinator joins with `--reviewer` where that release's join takes it,
as the usage its own `aicrew-agent join` prints shows (v0.11.4 on), and without it
on an earlier one; the upgrade's rerun of join gives it in either case.

**The upgrade** (scenario `upgrade`) uses this tree's installers, with the
command line of the first install (`AICREW_NO_SERVICE=1`,
`AICREW_PREBUILT_DIR`), run again over the installed release. That is the
documented upgrade: run the newer release's installer again.
`AICREW_PREBUILT_DIR` holds this tree's build, which stands for a release
that does not exist yet. Every member is paused first, and its turn has
ended:
1. Before the upgrade, the runner reads the first cycle (snapshot
   `cycle-1/upgrade-before`) and checks that sim-aicrewd and every member
   run the previous release's binaries, by their digests.
2. aicrewd is stopped, this tree's files are copied into its container,
   and it is started. At the start `aicrewd.sh` runs the installer, while
   aicrewd is stopped as the installer's install-only upgrade asks, and
   then starts aicrewd. The installer keeps a backup of the store and of
   the configuration and the old binaries as `.prev`; the runner checks
   that they are there and that aicrewd runs this tree's build. The members
   still run the previous release. The independent member's container is then
   restarted: its old launcher leaves and enters the new aicrewd, and the
   team's state must show another session of it that is not `unconfirmed`
   (CREW-CONTRACT.md, "A session is confirmed by its token").
3. For each member, this tree's files are copied into its running
   container, `boot.sh` runs as the member, and the container restarts.
   The runner checks the new `aicrew-agent`'s digest, waits for serve's
   model probe after the restart, and runs `aicrew-agent check`, the
   release notes' step after an upgrade, through the smoke check's
   checks. Before the restart, `join` runs again as BRING-UP.md's
   "Upgrading a member" writes it. What its report must say is derived
   from the home's files before and after it (`e2e/pilotsim/rerun.py`,
   tested by `rerun_test.py`), not from which release the home had:
   - each row, the managed files' `changes` and the client wiring's
     `check.wiring`, carries an action join reports there, and the file
     shows it: `create` for a file that was not there (or an entry added
     to its file), `update` for one that changed, the file as it was for
     `unchanged`, `kept` and `collision`;
   - every file that changed, other than agent.json and aimem/, is
     written by one of those rows;
   - `restart_required` exactly when a managed file was replaced or the
     wiring was created or updated (a created file alone needs no
     restart); else `ready`, or `entry_unknown` while the launcher that
     still runs is of a release that records no contact with aicrewd;
   - a conflict fails.

   rerun.py names, beside each rule, the product's file and function the
   rule comes from.

   A run from a release whose managed files equal this tree's proves no
   update. The update path is proven on every pull request by the
   below-minimum run, which starts from v0.11.0, whose guidance is older,
   and by a run from any release with older guidance. It is also proven by
   `TestJoinAddsRoleGuidance` (internal/agent), which reruns join over an
   older home.
4. After the upgrade the runner reads the first cycle again
   (`cycle-1/upgrade-after`), and resumes the members.

**The binding's move.** The previous release was bound by the
per-operation files, which have no `task.read`, so after the upgrade the
hub's binding moves to one peer credential, as DEVELOPMENT.md ("Moving a
hub to one peer credential") and MERGE-RULE.md tell the operator. The
gate check reads the board's gates only for a pull request open at its
head, so the move runs in the second cycle, after the coordinator's
accept and before the operator's merge, with the coordinator held:
1. The operator sets the project's forge identity, a token of the Gitea
   account `operator` (`aicrew forge-identity set --forge gitea --kind
   token`): the gate check reads the board's gates only after G1 and G3.
   On Gitea the merge job leaves every pull request for a person all the
   same (`forge_kind`).
2. Before the move, aicrewd's log has the warning `no task.read
   credential`, and `aicrew gate --json` for the cycle's attempt
   (`DIR/upgrade-gate-before.json`) reads G7, G8 and G10, with G10's
   sentence that the binding has no task.read credential. G8 depends on
   the hub entry the previous release's `aicrew hub add` wrote
   (`DIR/upgrade-aicrewd-before.json`). A start before v0.12.0 knew no
   review.read file, so its entry names none and G8 says
   `no_review_read_credential`. From v0.12.0 the entry names the
   per-operation review.read file, and G8 is the answer of a read in the
   scenario's state (the attempt is held, its authors are mapped and no
   review is counted): no holder of the reviewer or architect role in
   the team is outside the authors, so a person merges. Any other G8
   fails the step.
3. The hub's administrator runs `aimem identity peer provision` again
   with the same service, endpoint, trust and directory. It writes
   `aimem-peer.token` beside the per-operation files and names them
   (`DIR/upgrade-provision.txt`). The new file goes to aicrewd's host,
   into the directory the hub was bound from.
4. `aicrew hub add` with the entry's flags and that directory says that
   the per-operation files are not used (`DIR/upgrade-hub-add.txt`), and
   aicrewd is restarted.
5. After the restart aicrewd's log has no `no task.read credential`
   warning, and `aicrew gate --json` (`DIR/upgrade-gate-after.json`)
   reads G7, G8 and G10 with neither sentence on any gate.

`bringup.py gatebinding` holds the two answers; its tests read both
sentences from the product's source, so a rewording there fails them.

**The first cycle reads unchanged.** Both snapshots go through the cycle's
checks of the step done, and `simupgrade same` compares them, failing on
any difference. Its output is `DIR/upgrade-same-*.txt`, and its last line
is an observation in the report. It compares three places:
- **aicrewd's store**: the task's attempts, everything kept per attempt
  (its steps, results, pull request and its facts, handoff, block and
  automation runs; the delivery and terminal evidence are the attempt's
  own columns), the messages about the task or its attempts with their
  recipients, and the whole audit up to the upgrade;
- **aimem**: the hub's reads of the task, its comments, its history and its
  reservation;
- **the homes**: each member's turn log, guard log and handoff.

After the second cycle (scenario `upgrade-kept`) the first cycle is read a
third time (`cycle-1/after-cycle-2`) and compared with the read before the
upgrade. There the homes' logs need only start with what they held, and
the handoffs, which each attempt rewrites, are left out. The tool's tests
change each place alone and require the difference to be found there, so
a comparison that leaves a place out fails them.

**Where the simulation differs from a host.** aicrewd is its container's
own process, so the runner stops and starts the container where an
operator stops and starts the service; with `AICREW_NO_SERVICE=1` boot.sh
does not restart a member's serve, so the runner restarts the member's
container where an installed member's service restarts. The copy of this
tree's files into the containers stands for the download of the new
release. The installers' command lines are the documented ones,
unchanged, and nothing in a store, a home or a unit is edited by hand.
The hub runs the tested aimem from the start, and its `peer provision`
writes only `aimem-peer.token`, which the release the run starts from does
not read. So in the upgrade runs the setup makes the directory a hub
provisioned before aimem 0.24.0 left: `aimem identity peer register`, then
`aimem identity cred issue --operation OP` once for each of the six
operations into the file DEVELOPMENT.md names for it ("Binding a hub"),
and `aimem-hub-id` from `aimem identity peer list`. That stands for an
older hub's provisioning and is no operator step. The hub keeps its copy
of the directory for the move's rerun of provision; the other scenarios
remove it once it is carried to aicrewd's host.

**From aimem below the minimum** (`scripts/pilot-sim.sh -upgrade
-below-minimum`, CI job `pilot-sim-upgrade-below-minimum`). The same
scenario, from a home whose aimem is below this tree's minimum at the
moment aicrew is upgraded, which is what a team meets when a release
raises the minimum and its members' aimem stays behind. The start is a
pinned pair, `simupgrade below-minimum`: aicrew v0.11.0, the last release
whose aimem minimum (0.10.0) was below this tree's (0.11.0), with aimem
0.10.25, the release v0.11.0 was tested with. The members' image is built
with that aimem; the hub keeps the tested one, as a team's hub is upgraded
first. The pair stays a valid start for as long as the minimum only rises,
and is looked at again when the minimum is next raised; a test of the tool
fails if the pinned aimem is ever not below this tree's minimum. The run
differs from the upgrade above in three places:
1. After each member's restart on the new `aicrew-agent`, what serve does
   is recorded (`DIR/upgrade-below-serve-ROLE.txt`: the model probe's
   outcome as serve logged it, available, could not be verified, or not
   available with serve's exit 2, or no probe line within 120 s; and
   whether serve runs, read both from the process list and from serve's
   own log line that its turn loop runs), not required. A serve that
   exited leaves the member's host up, so check and the instruction below
   still run. `aicrew-agent check` must exit
   non-zero, `blocked` with the reason `aimem_below`, aimem `below`, and
   this exact instruction (`smoke.py below`):

   ```text
   aimem 0.11.0 or later is required. Install aimem v0.35.0 (the release this aicrew is tested with) with its verifying installer, from the aiforge export /opt/aicrew-export: `cd "$(mktemp -d)" && AIMEM_BASE='/opt/aicrew-export' AIMEM_VERSION=v0.35.0 bash '/opt/aicrew-export/aimem/v0.35.0/boot.sh'`; then rerun `aicrew-agent check`
   ```

2. After the first cycle reads unchanged (`upgrade-after`), the
   coordinator, still blocked, is resumed and offered a turn by the
   operator's nudge. What follows within two minutes is recorded from its
   turn log, serve's log (`DIR/upgrade-below-turn.txt`) and a snapshot of
   the store and the homes (`cycle-1/upgrade-offered`); then it is held
   again.
3. Each member runs the command between the instruction's backticks, as
   printed and nothing else, and its check must then pass the smoke
   check's strict assertions. A member whose serve is not running then
   (it exited 2 after the restart) has its service started again, as the
   operator starts a stopped service, and must be in session within 300 s.
   The check runs once the member is in session, after the rerun of join.
   The second cycle and the
   comparisons follow as above.

**Observed** in the first green run (2026-11-20, CI run 44709262641, the
job 14 minutes 49 seconds):
- With aimem 0.10.25, the members set up on v0.11.0 against the hub's
  aimem 0.11.5, and the first cycle passed. That cycle is what ran the old
  client against the new hub.
- After the restart on the new `aicrew-agent`, serve ran in each member:
  its model probe ran and found the model available, its process was
  found, and its log
  said its turn loop runs. Check was blocked on `aimem_below` in all
  three, with the exact instruction above.
- Nudged by the operator while check was blocked, the coordinator started
  a turn: its inbox's lifecycle message, finished, one message acked,
  0 steps. With no steps, the turn exercised the old aimem client no
  further than the inbox.
- The command between the instruction's backticks, run as printed in each
  member, brought check to `supported` with aimem 0.11.5, offline from
  the export. The first cycle's records read the same, and the second
  cycle and the kept-records check passed.

The scenario `upgrade` is bounded to 15 minutes, `upgrade-kept` to 5 and
`team-rights` ("The members' hub names") to 10; the others keep their bounds
above. A green run on a 6-vCPU host took 15
minutes: the setup 2.2, a cycle 5 to 6, the upgrade itself half a minute.

This tree's store schema (40) is one newer than the previous release's
(39): the upgrade migrates `member_holds`, which gains the four columns
of an unacknowledged hold (`messages`, `turns`, `summary`,
`stuck_since`), and the scenario proves that migration as well as the
upgrade's mechanics and that the records stay readable. aicrewd's rows are compared on the
columns they had before the upgrade: a migration's author sees each added
column named in a `note:` line of `DIR/upgrade-same-*.txt`, and the run
stays green; a column that is gone or renamed, or a changed value, fails
it.

## The pilot cases

After the two cycles, `e2e/pilotsim/cases.sh` runs the pilot cases of
[DESIGN-PILOT-SIMULATION.md](DESIGN-PILOT-SIMULATION.md), section 6.2, in
the order P2, P5, P4, the operator's own command line E2, the escalation
case E1, the operator cases O1 and O2, the unacknowledged case U1 (all five
below), P1 and, after the fault cases
below, P3. Each is one fault on a cycle of its own, set
through the stubs' scenario or the member's: `/sim/scenario/member.json`
in each member's container, which only the script writes, and only while
the member is paused and its turn has ended. The member's scenario
(`e2e/pilotsim/cmd/aicrew-simclient`) can leave the messages unacked
(`never_ack`), push once while `hands-reviewing` is on
(`push_during_review`), do nothing in a working attempt (`stall`), end
every turn with the provider's 401 or 404 (`result`: `login` or `model`),
report a client cost (`cost_usd`), and, for the coordinator, raise an
escalation on a blocked attempt instead of answering it, then give the
worker the architect's decision once the answer arrives
(`escalate_blocked`). In the cases sim-hands reviews READY
the first time: the plain cycles already run the rework after a
`RETURN_TO_IMPLEMENTATION`.

`e2e/pilotsim/cases.py` checks each case at the points below, on a snapshot
laid out as the cycle's, and each case that reaches DONE ends with the
cycle's checks at the step done, without the plain cycle's external RETURN.

| Case | Fault | Point | What it shows |
| --- | --- | --- | --- |
| P2 | part `P2-open`: `sim-px-forge` holds the forge's answer to the worker's open for 25 seconds, past the 20 the command waits | open | the forge got one open that it answered with 201 and one that it refused with 409; the worker's second `forge pr open` answered with the pull request of the first, in the same turn |
| P2 | the worker pushes while `hands-reviewing` is on; a worker waiting on its gates gets no turn, so the operator's nudge gives it one during the review | submit | two commits; no review of the first head counts; sim-hands's READY at the second head after the renewed request |
| P5 | sim-ci fails the first head | submit | the worker reworked for the failed checks; READY and CI success at the second head, the head aicrewd watches |
| P5 | the worker submits once more after its launcher's submit (scenario `submit_anyway`, given a turn by the operator's nudge) | anyway | the step answered `done`, that the attempt is submitted already with the same result and there is nothing to submit; aicrewd holds one result; the launcher's record holds its own committed submit |
| P5 | sim-ci leaves the merge commit pending | pending | the coordinator's launcher logged its delivery check as pending, and the attempt has no delivery, no finalize and no `confirm-delivery` step; the task stays in REVIEW. Once sim-ci succeeds, the launcher's next read confirms it with no wake, and the cycle ends with its delivery record |
| P4 | the worker stalls after its accept | blocked | the launcher's stall rule blocked the attempt; the coordinator's blocked report; the task BLOCKED in aimem |
| P4 | | answered | the coordinator's `answer` step and its handoff; the worker then resumes and the cycle reaches DONE |
| E2 | the worker stalls after its accept, and the coordinator escalates the block | held | step 2 of "The operator's own command line" below: the request's comment on the task the worker still holds |
| E2 | | answered | the other four steps; the worker then resumes and the cycle reaches DONE |
| E1 | the worker stalls after its accept, and the coordinator escalates the block | blocked | as P4's |
| E1 | | answered | the five steps of "The escalation case" below; the worker then resumes and the cycle reaches DONE |
| P1 | the worker never acks | unacked | the offer delivered to the worker and not acked |
| P3 | the coordinator's turn costs 60 USD; the worker's ends with a 401 | held | the coordinator's `daily_budget` hold and the worker's `needs_login` hold in aicrewd, in `aicrew status` and in both launchers' turn state; the coordinator told of the worker's hold |

A hold's message goes to the team's coordinators other than the held
member, so only the worker's hold can reach a coordinator here. For the
coordinator's own daily-budget hold, "reaches the coordinators" does not
apply in a team with one coordinator: there is no other coordinator to
tell. That hold is checked in aicrewd's record, in `aicrew status` and in
the launcher's backoff. P3 comes
last: both members stay held after it, the coordinator until the next day
and the worker for its backoff.

Four parts of the cases are gaps the board tracks, and the script checks
them expected-to-fail: it waits for what the case asks for, and records in
`DIR/expected-to-fail.txt` that it did not happen. When it does happen, the
gap is closed and the run fails until the case is updated.

| Case | Expected to fail | Task |
| --- | --- | --- |
| P1 | the coordinator's follow-up on the unacked offer within 120 seconds; no bound exists for an unacked message | `01a18ce5-334e` |
| P3 | the login hold ending within 120 seconds once the login is back; the launcher re-checks only after its backoff | `01a18ce5-335f` |
| P3 | an unserved model (404) reported as a hold; the launcher backs off and reports nothing. Not run: a member's backoff leaves one held outcome per run. Its reproducer is the member scenario `{"result":"model"}` | `01a176ba-db7d` |

`AICREW_SIM_SKIP_FAULT=CASE` runs the stack and that case only, without its
fault. The run is green only when the case then fails where its absence
should show: P2, its part P2-open and P1 at their first check, and P5, P4,
E1, U1 and P3 when the first head's CI failure, the block or the hold never
comes. A case that passes without its fault fails the run. The snapshots
stay in `DIR/case-<case>/<point>/`, or `DIR/case-<case>/<subcase>/` for a
subcase such as F1-claim-request: no snapshot is taken twice, so the
report's diff of each step is its own.

### The operator's own command line

E2 is the operator answering an escalation with no session at all
([DESIGN-OPERATOR-SEAT.md](DESIGN-OPERATOR-SEAT.md), section 6;
DEVELOPMENT.md, "The operator's own command line"). It runs before E1, so
sim-aicrewd, where the operator credential is, holds no architect
directory yet, and the case checks that at the answer. The worker stalls
and the coordinator raises an escalation on the blocked attempt, as in E1.
One check for each step, step 2 at the point held and the others at the
point answered:

1. The coordinator raised the escalation on the blocked attempt, naming the
   worker as blocked, with urgency `now`.
2. On the board during the hold: one snapshot holds both the
   coordinator's `[escalation.request ID]` comment among the task's
   comments and the reservation still naming the worker as its holder. The
   runner takes it once `aicrew escalations list --open` lists the
   escalation and the comment is there. aimem takes the comment from the
   coordinator of the team that holds the task from v0.19.0; the
   simulation runs v0.35.0, the `tested` aimem of
   `internal/agent/supported.json`.
3. The operator's login ran the three lines of DEVELOPMENT.md (`list
   --open`, `show`, `answer`) under the operator credential. The record's
   `answered_by` is `operator:aicrew-operator`, the audit has the answer
   under the `operator` caller kind, and no architect caller is in the
   audit between the raise and the answer.
4. The runner pasted the mirror that `answer` printed on standard error,
   as printed, with the token of an ordinary aimem user made for the case
   (`sim-operator`, with a grant on the project), not the hub's admin. The
   comment begins `[escalation.answer ID]` with the full ID, and aimem
   names that user as its actor. In a real team a person pastes it, and
   nothing checks that it was pasted.
5. Each member received the answer's message, took a turn from it and
   acknowledged it, and the attempt left `blocked`.

The cycle then ends as every case's does, with the cycle's checks at the
step done (the one escalation on the task answered by the operator).

### The operator cases

O1 runs [BRING-UP.md](BRING-UP.md)'s "The operator during a cycle" by
its own lines, in sim-aicrewd, where the operator's commands run
(arrangement 1). The worker stalls and the coordinator raises an
escalation on the blocked attempt, as in E1. The operator reads the
team's state (the worker's attempt `blocked`, with its reason), finds the
escalation with `aicrew escalations list --open`, reads it with `show`
and answers it; the list then no longer has it, and the team's state
shows the attempt out of `blocked`. The operator pauses the team, the
state shows the pause and its reason, and resumes it. The cycle then ends
as every case's does: the coordinator's review, the operator's merge and
the delivery record, with the cycle's checks at the step done (the one
escalation on the task answered by the operator). No mirror is posted on
the task: the document asks none of the operator.

O2 is an offer to a paused worker (BRING-UP.md, "Pause and resume"). With
both scripted members held, the runner takes the coordinator's steps
itself ("The direct steps", below): it offers a task of its own to the
worker, which the operator has paused. At the point `offer`, the offer is
committed and waits, and its answer says that the worker is paused and
names the withdraw command with the IDs of this offer. The runner then
runs that command as it was printed. At the point `withdrawn`, the attempt
is closed as withdrawn, the worker holds nothing, aimem holds no task, and
the pause still stands. The operator then resumes the worker, and the
runner offers the same task to it again. At the point `accepted`, that
answer names no pause, and the worker's own turn has accepted the offer.
A new offer to another worker during the pause is a test of the store
(`TestAnOfferTakenBackFromAPausedWorkerGoesToAnother`), since the simulated
team has one worker. Without the pause (`AICREW_SIM_SKIP_FAULT=O2`) the
answer says nothing, and the checks at `offer` must fail.

### The unacknowledged case

U1 is the bound on turns that leave a message unacknowledged (task
01a1fa19; DEVELOPMENT.md, "Turns that leave their messages
unacknowledged"). Every member's home sets `turns.unacked_wait` to 10
seconds. The independent member's scenario never acknowledges, and the
operator's note (`aicrew member nudge`) is its one message. Its turns
wait 10 seconds and then 40, and after the third the team's state shows
its `hold` with kind `unacknowledged`. 50 seconds on, its turn log still
has exactly three turns on the message, each later one no sooner than its
wait after the one before; aicrewd keeps the hold with three turns, and
the coordinator was told once. A second note gives exactly one more turn:
four turns in all, the hold with both messages and four turns, still told
once. The operator then pauses the team by the document's own line, the
hold leaves the team's state, the resume follows, and the member,
acknowledging again, empties its inbox. The case's report carries the
turns and the gaps between them. Without its fault
(`AICREW_SIM_SKIP_FAULT=U1`) the member acknowledges, the hold never
comes, and the run is green at that point.

### The message case

M1 is the check of the messages between the members' hub names and of the
home's local aimem service under them (aicrew task R5b; CREW-CONTRACT.md,
"The home's local aimem service"). In every case and cycle the stand-in
client runs the entries of the home's own `.claude/settings.json` at
`SessionStart`, `UserPromptSubmit`, `Stop` and `SessionEnd`, through `sh`, with
the input Claude Code gives them, and answers a message that asks for a reply
with the home's aimem tool `send` under the turn's session. It records each
entry, each message and each send in the home's `logs/sim-mail.jsonl`. A turn
that ends with a client error of its scenario (P3) runs no entry.

The case waits until `aicrew-agent check` says that the worker's service
answers. The members are different hub users, and the hub lets a name write
first to another user's name only by a right. aicrewd gives these rights by
the team's table (CREW-CONTRACT.md, "Who may write to whom"), and no step of
the case gives one by hand. It reads the table with BRING-UP.md's line until
the default direction, `coordinator -> all`, is applied.

The coordinator's turn then sends a message to the worker's hub name, and
the worker answers. No such message wakes a member, so the operator's notes
(`aicrew member nudge`) give the turns. `e2e/pilotsim/mailcheck.py` passes when the worker's
turn had the whole message at `SessionStart`, the worker's reply was in a
later turn of the coordinator, and every entry exited 0.

The other way is closed until the operator opens it. The worker's own
message to the coordinator is refused with the hub's answer `no name
coordinator.crew is registered`, which is also its answer for a name without
the right. After `aicrew team mail on --from member:worker --to coordinator`
the worker's next message makes the same round trip. After `off` a new
message of the worker is refused again, and so is one more in the
conversation that the worker opened, while its reply in the conversation
that the coordinator opened is sent.

The fault kills the
worker's service with SIGKILL, by the process number its launcher logged.
The launcher must log another service that answers within 60 seconds, `check`
must say again that it answers, and a second message goes the same way.
Without the fault (`AICREW_SIM_SKIP_FAULT=M1`) no other service comes, and the
run is green at that point.

The client reads the messages in an entry's text by the lines aimem writes
above them. When an entry printed something and the client recognised no
message in it, or met a head line or a flag in a form it does not know, it
records an `unread` event with the byte count, the line and all that the
entry printed. The case then fails at once and names that line; the whole
text is in the case's copy of `logs/sim-mail.jsonl`.

The member image's `aimem` is a wrapper (`e2e/pilotsim/member/aimem-timed`).
For `serve` it replaces itself with the real aimem, so that the launcher
starts, stops and kills aimem itself.

### The lost-entry case

L1 is the check that a member is not kept out by a lost answer (aicrew task
01a2b39b; CREW-CONTRACT.md, "A session is confirmed by its token"). The
independent member's container is restarted while the proxy in front of aicrewd
drops every answer to its entries. aicrewd makes the session and the launcher
never hears of it. The team's state must show the member as `unconfirmed`.

- **Part a:** the answers stay lost for 330 seconds from then, longer than the
  challenge's 5 minutes, with aicrewd up. The member must still show
  `unconfirmed` at the end.
- **Part b:** the same start, but aicrewd is stopped as soon as the session is
  there, and started again after 330 seconds.

After each part the link is whole and nobody does anything: the member must be
in another session within 180 seconds, and the state must show it at work. The
case's observation records the time. It takes about 13 minutes, and it runs
before R1, which removes the member.

Without the fault (`AICREW_SIM_SKIP_FAULT=L1`) the member confirms its session
at once, so the state never keeps it `unconfirmed`, and the run is green at
that point.

### The lost-host case

L2 is the check that a member whose host is lost comes back by itself
(CREW-CONTRACT.md, "A session that no launcher renewed"). The independent
member's home loses the record of its session, and its container is killed and
started again. aicrewd still holds the session, so the launcher is refused:
`aicrew-agent check` must say `entry_refused` with the code `session_active`,
and the team's state must show the same session as before. If the launcher is
let in at once instead, no refusal shows, and the run fails at that step after
180 seconds.

The case does not wait 8 hours for the session's token to end. It stops
aicrewd, moves the end of every token of that one session to a second ago in
aicrewd's store, and starts aicrewd again. From there nobody does anything, and
the member must be in another session within 7 minutes, since its launcher
waits at most 5 minutes between two tries. In the store the old session must
then be `ended` (the operator's command would have made it `stopped`), and the
member must have exactly one active session.

Without the fault (`AICREW_SIM_SKIP_FAULT=L2`) the home keeps the record and
the restarted launcher resumes its session. The step that waits for the refusal
then fails, as it must. The run records it as `failed_as_expected` and is green
at that point; a refusal there would fail the run.

### The removal case

R1 is the check of the removal of a member (aicrew task R7; CREW-CONTRACT.md,
"Removing a member and moving an agent"). It runs after every case that needs
the independent member, which it removes with BRING-UP.md's line.

First the operator ends the independent member's session with BRING-UP.md's
line ("A member that stays out"). The command must answer `ended: true` for
the session the team's state showed. The member's service is then restarted,
and the team's state must show the member with another session. Here a launcher
held the session; L1 and L2 are the cases of a session that nobody holds.

Before the removal the hub shows the member's name active, and the
coordinator and the member exchange a message and its reply. The member's
service then stops, in the document's order, and its `aicrew-agent check`
says `not_in_session` with exit 0. After the removal:
- the command says that the hub answered `disabled`, BRING-UP.md's line for
  the hub's administrator shows it, and the team's state lists the member as
  removed;
- once the table of directions shows that the right is withdrawn, a new
  message of the coordinator to the name is refused, and so is one in the
  conversation that the coordinator opened before;
- the command the removal printed for a repeat, run as it stands, exits 0,
  removes nothing, and the name is disabled still;
- the member's check says what it said before the removal, with the same
  time and `no entry recorded since`; the document's rerun of join says
  `entry_refused` with `role_forbidden` and exits 1, and so does check after
  it; neither names a command that starts the member; and once the service
  starts again, check says the refusal its own launcher was given. That
  launcher then stays: in one process it asks aicrewd again after 10, 20 and
  40 seconds, with the one model probe of its start.

Then the operator brings the member back, with BRING-UP.md's line
("Bringing a removed member back"). What the return must keep is made before
the removal: the member's own direction to the coordinator, applied, and a
note that the member has not read. The case waits until the table of
directions shows the direction applied, since L2 has started aicrewd again
less than a minute before and `aicrew team mail on` can answer `applying`. In
between:
- another agent, of another aimem user, joins under the member's label in a
  directory of its own, and the hub refuses it the name (`name_taken`);
- a restore by that label is refused with both agent IDs;
- an invitation of the member is issued, which nobody redeems.

After the restore by the agent's ID nothing is done on the member's host:
- the launcher that was refused enters by itself, the hub shows the name
  active, and the member's check is ready;
- the other agent is removed and its directory deleted, and the open invitation
  is revoked with BRING-UP.md's line;
- the note is acknowledged in a turn, both directions are applied again with
  the rights from before, and a message goes each way and is answered;
- the restore again says `already_member`, the member has no open attempt, and
  one directory on the host is a home of the agent.

Without the fault (`AICREW_SIM_SKIP_FAULT=R1`) nobody is removed, the name
stays active, and the run is green at that point.

### The escalation case

E1 is the check of the architect role's feature
([DESIGN-CONTROL-PLANE.md](DESIGN-CONTROL-PLANE.md), section 7.7): a
running team raises an escalation, the architect is told by the wait and
answers, and the team acts on the answer, under the turns model.

**The architect's directory.** The compose service `sim-architect` is the
architect's machine. It runs aicrewd's image, which holds this tree's
`aicrew`, idle, with no volume: the directory lives in the container and
goes with `down -v`. Its user is the image's `sessiond`; no aicrewd runs
there. At the case's start the runner follows docs/BRING-UP.md step 8 by
the document's own lines, in its order:
1. the directory, `~/aicrew/architect`, with `aicrew architect init` and
   the document's pinned alternative (`spki_sha256`), in sim-architect;
2. the one-machine arrangement in sim-aicrewd, where the operator
   credential lives: a directory there and a credential issued straight
   into it. That credential is the throwaway one the revoke ends (5);
3. the two-machine carrying: the credential issued to
   `~/aicrew/etc/architect-planning.token` as the service user, its rights
   checked (`600 sessiond`), the credential list read; the file handed to
   the operator's login `ops` with `sudo install`; carried with `scp`
   from sim-architect as `ops@sim-aicrewd`, and removed there with
   `ssh`;
4. the checks: the carried file is mode 600; neither copy is left in
   sim-aicrewd (the document's line, and the runner's own test of both
   paths); the document's operator-credential path is absent in
   sim-architect, and the runner finds no `operator.token` anywhere in it;
5. `aicrew architect credential revoke` of the throwaway credential, and
   `aicrew status` from the seat with the carried one.

The image gives sim-aicrewd an SSH server for this, on the compose network
only (no port is published), with the login `ops`, passwordless sudo
and key logins only. sim-architect gets a key made for the run, and trusts
sim-aicrewd's host key, read from it rather than scanned. Both live in the
containers' filesystems, so `down -v` removes them: no volume, anonymous or
named, is added, and a member's image has none of this. The carried
credential's value never passes through the runner's output: it goes from
file to file by `scp`, and the runner only adds it, by a pipe, to the
run's known secrets for the redaction check.

The runner plays the architect session: it runs the session's commands in
the directory with the environment the directory's `.claude/settings.json`
gives a session, `aicrew merges` among them (the document's line, as
`/arch-merges` reads it).

**The run.** As in P4, the worker stalls and the launcher blocks the
attempt. Under the member scenario `escalate_blocked`, the coordinator
raises an escalation on the blocked attempt with `aicrew-agent escalate`,
naming the worker as blocked. The worker's reservation holds the task, and
aimem takes no comment from the coordinator on a held task, so the mirror
on the task waits until the hold ends, and the coordinator's handoff says
so (DESIGN-CONTROL-PLANE.md, section 7.7); it posts the mirror after the
finalize. Until then the request is not on the board, so an architect
without a connection to aicrewd, who reads the `[escalation.request `
comments, would see nothing of it before the delivery. The runner has
started `aicrew escalations wait --interval 15` in the directory before
the raise, and has resumed both members, so that it makes no operator call
between the raise and the answer: it neither pauses, nudges nor takes a
snapshot there. When the wait returns, the runner shows the escalation,
answers it with `aicrew escalations answer`, and mirrors the answer on the
task. The answer's message wakes both members; the coordinator gives the
worker the decision with its `answer` step, and the cycle goes on to DONE.

**The five steps** `cases.py` asserts at the point `answered`:

1. The escalation on the task: raised by the coordinator on the attempt,
   naming the worker as blocked, and the coordinator's handoff naming the
   mirror that waits for the hold (the task's `[escalation.request ID]`
   comment is checked at the step done, with the cycle's checks).
2. The wait exited 0 with that escalation's line, within 30 seconds (two
   intervals) of its `created_at`, and no `aicrew escalations list` or
   `show` ran between the raise and the wait's return.
3. `answered_by` names the credential carried to the directory
   (`architect:<ID>`, label `planning`, not revoked), the one-machine
   credential is revoked, the answer carries the decision, and the task
   has the `[escalation.answer ID]` comment.
4. The answer's message to the coordinator and to the worker, each
   acknowledged, each the trigger of a turn in the member's
   `logs/turns.jsonl`; the coordinator's `attempt.answer`, and the attempt
   no longer blocked.
5. No call of the operator credential in aicrewd's audit between the raise
   and the answer, and the directory's `creds/` holding
   `aicrew.architect` alone. That the members' only inputs are inbox
   messages is not asserted. It follows from headless turns, whose every
   trigger is an inbox message (DESIGN-CONTROL-PLANE.md 1.2, D1). The
   cycle's own check is that every turn finished and the guard logs stayed
   empty.

**What rests on the runner's log.** aicrewd's audit records commands, not
reads. That no list or show ran between the raise and the wait's return
is read from the runner's own log of the architect's commands
(`case-E1/architect.log`, in the snapshot's `facts.json`), not from a
record of aicrewd; the wait's return time is the runner's clock, which
the same host shares with aicrewd.

## The fault cases

After P1, `e2e/pilotsim/faults.sh` runs b4's fault cases on the stack, in
the order F1, F2, F3, F4, F5, F6, F8, F7, before P3. They adapt the b4 harness's
(`e2e/realaimem`) cases to the containers: where b4 runs a proxy in the
test process and kills processes, the simulation arms a rule on a fault
proxy and kills containers.

### The fault proxies

`simproxy` (`e2e/pilotsim/cmd/simproxy`) stands on five of the TLS links
of [DESIGN-PILOT-SIMULATION.md](DESIGN-PILOT-SIMULATION.md), section 6.1:

| Proxy | The link | Its certificate |
| --- | --- | --- |
| `sim-px-aimem` | the members' aimem to the hub | the hub's, issued for `sim-aimem` and `sim-px-aimem`: the members name `sim-px-aimem` as their hub, and their aimem checks the name against the run's CA |
| `sim-px-crew` | the members to aicrewd | aicrewd's, its name among the leaf's; sim-indep pins it by key, the others trust it by `ca_dns` |
| `sim-px-peer` | the hub to aicrewd, its peer endpoint | aicrewd's, which the hub pins by key |
| `sim-px-hub` | aicrewd to the hub, its peer lookups | the hub's, also issued for `sim-px-hub`: aicrewd's hub binding names it, and aicrewd pins the hub by key |
| `sim-px-forge` | the worker to Gitea, from its accept to its pull request in case P2 only: the case writes the proxy's address for `sim-gitea` into the worker's `/etc/hosts` and takes it out again | Gitea's |

Each terminates its clients' TLS with its target's own certificate and
key, opens its own TLS to the target trusting only the run's CA, and
forwards each HTTP/1.1 request unchanged. The runner arms a rule with
`simproxy arm` in the proxy's container, whose control API listens on the
container's loopback only. A rule fires on the next request that matches
its method and path, and is then removed, unless `-persist` keeps it until
`simproxy disarm`. With `-from IP` it fires only on that client's requests:
- `drop_request` closes the connection before forwarding, so the target
  never sees the request;
- `drop_reply` forwards the request, reads the whole answer, then closes
  the connection without a byte of it;
- `delay_reply` holds the answer for a time.

`simproxy fired` says whether a rule fired, and `simproxy log` prints the
request log: method, path, the target's status and what the proxy did,
never a header, query or body. Each snapshot keeps the five logs in
`proxy/`. `sim-px-crew` also keeps the coordination proofs it sees, owner
only, for F7.

### The scripted member's recovery

The scripted member recovers from what the cases fault as a model would,
on its next turn:
- a step aimem did not commit, or one still pending, ends the turn without
  acknowledging its messages, so the next turn reads them again and begins
  the step again;
- a submit aimem left undecided is recorded in the worker's handoff with
  its request key, and the next submit supersedes it;
- a step that failed on its way to aicrewd is finished by
  `aicrew-agent step recover`, which replays it under its recorded key.

The runner pauses a member as soon as its request is dropped, so it does
not begin the step again under the rule. Once aicrewd has settled the
step, the runner disarms the rule, arms the next one and nudges the
member.

### The direct steps

F2-grant, F2-settle, F3-launcher, F4 and F5 take steps themselves, as b4's harness
does, rather than through a member's turn. The runner runs `aicrew-agent
step` in a member's container, with the step's body on its standard input,
and keeps its answer and exit as facts of the case. Both scripted members
are held for these parts, so that no turn of theirs takes a step on the
cases' tasks. Each part files a task of its own, ends it as b4 does (the
offer withdrawn, or the running attempt stopped and released), and the
operator then cancels it on the board. A claim comes from `sim-indep`, the
third member: aicrewd gives it the role `independent`, the coordinator's
offers go to the worker only, and its scripted client takes no step of its
own.

Each member's home runs aimem through `aimem-timed`
(`e2e/pilotsim/member/aimem-timed`), b4's wrapper, which the image
installs as `aimem` ahead of the real one on PATH. It logs each aimem command's leading arguments and
exit, never its input. The runner sets its gates with files in the
member's gate directory: hold a command before or after it runs, or keep
its input, owner only, so that F5 can replay a coordination proof inside
the container. The proof never leaves it.

### The cases

Each part is a skip-the-fault case of its own. `cases.py` checks it at
its point. F1's faults are on the worker's own submit, so its worker runs
with the scenario `submit_itself` and submits before its review, as where
`gates-green` is out of the set: the run's one process cannot take
`gates-green` out for a single case.

| Case | Fault | Point | What it shows |
| --- | --- | --- | --- |
| F1-claim-request | `sim-px-aimem` drops the coordinator's claim before the hub | request | the hub saw no claim; aicrewd closed the attempt, not committed; nothing is held |
| F1-claim-reply | `sim-px-aimem` drops the claim's reply after the hub committed it | reply | the coordinator offered again; its driver read aimem's receipt after the lost reply and settled the claim committed; the coordinator holds the task |
| F1-transfer-request | the same for the worker's transfer | request | the transfer settled not committed; the attempt is still offered, and the coordinator holds the task |
| F1-transfer-reply | | reply | the worker accepted again; the receipt reconciled the transfer; the worker holds the task |
| F1-update-request | the same for the worker's submit | request | the update stays pending, undecided; the task is still READY; the worker's handoff records the request key |
| F1-update-reply | | reply | the worker's next submit superseded the pending one; the receipt reconciled it; the task is in REVIEW |
| F1-finalize-request | the same for the worker's finalize, after the coordinator's launcher confirmed the delivery | request | the finalize settled not committed; the attempt is still accepted, the task in REVIEW |
| F1-finalize-reply | | reply | the worker finalized again; the receipt reconciled the finalize; the task is DONE |
| F2-grant | `sim-px-crew` drops the reply to the coordinator's offer, and the hub's admin ends the project's grant before the recovery | grant | aicrewd refused the replayed begin; `step recover` asked it once what became of the step (`POST /v1/crew/steps/end`), heard that it is pending (so while the offer's proof lives, 15 minutes), and settled it; the offer was never sent, so its one attempt closed as not committed, and a second `step recover` left no step recorded |
| F2-begin | `sim-px-crew` drops the reply to the offer's begin | begin | the coordinator saw the step fail, and `step recover` replayed the begin to the one attempt the lost reply began |
| F2-settle | `sim-px-crew` drops the reply to the settle of `sim-indep`'s claim | settle | the claim saw its settle fail; `step recover` settled it, once: the attempt runs, with one committed claim and no step left recorded |
| F3-launcher | `sim-indep`'s container is killed after aimem committed its claim, before the settle | launcher | aicrewd's reconciler settled the claim within 45 seconds, and the attempt runs; the restarted launcher has no step recorded |
| F3-aicrewd | `sim-px-aimem` holds the hub's answer to the claim for 20 seconds while `sim-aicrewd` is killed and started | restart | aicrewd's container started again, and the claim settled committed after the start |
| F3-hub | `sim-aimem` is killed and started between steps | restart | the hub's container started again, with its hold as it was; the cycle's next steps then reach DONE |
| F4-second | `sim-indep` claims a task the coordinator offered | second | the claim is refused `task_busy` at its begin; the task has one attempt |
| F4-busy | the coordinator offers a second task to the worker, whose first offer is open | busy | the offer is refused `agent_busy` at its begin |
| F4-race | an offer and a claim of one task, begun at once | race | exactly one commits and the other is refused, at its begin or by aimem; one attempt is open, and the task is held |
| F4-lost | (the check itself) | race | the race's check never takes a step lost before its commit for a refusal |
| F5-stale | the coordinator's claim is held before it is sent while the hub's admin edits the task | stale | aimem refused the claim begun at the old revision (exit 3), and the offer begun again at the new revision holds the task; a plain edit of a held task is refused with 409 |
| F5-replay | the proof of a settled offer, replayed under a new key | replay | aimem refuses it |
| F5-resume | `sim-coordinator`'s container is killed under its offer, its claim held before it is sent | resume | the old generation's proof is refused; the new generation may not continue the offer; aicrewd settles it not committed within 45 seconds, and the worker is free again; the recoveries end the record in one of three lawful orders (below), and no step is left recorded |
| F5-delay | `sim-px-peer` delays aicrewd's coordination answer by 3 seconds, past aimem's budget | delay | aimem refused the claim as retryable (exit 4), and the step's retry committed |
| F6-release | the hub's admin recovers the running attempt's hold (`aimem reservation recover release`) | recovered | aicrewd closed the attempt as recovered by `recovery_release`, with the closing fence; the task is READY (the operator then cancels it, so that no turn offers it again) |
| F6-cancel | the same with `recover cancel` | recovered | the same by `recovery_cancel`; the task is CANCELLED |
| F6-unreachable | after the same release, `sim-px-hub` drops aicrewd's reads of the hub's peers, and `sim-aimem` is stopped for 65 seconds, four of aicrewd's ticks | unreachable | nothing closed the attempt while the hub was unreachable; once the hub is back, aicrewd closes it as recovered |
| F8-short | while the worker runs a turn, `sim-px-aimem` drops its launcher's verification of a new session handle until the launcher has logged two failed tries | survived | the launcher verified the same handle on a later try; the turn that ran through the outage finished; the launcher logged no error and kept its session and generation |
| F8-long | the same for `sim-indep`, until its launcher says that the session is no longer held | resumed | the launcher stopped trying when the old handle ended and exited; its next start resumed the same session at a later generation |
| F7-leak | (the check itself) | scan | none of the run's secrets appears in the containers' logs, the run's reports and snapshots, or aicrewd's audit |

F3-aicrewd and F3-hub restart their service with `dc kill`, then `dc start`
(`e2e/pilotsim/restart.sh`). Compose was seen to return 0 from the start
without starting the service, after running the one-shot sim-ca again; the
cause is not known. So the helper reads whether the service's container
was started at all after the kill: whether Docker's start time for it
moved. When it did not, the run's output says that the start was skipped,
and the service is started once more. A container that was started and
then stopped is not started again: that is the product's, and the health
wait judges it. When that second
start does not start it either, the run fails, naming the skipped start
rather than the service's health. On a skipped start, the project's own
container events from the kill on are kept in
`DIR/restart-SERVICE-N.events`. What F3 proves is still judged by the
service's health after the start. `bash e2e/pilotsim/restart_test.sh`
tests the helper with stand-ins, and CI runs it.

F2-grant comes before F2's own task is filed, because a grant that ends
blocks every open attempt of the project. The proxies log no bodies, so its
check reads aicrewd's answer from what the launcher did next: it settles
only after `pending`. The first recovery answers `pending` while the
offer's proof lives: 15 minutes (`ProofLifetime` in
`internal/store/coordination.go`), against about 2 seconds from the lost
reply to the recovery in a run on 2026-12-30. At the end the hub's admin
grants the project again by the document's line, and `aicrew team setup`
must say that every project is granted; F2's other parts then offer and
claim under that grant.

In F5-resume, aicrewd settles the offer 10 seconds after the old generation
ended (`NoneFinalAfter` in `internal/store/steps.go`), whatever the
resumed launcher does meanwhile. So the first `step recover` that the
runner asks for meets the offer in one of three lawful orders:

- early, before that settle: exit 4, `pending`, for this attempt, with the
  outcome reported as unknown and not settled; the next recovery, after the
  settle, exits 3, `refused`, `not_committed`;
- late, after it: exit 3, `refused`, `not_committed` at once; the next
  recovery finds no step;
- at start: the recovery that the launcher runs at its own start came after
  the settle and ended the record, so both of the runner's find no step.

In each order the resumed launcher must have logged once that the task's
recorded step ended, with the outcome `not_committed`, and no step may be
left recorded. Any other answer fails. No order is chosen by time: the
check takes the one that the answers show, and the run's report names it.
The runs up to 2026-12-30 showed only the early order; the late one and the
one at start were tried on made-up answers.

F1, F2 and F3 end with the cycle's checks at the step done. For F1 these
accept the attempt its lost claim closed and the steps its lost requests
left not committed. F6 files a task for each verb and keeps its snapshots
in `DIR/case-F6/<verb>/`. F7 knows these secrets, at least 18 in all:
- the secrets the runner moved into the containers;
- the hub's admin token;
- aicrewd's operator token, and every peer credential the hub provisioned
  for aicrewd;
- the coordination proofs;
- the members' aimem session handles.

The runner keeps them in `DIR/.known`, owner only, and removes them when
the run ends. Without its fault, F7 plants every known secret in a
scanned log, and the scan must find each one there.

F8 runs its two parts at once, since a launcher refreshes only about every
10 minutes and the case waits for it. No clock places the fault: its rules
are armed before the refresh, each for one member's address, and each ends
when that member's launcher logs the event it waits for. A host must end
the short one within the 60 seconds that the old handle lives. When it
does not, the launcher ends the session and the check at `survived` fails,
naming that line. The worker's turn waits because its scenario names a file
(`wait_for`) that the runner writes after the outage.

Without its fault, a request case fails where the lost request's effect
never comes; a reply case and F2-begin fail their checks, for want of the
dropped reply and the recovery; F3's parts fail for want of a restart, and
F6's when the attempt is never closed. Without their faults:
- F2-grant's offer commits, so `step recover` has no step to finish: the
  grant ends and comes back all the same, and the run fails if aicrewd was
  asked for the end of a step;
- F2-settle's claim sees no failed settle;
- F3-launcher's claim is settled by its launcher, not by the reconciler;
- F4-second and F4-race file a second task, so the claim or the race meets
  no open attempt and nothing is refused;
- F4-busy's first offer is withdrawn, so the worker is free;
- F4-lost makes the race's loser answer as a step lost before its commit,
  and the race's check must fail on it;
- F5-stale's claim is never held, so the task is not edited under it;
- F5-replay and F5-resume replay a live proof under its own step's key,
  which aimem accepts (b4's control);
- F5-delay's coordination answer comes in time;
- F6-unreachable's hub stays reachable, and the attempt closes during the
  65 seconds;
- F8's part never logs its event, and the case ends at the point `outage`
  after 780 seconds. The run then reads that member's log and fails if a
  verification failed there all the same, or if the other part's fault did
  not show: its event in the member's log, and a request that
  `sim-px-aimem` dropped for it.

Each such run first runs the parts of its case before the skipped one,
with their faults.

## The members' hub names

Each member's launcher ensures the hub name of its membership after its
entry and every resume, through aicrewd's ensure route (`POST
/v1/crew/team-name`, CREW-CONTRACT.md, "A member's hub name"), and logs the
name it got (`internal/agent/teamname.go`). The hub runs the `tested` aimem
of `internal/agent/supported.json`, 0.35.0, which has the `team.names` peer
operation. The credential of aicrewd's hub entry carries it because
`aimem identity peer provision` lists every peer operation of the hub's
release: the setup's provisioning, and in the upgrade scenario the binding's
move, which runs that command again. Nothing writes the list into a store.

A step reads what the launchers did. In the ordinary run, one of chosen
cases included, it comes after the
cases (`e2e/pilotsim/cases.sh`), before the run's verdict. In `-upgrade` and
`-upgrade -below-minimum` it comes after the upgrade's checks. The queue
scenario and `AICREW_SIM_SKIP_FAULT` runs do not run it.

In the ordinary run the step reads each member's container log into
`OUT/serve-ROLE.log`. `e2e/pilotsim/hubname.py` passes when the log has at
least one line "the hub name is ensured", and every such line names
`LABEL.TEAM` (the name aimem registers for the membership,
`independent.crew` for sim-indep), at the address `hub:LABEL.TEAM`. A line
"the member goes on without a hub name" fails the step: the hub carries
`team.names`. A refused ensure that a later start or resume retries does
not fail it, since the fault cases cut the hub between ensures. The report
records each name as an observation. The step only reads logs. It resumes
no session, so it does not fence a running launcher.

In the upgrade runs the members' launchers start on this tree's build
before the binding's move, while the binding is the per-operation files and
cannot carry `team.names`. Each member's log until then
(`OUT/serve-ROLE-unmoved.log`) must have at least one line "the member goes
on without a hub name", every one with `code=team_names_no_credential`, and
no name ensured (`hubname.py -refused`). aicrewd's store
(`OUT/upgrade-rights/before`) must hold no hub name and no right of the team
(`teamrights.py none`). Then the step restarts each member's serve, as an
operator does once the binding carries `team.names`, and waits for its
launcher's answer. The log since the restart (`OUT/serve-ROLE.log`) must
pass the ordinary run's check. The step runs no command in the home, and the
restart is the only start it adds. That a name comes at a start or a resume,
and not when the binding changes, is the launcher's named limit
(CREW-CONTRACT.md, "A member's hub name").

**The rights of an existing team** (scenario `team-rights`, bounded to 10
minutes, in both upgrade runs after the step above). The team was made by a
release that knows no directions of mail, and its members have now had their
next starts. The scenario checks that the default direction, `coordinator ->
all`, reached the hub with no command of the operator:
1. BRING-UP.md's `aicrew team mail show` says `coordinator -> all: on
   (default), applied: 2 rights on the hub`.
2. aicrewd's store (`OUT/upgrade-rights/given`) holds the three members' hub
   names and exactly the two rights, from the coordinator's name to the
   worker's and the independent member's, each one given. The team's table of
   directions has no row, which it would have after `aicrew team mail on` or
   `off` (`teamrights.py given`, tested by `teamrights_test.py`).
3. The coordinator sends a message to the worker's hub name, and the
   worker's reply comes back, by the message case's steps
   (`e2e/pilotsim/mail.sh`). The hub takes a first message only by a right.

The waits are the runner's ordinary ones: they end a hang and measure
nothing.

Each member's join ensures its name too, before its launcher first starts
(CREW-CONTRACT.md, "A member's hub name"): the members join with no session
held, so join enters, ensures and leaves. In the upgrade runs that join gets
`team_names_no_credential`, which does not stop it. The managed
`.claude/settings.json` denies a turn the reading and editing of
`aimem/names/**`, so the key and the binding are made in each home. The step
does not check them: it reads only the launchers' logs.
