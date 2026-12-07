---
name: custom-codereview-guide
description: aicrew's repository-specific review notes. The reviewer reads them before every review of this repository; they record runtime contracts observed at the real boundary, so a later review neither re-raises a settled hypothesis nor misses a known trap.
---

# aicrew review guide

Notes the `oh-code-review` skill reads before reviewing this repository.
Each entry is a contract observed at the real boundary: what was run, where,
and what it showed. A finding that rests on one of these facts cites the
entry instead of re-deriving it.

## Plain paths and compound-fault states

The terms are those of `oh-code-review`'s `references/dispositions.md`,
"Plain path and compound-fault state"; where this section and that rule
differ, the rule wins.

The plain paths of this repository, each including one interruption or one
failure of its command:

- a member's turn, run by its launcher;
- `aicrew-agent join` and its rerun;
- an install or an upgrade of a member home or of aicrewd, with the released
  installers;
- an operator's command of `aicrew`, `aicrew-agent` or `aicrewd`.

A compound-fault state needs two or more independent faults, or a process
stopped at one exact point for longer than a stated time, or an object no
command of aicrew makes. It blocks only when it does
not fail safe. When it fails safe it is a FOLLOW_UP naming the state and the
evidence. An unsafe one that needs more than two independent faults does not
block either: it is a FOLLOW_UP with the `OWNER-RISK:` line.
The command guard and aicrewd's routes and authentication are judged by
their threat models, not by this section.

Example (pull request #308): the external review found two inputs on which
the errexit lint lost a stated limit's name, each a stated shape combined
with a second one that no runner script holds. Run as
`scripts/check-repo.sh` runs the lint, both still failed as a new `unread`
place, so the state failed safe, and the scope owner disposed both as a
FOLLOW_UP.

Protected data: aicrewd's store, with the
handoff documents members push and the attempt and delivery records; a
member home's configuration and credentials; for the owner to judge, a
member's worktree and branch with work not yet pushed. Not protected: a
rotated log, a cache, a temporary file.

The default form of a follow-up for a compound-fault state: no default.
The architect proposes a code task, an entry in
the operator's recovery document, or nothing, and the owner decides for each
follow-up.

## Observed runtime contracts

### Syncing a pipe (observed 2026-10-04, PR #87)

`(*os.File).Sync` is for regular files only.

- **Linux** (Ubuntu 24.04 under WSL, Go 1.26.4): `Sync` on the write end of a
  pipe, including standard output when it is a pipe, returns `invalid
  argument` (EINVAL) after the write itself succeeded.
- **Windows 11** (Go 1.26.4): `Sync` on a pipe succeeds once the reader has
  drained it, and blocks indefinitely while nobody reads.

Probe: a standalone program creates `os.Pipe()`, writes one dummy line,
calls `Sync` with a 5 s guard, and prints both errors; no secret and no
service.

Consequence for review: code that writes a secret or any other value and
then treats a failed `Sync` as a failed delivery must sync only after
checking `Stat().Mode().IsRegular()`. Otherwise a value delivered through
a pipe is reported as lost, and whatever the failure path does (revoking a
just-issued credential, for example) runs on a delivery that succeeded.
`cmd/aicrew/secretout.go` (`syncRegular`) and its tests
`TestCredentialOutputRealPipe` and `TestCredentialOutputPipedProcess` hold
this rule.

### A failed Windows copy leaves no destination (observed 2026-10-08, PR #107)

`Copy-Item` (Windows PowerShell 5.1, Windows 11) that fails mid-way leaves
no destination file: the copy preallocates the destination at the full
length, and on the failure Windows removes it.

Probe (task 01a11bf2-5df1, a disposable temporary directory, no installed
agent, PATH or shared storage):
1. A 64 MiB source file. A second handle holds a byte-range lock on its
   second half, so the copy's reads there fail.
2. `aicrew-agent.exe` is renamed aside first, then `Copy-Item` copies the
   source to it, as `boot.ps1` swaps a running binary.
3. Another runspace polls the destination's size during the copy.

What it showed:
- the copy failed with `IOException` ("another process has locked a
  portion of the file");
- the destination had existed at its full 64 MiB during the copy;
- after the failure it did not exist;
- the rollback's `Rename-Item` of the old file back to
  `aicrew-agent.exe` succeeded, and the old content was in place.

Consequence for review: the hypothesis that a failed copy in `boot.ps1`
leaves a partial `aicrew-agent.exe` that blocks the rename back
(`boot.ps1`, the `catch` after `Copy-Item`) is REJECTED-RUNTIME. Do not add
a removal of the destination before the rename for it. A finding about
another failure kind must bring its own probe.

### Invalid UTF-8 in a JSON body becomes U+FFFD (observed 2026-10-20, PR #190)

aicrewd decodes every session route's body with Go's `encoding/json`, which
replaces each invalid UTF-8 byte in a string with U+FFFD and reports no
error. A store method's text check (`validText` in `internal/store`)
therefore never sees invalid UTF-8 from the HTTP boundary, on any route.

Probe (on the PR's test server, no credential beyond the test's own
member): the worker pushed the handoff body `{"handoff":"a\xffb"}`, with the
raw byte. The push answered 200, and the stored doc read back as
`a�b`. A `\u0000` escape decodes to a NUL byte, which reaches
`validText` and is refused (400 `invalid_request`).

Consequence for review: a finding that a route stores invalid UTF-8 because
the server does not check it is REJECTED-RUNTIME. `validText` guards the
store API, for callers other than the HTTP server, and NUL. The handoff's
only client is the member's own launcher, which sends its own text.

### A service state that could not be read (observed 2026-12-07, PR #317)

`systemctl --user is-active` exits non-zero for every state but `active`
and names the state either way. Without the user bus (`XDG_RUNTIME_DIR` and
`DBUS_SESSION_BUS_ADDRESS` unset, as over ssh with no login session) it
exits 1 and prints `Failed to connect to user scope bus via local
transport: ...`, which is no state word.

Probe (a disposable home on a systemd 259 host, with a running unit; only
the commands' environment lacked the bus): `aicrew-agent service status`
said "started by hand" with exit 0, and `service stop --all --upgrade`
exited 0 without flagging or stopping the running unit. A person's stop,
restart and uninstall already failed at their next systemctl call, or with
the hand-serve refusal.

`Systemd.State` and `Systemd.Stopping` now read is-active through one
function: a failure without a word of `systemdStates` is an error. A
command's first read fails before it writes anything, except a person's
stop, whose mark comes first by design; its rerun completes it. A later
read fails after what the command already did: the installer's stop has
written its flag, a person's stop has stopped the unit, and a restart has
stopped it. Those errors say what they left (the previous binary, a hold
not confirmed, not started again), and name the subcommand and the home
apart: a command line composed with the home is wrong for a path with a
space, and quoting differs between the shells (decided on #317, return 2).
A read after a completed action only reports a false failure. PR #317's description has the table of every read.

Consequence for review:
- A finding that a caller of the systemd state read acts on "not running"
  after a failed systemctl call is answered by this read.
- A new state word belongs in `systemdStates`, the one list, and not in a
  caller.
- launchd's `State` reads any failure of `launchctl print` as "not loaded".
  `launchctl print` also fails for an agent that is merely not loaded, so
  the source cannot tell the two apart, and no host has observed it. A
  finding there must bring a probe on a Mac first.
- The task scheduler's `State` already returns an error when PowerShell
  fails.
