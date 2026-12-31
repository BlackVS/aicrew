# Development

## Toolchain

Aicrew is written in Go. `go.mod` declares `go 1.25.0`, and CI builds and
tests with the latest Go 1.25 patch release. A newer local toolchain works;
keep `GOTOOLCHAIN=local` if you do not want Go to download another toolchain.

The store uses SQLite through `modernc.org/sqlite`, a pure-Go driver. With
CGO disabled the build needs no C compiler and produces a static binary on
Linux, Windows and macOS. Aimem makes the same choice, so both services share
one toolchain and storage engine. The store opens the database in WAL mode
with foreign keys on, full sync, a busy timeout, and write transactions that
take the lock at `BEGIN`, so concurrent commands serialize instead of failing.

One store process serves a database file. `Open` holds an exclusive
operating-system lock on `<database>.lock` (`flock` on Linux, macOS and the
BSDs, `LockFileEx` on Windows) and refuses a second opener with
`store_in_use`, in the same process or another. The lock ends with `Close`
or with the process, however it ends; the `.lock` file stays behind and is
harmless, so there is nothing to clean up after a crash. Symbolic links are
resolved first, so every spelling of a path shares the lock. Hard links to
the database and network file systems are not supported (SQLite's WAL mode
needs a local file system anyway).

## Dependencies

- Every module version is pinned in `go.mod`, and `go.sum` holds the
  checksum of each module in the graph. CI runs `go mod verify` and fails if
  `go mod tidy` would change either file.
- A new dependency or version bump must have been published for at least
  seven days, and its provenance must be checked, before it is merged.
- GitHub Actions are pinned to a commit SHA, with the release tag in a
  comment.

Current direct dependencies:

- `modernc.org/sqlite v1.58.0` (published 2026-09-01, the same version aimem
  uses).
- `golang.org/x/sys v0.47.0` (published 2026-06-30, Go project), for the
  store's file lock. It was already in the module graph through the SQLite
  driver at this version.
- `go.starlark.net v0.0.0-20261005163335-bcb1a1a55bf9` (commit `bcb1a1a`
  of github.com/google/starlark-go, published 2026-10-05; BSD-3-Clause, the
  Bazel Authors), the workflow scripts' interpreter ("Workflow scripts",
  below). The module publishes no tagged releases, so it is pinned by its
  pseudo-version: the newest commit that was seven days old when it was
  added. Only its interpreter packages are compiled in (`starlark`,
  `starlarkstruct`, `syntax`, `resolve`); its own module graph adds the
  `go-cmp` and `protobuf` checksums to `go.sum`, which no aicrew binary
  builds.

## Checks

Run these before every push; CI runs the same:

```sh
bash scripts/check-repo.sh     # repository hygiene
sh scripts/check-doc-examples.sh   # no stale names in the docs' examples
gofmt -l .                     # must print nothing
go vet ./...
GOOS=linux go vet -tags realaimem ./e2e/...   # the real-aimem harness compiles
go mod verify
go mod tidy -diff              # must print nothing
go test -count=1 ./...
CGO_ENABLED=0 go build ./...
bash scripts/release.sh build v0.0.0   # every release asset, sums, stamp check
bash scripts/release_test.sh           # the release script's refusals
bash e2e/pilotsim/restart_test.sh      # the simulation's restart helper
bash e2e/pilotsim/select_test.sh       # the simulation's choice of cases (-cases)
python3 e2e/pilotsim/cycle_test.py     # the simulation's rule for who submits, its turn records and its quiet snapshots
python3 e2e/pilotsim/rerun_test.py     # the upgrade's rerun of join, from the home's files
python3 e2e/pilotsim/queuerecord_test.py  # the queue scenario's record
python3 e2e/pilotsim/errexit_forms_test.py  # the check of failed commands errexit does not see
python3 e2e/pilotsim/bringup_test.py   # the checks of docs/BRING-UP.md's "Check:" sentences on what its lines printed
python3 e2e/pilotsim/hubname_test.py   # the reading of the members' hub names from their launchers' logs
python3 e2e/pilotsim/mailcheck_test.py # the message case's reading of the messages in the members' turns
python3 e2e/pilotsim/teamrights_test.py # the upgrade runs' check of a team's names and rights in aicrewd's store
python3 e2e/pilotsim/outage_test.py    # the checks of case F8, the hub away at a session refresh
python3 e2e/pilotsim/storequeries_test.py  # the simulation's store queries prepare against a store the product creates
```

A pull request that changes the launcher or a case of the pilot simulation
also needs a run of the changed cases on a Linux host with Docker before
its merge, which CI does not start by itself
(`docs/E2E-PILOT-SIM.md`, "Which run a pull request needs").

CI check names: `repo-checks`, `go-lint`, `go-test (ubuntu-latest)`,
`go-test (windows-latest)`, `go-race (agent)`, `go-race (server)`,
`go-race (store)`, `go-build`, and `release-build` on Linux and Windows.
A pull request shows 11 checks, these ten and the repository's secret
scan; a push to main shows the ten. The nightly run adds
`go-test (macos-latest)` and `release-build (macos-latest)`. A head is
green when all of its checks pass, and the three `go-race` jobs are
required beside the two `go-test` jobs.

What runs where:
- **On a push to main:** every job runs in full, on Linux and Windows.
- **Nightly on main** (03:41 UTC): every job runs in full, and `go-test`
  and `release-build` run on macOS too.
- **At a release tag:** `release.yml` tests and builds the tagged commit
  on macOS beside its Linux build, and publishes only when both pass
  ("Releasing").
- **On a pull request:** `repo-checks`, `go-lint`, `go-build`, every
  `release-build`, and `go-test` on Linux run in full.
  - A `go-race` job runs its package's tests only when the change touches
    that package, a package of this module its tests import, or a script
    that runs them (`scripts/testtimes`, and for the agent
    `scripts/test-agent-halves.sh`).
  - `go-test (windows-latest)` runs only when the change touches
    `internal/agent`, `internal/service`, `scripts`, an installer
    (`boot.sh`, `boot.ps1`, `install-aicrewd.sh`), a `_windows.go` or
    `_windows_test.go` file, or `docs/BRING-UP.md` and its reader
    `e2e/docsteps`, whose step 8 PowerShell lines that job runs.
  - A change to `go.mod`, `go.sum`, `ci.yml` or the gate script runs both.
  - A gated job that has nothing to test still reports its check, as
    passed, with the test steps skipped.

macOS runs only nightly and at a release tag because GitHub's hosted
macOS runners (arm64, as Macs are now) have starved jobs since late
October 2026: a job waited and was cancelled before any step ran, and only
a manual re-run gave it another chance, so pull requests and merge commits
stood waiting on a runner while the same trees passed on macOS whenever
one was found. A Mac-only break now shows in the next nightly run or stops
a tag, never a merge. There are no Intel macOS runners in either place:
they prove nothing for an arm64 Mac.

`scripts/ci-gate.sh` makes that decision and prints the file that made it
in the job's log. A pull request's checkout is its merge commit, so
`HEAD^1..HEAD` is the change it makes.

On Windows, `internal/agent` is the longest package of the `go-test` leg,
so the leg runs it on its own, as two concurrent `go test` processes:
`scripts/test-agent-halves.sh` gives one the tests whose names match a
pattern (`-run`) and the other every other test (`-skip`, the same
pattern), so every test, a new one included, runs in exactly one half.
Each half has its own package variables and its own time limit, and
`scripts/testtimes` prints each half's slowest tests; the step fails when
either half fails, and names it. `go-test` on Linux and macOS and a local
`go test ./...` run the package as one process. Locally:

```sh
bash scripts/test-agent-halves.sh
```

**The Windows leg gives each package, and each half of `internal/agent`,
20 minutes** (`-timeout 20m`) instead of Go's 10. In the 46 CI runs from
2026-12-26 to 2026-12-29 in which it finished on Windows, `internal/store`,
the slowest package, took 307 s at the median and 574 s in the slowest (run
52622372518, where `internal/server` took 516 s). One more run, on a slow
runner, was cut at 600 s with no failed test. So 20 minutes is 3.9 times the
median and 2.1 times the slowest of these runs, which is no bound for a later
one. A test that hangs still ends its package at the limit, and the log names
it under `running tests:`. On Linux and macOS, in CI and in the release
workflow, Go's 10 minutes stay: in the CI runs of the same days the slowest
package took at most 241 s there, two fifths of them.

The `go-race` jobs run the agent, server and store packages under the
race detector, on Linux, one package per job in parallel, so that the
`go-test` results do not wait for them and the race pass takes as long as
its slowest package. Each job's log ends with its slowest tests. Locally,
all three at once:

```sh
CGO_ENABLED=1 go test -race -count=1 ./internal/agent/ ./internal/server/ ./internal/store/
```

It needs cgo (a C compiler). On a Windows host without one, run it in WSL.

**A race binary sleeps for a second before it exits.** That is the race
detector's `atexit_sleep_ms`, 1000 by default. The agent tests re-run
their own binary as the fake `aimem`, `claude` and `opencode` and as
probes, several hundred processes in all, so the agent package's
`TestMain` sets `GORACE=atexit_sleep_ms=0` for the processes it starts.
The test process keeps the default. A `GORACE` that already sets the
option is kept. The agent package's race run measured:
- before: 864 s in CI and 786 s in WSL;
- after: 152 s in WSL.

**The race runs are kept short: tests start from a copy of one new store.** A
new store runs every schema step, which took 957 ms under the race detector
against 19 ms for a copy (measured in WSL at 46 steps), and almost every test
of `internal/store`, most of `internal/server`'s and about 280 of
`internal/agent`'s start with one or more. `internal/storecopy` makes one new
store in the test process and copies its file. In these three packages a test
that needs a new store to work on calls `newStores.Open` (`openTemp` in
`internal/store`), not `store.Open`. A test of a schema step, of a migration,
of the store's lock or of the first open of an empty file keeps `store.Open`
(`openEmpty` in `internal/store`), because the steps have already run in a
copy. The copies are right only while two new stores are the same file, which
`TestEveryNewStoreIsTheSame` checks: a schema step must not write a time or a
random value into a new store.

One race run in CI before the copies and one after took, on runners of
different speed:
- `internal/agent`: 1,282 s and 445 s;
- `internal/store`: 1,153 s and 237 s;
- `internal/server`: 460 s and 219 s.

The agent package's race job also runs two halves at the same time, with
`scripts/test-agent-halves.sh` as on Windows, but with `-race` and its own
pattern. Each half has a limit of 20 minutes, and the log says how many tests
each half ran and how many the package has. When the halves' times drift
apart, change the pattern in `ci.yml` (`AGENT_HALF_PATTERN`); every test still
runs in exactly one half.

The end-to-end runs against a real aimem are not part of these checks:
`scripts/e2e-real-aimem.sh` (`docs/E2E-REAL-AIMEM.md`). The
`e2e-real-aimem` workflow runs them nightly on main, by hand on any
branch, and on a pull request labelled `e2e-real-aimem`.

## Examples in the documentation

A reader copies an example as printed, so every name in it must exist in
the current code. `TestDocExamples` (`docs/examples_test.go`) reads the
code spans of the operational documents, the fenced blocks and the inline
code, and checks four kinds of name:

- **Commands.** In an `aicrew`, `aicrew-agent` or `aicrewd` invocation, a
  first word must be one the binary's dispatch compares its first argument
  with (`run` in `cmd/aicrew`; `main` and `run` in `cmd/aicrew-agent`;
  `configCommand` in `cmd/aicrewd`). A following word that looks like a
  subcommand must appear as a word in a string literal of that binary's
  `cmd/` source (usage text, a case label, a compared value) or, for
  `aicrew-agent step`, of `internal/agent/stepserver.go`.
- **Flags.** A `--flag` or `-f` in an invocation must be registered on a
  FlagSet in that binary's `cmd/` source or appear as a flag in its usage
  text. A fenced line that ends in `\` (sh) or a backtick (PowerShell)
  continues the invocation on the next line, and a failure names the
  physical line. An inline code span that wraps onto the next line of its
  paragraph is read whole, the same way.
- **Routes.** A `/v1/crew/...` or `/v1/admin/...` path must match a route
  of `internal/server/routes.txt`, which `TestRouteTableFile` pins to the
  routes the service registers (`AICREW_WRITE_ROUTES=1 go test -run
  '^TestRouteTableFile$' ./internal/server/` rewrites it). A `{param}` or
  `<placeholder>` stands for a segment, and a mention such as
  `/v1/crew/attempts/{id}/` passes when it is the prefix of a real route.
  Other `/v1/` paths are aimem's and are not checked here.
- **Automation builtins.** Inline code that starts with a call, such as
  `update_base()`, must name a builtin of the workflow scripts' host API
  (`automation.Builtins()`), of Starlark's universe, or `main`.

A failure prints file:line, the name and the nearest current name.

**What it reads.** `README.md`, every Markdown file under `docs/`, and the
Markdown files the bootstrap writes into an agent home
(`agent.HomeDocs()`: `AGENTS.md`, `CLAUDE.md`, `docs/START.md`,
`docs/ROLES.md`, `docs/HANDOFF.md` and the crew commands), reported as
`home:<path>:<line>`.

**What it skips.**
- Designs, proposals and probe reports (`DESIGN*.md`, `docs/proposals/`,
  `*-PROPOSAL.md`, `*-PROBE.md`): they describe proposed names and the
  corrections made to them. `docs/archive/`, `docs/ROADMAP.md` and
  `CHANGELOG.md` are records of the past, and `docs/SESSION-STATE.md` is a
  local file.
- A line ending in `<!-- doc-check: skip -->`, for prose that names
  something on purpose, such as a command that does not exist.

**Its limits.** The source text is the oracle, not the dispatch: a renamed
subcommand is caught only once its old word is gone from the binary's
source, and a flag is checked against the binary's flags as a whole, not
those of its own subcommand. Sample outputs, the order of steps and the
meaning of arguments are not checked; that is a reader's pass. Every fenced
block is read as commands, whatever its language tag, and a lone backtick
in prose opens a span that runs to the next line; the skip marker answers
both.

**Enforcement.** `scripts/check-doc-examples.sh` runs the test in CI's
`repo-checks` job; `go test ./...` runs it too. aimem has the same check
for its own documents.

## Layout

- `cmd/aicrewd`: the aicrew HTTPS service (below).
- `cmd/aicrew`: the operator's command line (below).
- `cmd/aicrew-agent`: an agent's client; it holds no store (below).
- `internal/server`: the service's TLS listener, request bounds, logging
  and routes, including aimem's session introspection.
- `internal/svcconfig`: `aicrewd.json`: its shape, the checks that need no
  aimem client, and its rewriting by `aicrewd config migrate` and
  `aicrew hub add`. It links no store, so `aicrew` can use it; `aicrewd`
  adds its client checks on top.
- `internal/store`: the aicrew coordination store. It is internal and has
  no MCP surface; only `aicrewd` exposes anything over the network.
  See the package documentation for the rules it enforces.
- `internal/verifier`: the store's production verifier, which redeems
  aimem proof receipts (`docs/CREW-CONTRACT.md`, "Receipt redemption").
  `aicrewd` configures it from the `aimem` section below.
- `internal/agent`: the agent client's session engine: proof, entry or
  resume, aimem's binding, handle refresh and leave.
- `internal/bodykeys`: the rule that a JSON body names each field once, in the
  exact spelling, shared by `aicrewd`'s routes and `aicrew-agent step`.
- `internal/tlstrust`: the TLS trust bindings (`ca_dns`, `spki_sha256`)
  shared by the verifier and the agent client.
- `internal/filelock`: a waiting, exclusive operating-system file lock.
- `internal/privatefile`: creates a file for a secret, exclusively and
  readable by its owner only, and checks that an existing secret file is
  private (mode bits on Unix, the effective DACL on Windows).
  `privatefiletest` weakens a file for tests only.
- `internal/exetemp`: for tests only, a temporary directory for executables
  that a test copies and runs. On Windows a service may still use one when the
  test ends: the test then passes, logs who used it, and leaves the directory
  `aicrew-test-exe-*` in the system's temporary directory, where it may be
  deleted. A process that the test itself left running fails the test.
- `internal/storecopy`: for tests only, opens a new store from a copy of one
  that the test process made ("Checks" above). No command links it,
  `internal/exetemp` or `internal/schematest`: `TestNoCommandLinksTestSupport`
  checks that.
- `internal/testport`: for tests only, picks the port of a service that a test
  starts, or one that a test wants nobody to listen on. The port is below the
  range from which the system gives ports to listeners on port 0 and to
  outgoing connections. Do not take such a port by listening on port 0 and
  closing the listener: another process can be given it at any time after that.
- `internal/managedfiles`: the managed-file rerun rule (docs/WORKSPACE.md,
  "Managed files and repeated setup"), shared by `aicrew-agent join` and
  `aicrew architect init`.
- `internal/architect`: the architect directory that `aicrew architect
  init` writes (below).
- `internal/installer`: no code; the tests of the installers at the
  repository's root: `install-aicrewd.sh` for the hub, `boot.sh` and
  `boot.ps1` for a member's `aicrew-agent` (below).

## Running aicrewd

`aicrewd` opens the store and serves HTTPS on one listener, over TLS it
terminates itself (TLS 1.2 or later). It has no plain-HTTP listener and does
not run behind a TLS-terminating proxy. Its routes are listed below.

```sh
CGO_ENABLED=0 go build -o bin/aicrewd ./cmd/aicrewd
bin/aicrewd -config aicrewd.json
```

On a hub host, aicrewd is installed and upgraded with the release's
one-liner instead (`install-aicrewd.sh`, below).

The configuration file is JSON with no unknown fields. It names files and
an address; it holds no secret itself:

```json
{
  "store_path": "/var/lib/aicrew/aicrew.db",
  "listen_addr": "0.0.0.0:8443",
  "tls_cert_file": "/etc/aicrew/tls/cert.pem",
  "tls_key_file": "/etc/aicrew/tls/key.pem",
  "service_id": "aicrew-example",
  "operator_token_file": "/etc/aicrew/operator.token",
  "shutdown_timeout": "15s"
}
```

- `store_path` is an absolute path. aicrewd resolves a relative one from
  the service's working directory, while `install-aicrewd.sh` backs the
  store up from the path as written, from root's working directory, so
  a configuration written by hand names the store absolutely. The
  installer writes `~/aicrew/lib/aicrew.db` with the service user's home in
  full, only on a fresh install, and an upgrade, `aicrewd config migrate`
  and `aicrew hub add` keep the path as written.
- `service_id` is the ID aimem registers this service under (identity.v1:
  1 to 128 characters from `[A-Za-z0-9._:-]`).
- `operator_token_file` is required. It holds the operator credential that
  authorizes the operator API (below). It must be readable by the service's
  account only, and hold one token alone on its line, as
  `aicrew operator-token new` writes it; the service refuses to start
  otherwise.
- `shutdown_timeout` is optional (default 15 s, at most 5 min).
- `aimem_hubs` is optional. Without it, session entry and resume are
  refused; with it, the service redeems agents' proofs with those aimem
  hubs, each a named block:

  ```json
  "aimem_hubs": [{
    "name": "main",
    "hub_id": "HUB_ID",
    "base_url": "https://aimem.example:8443",
    "tls_trust_mode": "ca_dns",
    "tls_trust_value": "aimem.example",
    "redemption_token_file": "/etc/aicrew/aimem-redemption.token",
    "read_token_file": "/etc/aicrew/aimem-read.token",
    "team_register_token_file": "/etc/aicrew/aimem-team-register.token"
  }]
  ```

  `name` is the hub's alias in aicrew, which `aicrew team create --hub`
  takes: 1 to 32 lowercase letters, digits or `-`, unique. `hub_id` is the
  ID the hub reports (`aimem identity peer list`), unique; a proof is
  redeemed with the hub its challenge names. `base_url` is aimem's https
  origin. `tls_trust_mode` is `ca_dns` (the
  value is the origin's host) or `spki_sha256` (`sha256-` and the base64
  SHA-256 of aimem's public key). The token file holds the redemption
  bearer aimem issued to this service; it must be readable by the service's
  account only, and the service refuses to start otherwise. It is read on
  every redemption, so replacing it rotates the bearer without a restart.
- `peer_token_file` is the hub binding's one peer credential (aicrew task
  01a27602-e8f8): one file holding one credential whose list of operations
  carries every operation aicrewd makes on that hub, `identity.redeem`,
  `reservation.read`, `team.register`, `team.read`, `board.read`,
  `review.read`, `task.read` and `team.names`. aimem issues it with
  `aimem identity cred issue SERVICE --operation OP[,OP...]` in a release
  with credential lists. It is checked at start as the other files are, and
  read on every call. A hub block names it alone: with any of
  `redemption_token_file`, `read_token_file`, `team_register_token_file`,
  `team_read_token_file`, `board_read_token_file` or
  `review_read_token_file` beside it, aicrewd refuses to start
  (`peer_token_file and <key> are given together; name peer_token_file
  alone`), and a block with neither it nor `redemption_token_file` is
  refused too. When the hub refuses a call for an operation the credential's
  list lacks, the error names the operation and the key, for example
  `task.read is not on the list of the credential in peer_token_file`.
  `aicrew hub add`, the gate check, team registration and the team grants
  read show it in place of their usual advice, the warnings of the board and
  team reads carry it, and a refused redemption logs it, since the member's
  refusal names no credential of this service. The
  per-operation keys below are the binding before one peer credential: they
  are still read, and "Moving a hub to one peer credential" (below) moves
  them.
- `read_token_file` is optional. It holds the separate `reservation.read`
  credential aimem issued to this service (`aimem_peer_` and 64 lowercase
  hex), which reads aimem's reservation scope: the receipts and holds this
  service's proofs established (`docs/CREW-CONTRACT.md`, "Attempt steps").
  With it, a member's settle resolves from aimem's answers; without it,
  member-driven steps stay pending. The service refuses to start if the file
  is missing, readable by another account, not a peer credential, the
  redemption file, or holding the redemption credential. It is read on every
  call, like the redemption bearer. A refused or unreadable answer from
  aimem never counts as "nothing committed": the step stays pending. The
  first hub in `aimem_hubs` whose binding can read, by a `read_token_file`
  or a `peer_token_file`, serves the reservation read scope; a
  `read_token_file` on a later hub is refused at start. That hub's read
  scope settles and reconciles only its own tasks: a step on another hub
  stays pending.
- `team_register_token_file` and `team_read_token_file` are optional. They
  hold the `team.register` and `team.read` credentials aimem issued to this
  service (`aimem identity cred issue … --operation team.register`), each its
  own file, checked like the read credential. With `team.register`, aicrewd
  registers each team created on that hub under the team's name (below).
  With `team.read`, aicrewd reads the team's grants at every offer and
  claim, and refreshes every team's grants snapshot once a minute; without
  it, offers and claims of that hub's teams are refused `hub_unavailable`.
- `board_read_token_file` is optional too. It holds the `board.read`
  credential (aimem 0.10.0 and later), its own file, checked like the
  others. With it, aicrewd reads the hub's board feed and wakes the
  coordinators on board changes ("Board wake", below). Without it, aicrewd
  logs a warning at start and the hub's board changes wake no one.
- `review_read_token_file` is optional too. It holds the `review.read`
  credential (aimem 0.21.0 and later), its own file, checked like the
  others. With it, the team state (`aicrew status`) reads each open
  attempt's task's review records and counts the internal reviews at its
  pull request's head (docs/DESIGN-HOST-BOUNDARY.md, 12.2). Without it,
  that count says `unknown` with `no_review_read_credential`. For an
  attempt whose accept named another pull request than the one its
  launcher last reported, the count says `unknown` with
  `accepted_pull_differs`, which names the accepted pull request: aicrewd
  records no URL or head of it, and `aicrew gate ATTEMPT_ID` counts its
  reviews from the forge.
- A binding of the per-operation files has no `task.read`: the gate check's
  G10 then reads the task's size as unknown, and aicrewd logs a warning at
  start that says to move the binding to one peer credential.
- The single `aimem` block of earlier releases, without `name` or
  `hub_id`, is still read as the hub `default` and logs a warning: it is
  kept until every member runs a release past it, then removed in a later
  minor release the CHANGELOG announces. A configuration with both forms is
  refused. Move it into
  `aimem_hubs` with `aicrewd config migrate` (below): a team cannot name
  that hub (`--hub`) because it has no hub ID.
- Keep the TLS key readable only by the service's account.

### Moving the aimem block: `aicrewd config migrate`

```sh
aicrewd config migrate -config aicrewd.json [-name NAME] [-hub-id ID] \
  [-team-register-token-file FILE] [-team-read-token-file FILE] [-service-id ID] \
  [-cred-dir DIR]
```

It rewrites a configuration's single `aimem` block as one `aimem_hubs`
entry, in the block's place:
- the entry's `name` is `-name`, or `default`, the name the block is read
  under today;
- the block's five fields move as they are: `base_url`, `tls_trust_mode`,
  `tls_trust_value`, `redemption_token_file` and `read_token_file`;
- `-hub-id` and the two team credential files are added when given, the
  files as absolute paths;
- `-cred-dir DIR` takes the hub ID, the two team credential files, the
  `board.read` credential (`board_read_token_file`) and, when the
  directory holds it, the `review.read` credential
  (`review_read_token_file`) from the directory
  `aimem identity peer provision` wrote, checked as `aicrew hub add` checks
  them. It replaces `-hub-id` and the two file flags, and cannot be given
  with them. The installer passes it;
- `-service-id` replaces `service_id`.

On a file already in the `aimem_hubs` form, `-cred-dir DIR` given alone
moves a hub to one peer credential. When `DIR` holds `aimem-peer.token`,
the entry whose `hub_id` is the one in `DIR/aimem-hub-id` is rewritten with
`peer_token_file` and without its per-operation keys, and the command says
so and names the files in `DIR` it no longer uses. The file is checked
first as `aicrew hub add` checks it. Nothing is written, and the command
says why, when `DIR` holds no `aimem-peer.token`, when no entry has that
hub ID, or when the entry already uses that file. The installer runs this
move on an upgrade when `AICREW_CRED_DIR` holds `aimem-peer.token`.

Every other field keeps its value and its place. The file is replaced
atomically, with its mode (and, on Unix, its owner and group). The previous
file is kept beside it as `aicrewd.json.<UTC time>.bak`. The backup gets the
file's mode as the process's umask narrows it, so it is never wider than the
file, and it does not get the file's owner and group. A symbolic link is
followed: the file it names is migrated, and the link stays.

The input must be a configuration aicrewd accepts. The result is checked,
with its size, the same way before anything is written. A refusal writes
nothing. An `aimem_hubs` member beside the block, even an empty one, is
refused, and so is a name given twice. Names are matched regardless of
case, as aicrewd reads them. Before writing, migrate also checks that
aicrewd would read the result as the original with the block moved.

A file already in the `aimem_hubs` form, or with no hub, is left as it is:
a second run changes nothing. Flags are refused on such a file, except
`-cred-dir` alone, which is the move above.

Each run names the fields still to supply: a hub's `hub_id`, and, for a
hub without `peer_token_file`, its `team_register_token_file` and
`team_read_token_file`. `aicrew hub add`
(below) sets all three from the directory `aimem identity peer provision`
wrote.

It also reminds the operator that `service_id` must be the peer ID the hub
lists for this service, which migrate cannot check.

Exit status:
- `0`: the file is complete, and aicrewd can be restarted with it;
- `3`: a hub still has no `hub_id`. aicrewd refuses the file until it is
  set, so do not restart it yet;
- `1`: refused, and nothing was written;
- `2`: a usage error.

`aicrewd config show -config PATH` reads a configuration as migrate does (a
hub may still lack its `hub_id`). It prints `store_path`, `listen_addr`,
`service_id` and `legacy_aimem_block` (`yes` or `no`), one `name=value` per
line, so that the installer parses no JSON.

### Binding a hub: `aicrew hub add`

```sh
aicrew hub add NAME --config aicrewd.json --base-url URL \
  --tls-trust-mode ca_dns|spki_sha256 --tls-trust-value VALUE --cred-dir DIR
```

It runs on the machine that runs aicrewd, and edits `aicrewd.json`
directly; it does not call aicrewd.

`DIR` is the directory `aimem identity peer provision` wrote on the hub's
side, then carried to this machine. Its files have fixed names:
- `aimem-hub-id`: the hub's ID, one UUID in lowercase on one line. A
  missing, empty, multi-line or other file is refused by name.
- `aimem-redeem.token`, `aimem-read.token`, `aimem-team-register.token`,
  `aimem-team-read.token` and `aimem-board-read.token`: the five peer
  credentials, and from aimem 0.21.0 a sixth, `aimem-review-read.token`. Each must be readable by its owner only and hold one peer
  credential alone on one line. Two files holding the same credential are
  refused. A credential is never printed.
- `aimem-peer.token`: the one peer credential ("Moving a hub to one peer
  credential", below). When the directory holds it, the entry gets
  `peer_token_file` alone, the per-operation files are not read, and the
  command names them in one line: `the N per-operation files in the
  directory are not used: aimem-peer.token holds the one peer credential
  (...)`. The live check reads with it. A malformed or exposed file is
  refused by name, as the others are.
- Without `aimem-peer.token`, a directory provisioned before aimem 0.10.0
  has no `aimem-board-read.token`, and is refused with what to do: run
  `aimem identity peer provision` again with the same arguments. Upgrade
  the hub's aimem first, to 0.24.0 or later. The rerun then issues no
  per-operation file: it writes `aimem-peer.token` beside the files, names
  the per-operation files it finds as no longer read once the team
  service uses `aimem-peer.token`, and names the old credentials that are
  still active with their revoke commands. That is the move to one peer
  credential ("Moving a hub to one peer credential", below). Then run
  `aicrew hub add` again with the directory: it updates the entry in
  place with `aimem-peer.token` alone, and aicrewd reads the board after a
  restart.
- A directory provisioned before aimem 0.21.0 has no
  `aimem-review-read.token`. It is bound without it, and the command says
  that aicrewd then reads no internal review from the hub. Upgrade the
  hub's aimem to 0.24.0 or later and run `aimem identity peer provision`
  again with the same arguments: it writes `aimem-peer.token`, as above.
  Then run `aicrew hub add` again and restart aicrewd.

Before writing anything, it checks the hub live. It reads this service's
teams with the team.read credential, under the given trust binding and the
file's `service_id`. A refusal is reported with the hub's code and what to
do about it, for example `peer_forbidden` (check `service_id` against
`aimem identity peer list`) or `hub_unavailable` (check the URL, the trust
binding and the network).

Then it writes the `aimem_hubs` entry for `NAME`:
- every path is absolute;
- an entry of that name is replaced in place, and any other name is
  appended;
- only one hub may serve the reservation read scope, the first that can
  read. When an earlier hub already reads, a per-operation entry gets no
  `read_token_file` and a one-file entry serves no read, and the command
  names the hub that does.

The file is checked, written and kept as `aicrewd config migrate` does: a
read-back check, an atomic replace with the file's mode, and the previous
file kept as `aicrewd.json.<UTC time>.bak`. A legacy `aimem` block is
refused; run `aicrewd config migrate` first. Restart aicrewd to apply the
change. If another hub still lacks its `hub_id`, the command names that
hub and exits 3, as migrate does: do not restart aicrewd yet.

### Moving a hub to one peer credential

A binding of the per-operation files cannot carry the operations added
after them: the gate check's task.read, and `team.names`, by which aicrewd
ensures a member's hub name (CREW-CONTRACT.md, "A member's hub name"); the
route answers `team_names_no_credential` with the move below.

A hub bound by the per-operation files moves to one peer credential in
these steps, with an aimem release that issues credential lists (0.24.0
and later), after the hub's aimem is upgraded to it:
1. Run `aimem identity peer provision` again, with the same service,
   `--endpoint`, trust flag and `--output-dir` as the first provisioning,
   and the hub's admin flags. It writes `aimem-peer.token` beside the
   per-operation files and `aimem-hub-id`, leaves those files and their
   credentials as they are, and names the old credentials with their
   revoke commands. Where the directory was provisioned on another
   machine, carry the new file into the directory on the machine that
   runs aicrewd, owner-only, as the first provisioning's files were. The
   simulation's upgrade scenario runs these steps (E2E-PILOT-SIM.md, "The
   binding's move").
2. Rewrite the hub's entry: `aicrew hub add NAME` with the entry's flags
   and `--cred-dir DIR`, or `aicrewd config migrate -config aicrewd.json
   -cred-dir DIR`. On an upgrade, the installer with `AICREW_CRED_DIR=DIR`
   does this step and the next.
3. Restart aicrewd.
4. Check: aicrewd's log at start no longer warns `no task.read credential`
   for the hub, which it does for a binding of the per-operation files.
5. Move the binding before the members' launchers start on the upgraded
   release, or restart them after the move: a launcher that started while
   the binding could not carry `team.names` gets its member's hub name only
   at its next start or resume (CREW-CONTRACT.md, "A member's hub name").

With several hubs, the order of `aimem_hubs` decides which hub serves the
reservation read scope: the first that can read. A move that makes an
earlier hub able to read moves the scope to it, and both commands say so in
one line; reservations on the hub that served it before are then no longer
read. A move refused because a later hub names a `read_token_file` says to
move that hub first.

The old per-operation credentials are then unused; revoke them on the hub
when convenient. A later operation is a change of the credential's list on
the hub, as the next section does for `team.names`, with nothing changed
here.

### Adding `team.names` to a peer credential issued before aimem 0.28.0

`aimem identity peer provision` gives the credential every operation its own
release knows, and an upgrade of the hub's aimem does not change the list of
a credential already issued. One that aimem 0.24.0 to 0.27.0 issued therefore
lacks `team.names`. Until it is added, no member gets a hub name: each
launcher logs `the member goes on without a hub name` with
`code=team_names_unsupported`, and `aicrew team mail show` says `not yet
applied`.

On the hub, once its aimem is 0.28.0 or later (with `--hub-ca-file FILE` too
where the hub's certificate is from a private CA):
1. Read the credential's ID and its list:

   ```sh
   aimem identity cred list aicrew-service --hub https://AIMEM_HOST:AIMEM_PORT --admin-token-file ADMIN_TOKEN_FILE
   ```

   More than one can be `active`, as between a `cred rotate` and the old
   one's revoke, and the list does not say which one aicrewd uses. Confirm
   its ID first: the command that issued the file aicrewd reads printed
   `issued credential ID` with that file. If you are not sure, stop here: a
   change of the other credential succeeds and leaves aicrewd without
   `team.names`. When the list of the credential aicrewd uses has
   `team.names`, nothing is to be done here.
2. Give the credential the whole new list. `--operation` replaces the list,
   so an operation left out is taken away:

   ```sh
   aimem identity cred operations --peer aicrew-service --credential ID \
     --operation identity.redeem,reservation.read,team.register,team.read,board.read,task.read,review.read,team.names \
     --hub https://AIMEM_HOST:AIMEM_PORT --admin-token-file ADMIN_TOKEN_FILE
   ```

   It prints the list before and after, and `the bearer is unchanged`: no
   file is carried to aicrewd's host, and aicrewd is not restarted.
3. Restart each member's service, or upgrade the member after this step,
   which restarts it: a launcher asks for its member's hub name only at a
   start or a resume (CREW-CONTRACT.md, "A member's hub name").
4. Check: `aicrew team mail show --team-name TEAM` says `applied`.

### Installing and upgrading on a hub host: `install-aicrewd.sh`

On a Debian or Ubuntu host, usually the aimem hub's own, aicrewd is
installed and upgraded with the release's one-liner, run as root:

```sh
curl -fsSL https://raw.githubusercontent.com/BlackVS/aicrew/v0.13.0/install-aicrewd.sh | bash
```

It replaces the manual steps: downloading, checking the sums, copying the
binaries, editing `aicrewd.json` and restarting. The script installs the
release it pins (`RELEASE=`), which is the release of the tag it is fetched
from. It downloads `aicrewd` and `aicrew` for the host's architecture and
refuses either one unless its SHA-256 is listed in the release's
`SHA256SUMS`. In a closed network it installs from an aiforge export
instead ("Installing in a closed network", below).

Everything goes under the service user (`AICREW_HUB_USER`, default
`sessiond`, the aimem hub's user), with systemd linger:
- `~/aicrew/bin`: `aicrewd` and `aicrew`;
- `~/aicrew/etc`: `aicrewd.json` and `operator.token`;
- `~/aicrew/lib`: the store, `aicrew.db`;
- `~/.config/systemd/user/aicrewd.service`: written only when there is no
  unit yet.

**A fresh install** needs a TLS certificate, given by either:
- `AICREW_TLS_CERT` and `AICREW_TLS_KEY`: the absolute paths of existing
  files the service user can read;
- `AICREW_DOMAIN`: a host name, for which the script generates a
  self-signed certificate into `~/aicrew/etc/tls`, as aimem's installer
  does for `AIMEM_DOMAIN`.

With neither, the install is refused before anything changes.

The script then:
1. has `aicrew operator-token new` write the operator credential to
   `~/aicrew/etc/operator.token`. This happens on a fresh install only. The
   script never reads the file; it is the `--token-file` of the operator's
   `aicrew` commands on this host;
2. writes `aicrewd.json` with `service_id` (`AICREW_SERVICE_ID`, default
   `aicrew-service`), `listen_addr` (`AICREW_LISTEN`, default
   `0.0.0.0:9443`), the certificate, the store and the operator token, and
   no hub;
3. starts aicrewd and waits until `/healthz` answers at the release;
4. prints what remains: provision the service on the aimem hub
   (`aimem identity peer provision`), bind the hub with `aicrew hub add`,
   and restart.

**An upgrade** is the newer release's one-liner, run again on the host:
1. Before anything changes, the new `aicrewd config show` reads the
   configuration.
   - A configuration that still has the single `aimem` block of 0.2.0 must
     be moved into `aimem_hubs`. That needs `AICREW_CRED_DIR`, the directory
     `aimem identity peer provision` wrote, from which
     `aicrewd config migrate -cred-dir` takes the hub ID and the two team
     credential files, checked as `aicrew hub add` checks them.
   - The migration runs first on a scratch copy. If `AICREW_CRED_DIR` is
     unset, fails a check, or the copy would not migrate completely, the
     script refuses with nothing changed. It prints the two steps:
     provision on the hub, then rerun with the directory.
   - A configuration already in the `aimem_hubs` form needs no directory.
     With `AICREW_CRED_DIR` naming a directory that holds
     `aimem-peer.token`, the upgrade moves the hub with that directory's
     hub ID to it ("Moving a hub to one peer credential"). The move runs
     first on a scratch copy, and one that would not complete is refused
     with nothing changed.
2. It stops aicrewd and copies the configuration and the store (with its
   `-wal` and `-shm` files) beside themselves as `<file>.backup-<UTC time>`.
   The previous binaries are kept as `aicrewd.prev` and `aicrew.prev`.
3. It swaps the binaries, migrates the configuration if needed, starts the
   service, and waits for `/healthz` at the new version
   (`AICREW_UPGRADE_WAIT` seconds, default 30).
4. If the new release does not come up, the rollback puts back the previous
   binaries, the configuration copy and the store copy. The store the
   failed run left is kept as `<store>.failed-<UTC time>`.
   The projects' forge identities' secrets are not in these copies ("The
   hub's forge identities", below): after a rollback, set each project's
   forge identity again.

Other knobs:
- `AICREW_BASE`: install from an aiforge export ("Installing in a closed
  network", below);
- `AICREW_VERSION`: install a release other than the pinned one;
- `AICREW_REPO`: install from a fork;
- `AICREW_PREBUILT_DIR`: a directory holding `aicrewd` and `aicrew` to
  install instead of downloading;
- `AICREW_NO_SERVICE=1`: install-only mode, for a host or container
  without systemd, where a supervisor of the operator's choice runs
  aicrewd. `systemctl` and `loginctl` are neither needed nor called.
  - A fresh install does everything above except linger, the unit, the
    start and the health wait. It ends by printing the command to run as
    the service user, `~/aicrew/bin/aicrewd -config ~/aicrew/etc/aicrewd.json`
    (with the full paths).
  - An upgrade refuses, with nothing changed, while aicrewd still answers
    `/healthz`, because the script cannot stop it, and copying a store in
    use is not safe. Stop it, run the upgrade, then start the printed
    command. The copies, the `.prev` binaries, the swap and the migration
    are as above, but nothing is started and there is no health wait.
  - A failed swap or migration still puts the previous binaries, the
    configuration copy and the store copy back, and says to start the
    previous release again.

The script never writes a credential or a secret value itself.
`internal/installer` checks that `RELEASE` and every documented one-liner
name the newest CHANGELOG release, and runs the upgrade transaction in bash
against real builds, in both modes. It also runs the whole script in
install-only mode, with stubs for the account commands and for systemd. The release check refuses a tag that any installer
does not pin.

The service logs JSON lines to stderr: each request's method, matched route,
status and duration, never its headers, body, query or raw path. A request
body is capped at 64 KiB and headers at 16 KiB; the server also sets
read-header, read, write and idle timeouts. On SIGINT or SIGTERM it stops
accepting connections, lets requests in flight finish within
`shutdown_timeout`, closes the store and exits 0.

`GET /healthz` answers `{"status":"ok","version":"vX.Y.Z"}`, the running
release, which the installer waits for. Besides it, aicrewd serves aimem's
session introspection,
`POST /v1/crew/introspect` (`docs/CREW-CONTRACT.md`, "Session
introspection"). Aimem registers this service with the route's full https
URL, the service ID and the TLS trust binding of this certificate. It also
serves agents' clients: `POST /v1/crew/challenges`, `POST /v1/crew/token`,
`GET /v1/crew/session`, `POST /v1/crew/session/leave`, the attempt step
routes, and the member inbox, `GET /v1/crew/inbox` and
`POST /v1/crew/inbox/ack` (`docs/CREW-CONTRACT.md`, "Client session API").

## The operator API

`aicrewd` serves the operator's administration on its HTTPS listener
(`listen_addr`), beside the agents' routes, so the
service keeps running while the operator manages teams, invitations and
hub credentials. The routes, under `/v1/admin/`, and their JSON are defined
in `internal/opapi`. A body names each field once, in the exact spelling
(CREW-CONTRACT.md, "Client session API"):

| Route | Operation |
| --- | --- |
| `GET /v1/admin/hub-credentials?hub=HUB` | list credentials (metadata) |
| `POST /v1/admin/hub-credentials` | issue: `{"hub_id", "operations"}`; the answer carries the bearer, once |
| `POST /v1/admin/hub-credentials/rotate` | `{"hub_id", "operations"}`: needs exactly one active credential for the hub (otherwise `409 rotate_needs_one_active`) and issues a second, answered once with `replaces` naming the first, which stays active until it is revoked |
| `POST /v1/admin/hub-credentials/revoke` | revoke: `{"id"}` |
| `GET /v1/admin/teams` | list teams |
| `POST /v1/admin/teams` | create: `{"name", "hub"}`; registers the team on its hub |
| `GET /v1/admin/team?id=TEAM` | show a team and its members |
| `POST /v1/admin/team/rename` | `{"team_id", "expected_revision", "name"}` |
| `POST /v1/admin/team/register` | `{"id", "hub"}`: register the team on its hub again; `hub` names the hub of a team that names none |
| `POST /v1/admin/team/grants` | `{"id"}`: read the team's grants from its hub now and record them; answers the team and this service's `service_id`, or `hub_unavailable` with the hub's code |
| `GET /v1/admin/invitations?team=TEAM` | list invitations (metadata, with each team's ID and name) |
| `POST /v1/admin/invitations` | issue: `{"purpose", "team_id", "role", "hub_id", "label", "agent_id", "expected_user_id", "ttl"}`; the answer carries the code, once |
| `POST /v1/admin/invitations/revoke` | revoke: `{"id"}` |
| `GET /v1/admin/escalations?team=TEAM&open=1` | list escalations, newest first and at most 200; the operator or an architect credential |
| `GET /v1/admin/escalation?id=ID` | show one; the operator or an architect credential |
| `POST /v1/admin/escalations/answer` | `{"id", "decision", "rationale"}`, once (`409 escalation_answered`); the operator or an architect credential |
| `GET /v1/admin/architect-credentials` | list architect credentials (metadata) |
| `POST /v1/admin/architect-credentials` | issue: `{"label"}`; the answer carries the bearer, once |
| `POST /v1/admin/architect-credentials/revoke` | revoke: `{"id"}` |
| `GET /v1/admin/team/state?id=TEAM` | the team's pause, each current member's state and, as `removed`, the ID and label of each removed one ("Team state, pause and nudge", below) |
| `GET /v1/admin/team-states?team=TEAM` | the same state for every team, or for one: a list ("The team's state from the architect seat", below); the operator or an architect credential |
| `GET /v1/admin/attempt/handoff?id=ATTEMPT` | an attempt's handoff as its worker last pushed it, in any state of the attempt ("An attempt's handoff", below); the operator or an architect credential |
| `GET /v1/admin/team/directions?id=TEAM` | who may write to whom between the members' hub names, and what the hub has taken of it (CREW-CONTRACT.md, "Who may write to whom") |
| `POST /v1/admin/team/directions` | `{"team_id", "from": {"kind", "ref"}, "to": {"kind", "ref"}, "on"}`: turn one direction on or off; answers the same table after at most 8 seconds |
| `POST /v1/admin/team/pause` | `{"team_id", "reason"}`: pause the team |
| `POST /v1/admin/team/resume` | `{"team_id"}`: resume the team |
| `POST /v1/admin/member/pause` | `{"team_id", "agent_id", "reason"}`: pause one member |
| `POST /v1/admin/member/resume` | `{"team_id", "agent_id"}`: resume one member |
| `POST /v1/admin/member/remove` | `{"team_id", "agent_id"}`: disable the member's hub name, then remove the member; for a removed member, disable the name again. Answers `label`, `already_removed`, `hub_name` (`disabled`, `no_name` or `no_hub`) and `name`; refused `409 work_outstanding` with open work (CREW-CONTRACT.md, "Removing a member and moving an agent") |
| `POST /v1/admin/member/restore` | `{"team_id", "agent_id"}`: make a removed member a member again, with the role it had; the hub is not asked. Answers `label`, `role`, `already_member` (true when nothing was changed), `name` (the recorded hub name), `paused` and `team_paused`; an agent that never was a member is `404 not_found` (CREW-CONTRACT.md, "Bringing a removed member back") |
| `POST /v1/admin/member/end-session` | `{"team_id", "agent_id", "session_id"}`: end that session of the member. Answers `ended`, false when it had ended before and the member holds no other; refused `409 revision_conflict` when the member holds another one (CREW-CONTRACT.md, "Ending a member's session") |
| `POST /v1/admin/member/nudge` | `{"team_id", "agent_id", "note"}`: the operator's note to one member; answers the message's ID |

The credential routes are also served under their names before 0.3.0,
`/v1/admin/introspection-credentials` (and `/rotate`, `/revoke`). They are
kept until every member runs a release past them, then removed in a later
minor release the CHANGELOG announces.

**The operator credential.**
- **Required on every route.** Every route requires
  `Authorization: Bearer <operator token>`. A missing or wrong bearer, a
  member's session token and aimem's introspection bearer are all refused
  with `401 unauthorized`, and the operator routes never consult the member
  session API.
- **Creating it.** `aicrew operator-token new --output PATH` writes a new
  token (`aop_` and 64 lowercase hex) to a new owner-only file, or with
  `--output -` to standard output for a pipe ("Secrets the client writes",
  below). It opens no store and calls no service, and the token never
  reaches a terminal. Name that file as
  `operator_token_file`, and keep the operator's own copy owner-only.
- **Rotation.** The service reads the file on every operator call, so
  replacing it rotates the credential without a restart: write a new token
  with `aicrew operator-token new --output NEW` beside the old file, then
  rename `NEW` over `operator_token_file`, and replace the operator's own
  copy (`AICREW_OPERATOR_TOKEN_FILE`) on each machine `aicrew` runs from: a
  client with the old copy is refused `401`. A file that is missing,
  readable by another account or malformed fails closed: every operator
  call answers `503 operator_unavailable` until it is fixed.
- **Failed attempts.** Failed authentications are limited to 10 a minute per
  client address. Every attempt takes one from the address's budget before
  its bearer is compared, in one step, and gives it back once it has
  authenticated, or when the service cannot read its own token file
  (`503`). Concurrent attempts therefore compare no more bearers than the
  budget holds, and an address with none left is refused with
  `429 rate_limited` and a `Retry-After` before any comparison. A token is
  held only while a call authenticates, so successful calls are refused
  only when more of them authenticate at the same moment than the address
  has budget left.

**Secrets and errors.**
- **Once-only secrets.** A credential's bearer and an invitation's code exist
  only in the answer that issued them; the store keeps digests, and a list
  never carries either.
- **No client keys.** Every write is its own command: the service takes no
  client idempotency key, because a replayed issue could not answer its
  secret again.
- **Error codes.** Every refusal is `{"code", "message"}`; the message
  never carries a secret.
  - `400 invalid_request`: a validation failure, with the store's message.
  - `404 not_found`: no such team, invitation or credential.
  - `409 team_exists`: team names are unique.
  - `409 revision_conflict`: a stale `expected_revision`.
  - `409 credential_limit`: the hub already has two active credentials.
  - `409 rotate_needs_one_active`: rotate found other than one.
  - `409 invitation_final`: the invitation is already redeemed or revoked.
  - `500 internal_error`: no message.
- **Bodies** are `application/json` of at most 16 KiB, decoded strictly
  (unknown fields are refused). Otherwise `415` or `413`, both
  `invalid_request`.
- **The log.** Each operator action is logged as `operator` with its action
  (`team.create`, `invitation.issue`, ...), its outcome and the ID it
  touched, besides the request line; never a body, a bearer or a code.

### The console client: `aicrew`

`aicrew` is the operator's client of this API, the console alternative to a
web console; it never opens the store and links no store code. It runs from
any machine that reaches `aicrewd` over TLS, while the service keeps
running. Every administrative command takes the connection, as flags or,
once per shell, as environment variables:

| Flag | Variable | Value |
| --- | --- | --- |
| `--url` | `AICREW_URL` | `aicrewd`'s https origin |
| `--tls-trust-mode` | `AICREW_TLS_TRUST_MODE` | `ca_dns` or `spki_sha256`, as for `aicrew-agent join` |
| `--tls-trust-value` | `AICREW_TLS_TRUST_VALUE` | the host name, or `sha256-` and the pin |
| `--token-file` | `AICREW_OPERATOR_TOKEN_FILE` | the operator credential's owner-only file |

```sh
CGO_ENABLED=0 go build -o bin/aicrew ./cmd/aicrew
export AICREW_URL=https://aicrew.example:8443 AICREW_TLS_TRUST_MODE=ca_dns AICREW_TLS_TRUST_VALUE=aicrew.example
export AICREW_OPERATOR_TOKEN_FILE="$HOME/.config/aicrew/operator.token"
```

A refusal prints the service's code and message and exits 1; a usage error
exits 2. `aicrew hub add`, `aicrew operator-token new` and `aicrew version`
take no connection.

Both tools read a flag as `--name` or `-name` (Go's flag package); the
documentation writes `--`.

**Secrets the client writes.** A command that reveals a secret (a hub
credential's bearer, an invitation's code, an operator token) writes it only
where `--output` names, and never to a terminal:

- `--output PATH`: a new file, which must not exist, created readable by
  its owner only (mode 0600, or an owner-only protected DACL on Windows).
- `--output -`: standard output, for a pipe. It is refused when standard
  output is a terminal. Standard output then carries the secret alone and
  the command's metadata goes to stderr.

The output is checked before anything is issued, so a refused output issues
nothing; if the secret cannot be written, what was just issued is revoked.

**Names before 0.3.0.** These keep working, each with a one-line notice,
and are kept until every member runs a release past them, then removed in a
later minor release the CHANGELOG announces: the command
`introspection-credential` (now `hub-credential`), its API routes (above),
and the flags `-secret-file`, `-code-file` and `-file` (now `--output`).

## Hub credentials

Aimem authenticates its introspection and coordination-fact calls with a
credential that aicrew issues for one aimem hub: the hub credential. The
operator manages them with `aicrew` (the connection as above), while
`aicrewd` runs.

```sh
bin/aicrew hub-credential issue  --hub HUB --output hub.secret
bin/aicrew hub-credential list
bin/aicrew hub-credential rotate --hub HUB --output hub-2.secret
bin/aicrew hub-credential issue  --hub HUB --output intro-only.secret --operations introspection
bin/aicrew hub-credential revoke --id ID
```

- The bearer is written only where `--output` names ("Secrets the client
  writes", above). The command prints the credential's metadata, never the
  bearer. If the bearer cannot be written, the credential just issued is
  revoked.
- Hand the file to aimem's operator through a private channel; aimem reads
  it from `AIMEM_INTROSPECTION_TOKEN_FILE`. Delete aicrew's copy afterwards.
- A hub has at most two active credentials. To rotate: `rotate` issues the
  second, aimem moves to it, then `revoke` the first.
- `--operations` names what a new credential permits: `introspection`,
  `coordination`, or both, which is the default. `list` shows each
  credential's operations.
- A credential issued before coordination facts existed permits
  introspection only. To enable coordination for that hub, `rotate` it:
  the new credential permits both, aimem moves to it, then `revoke` the old
  one.

## Reconciliation

With a hub's `read_token_file` configured, aicrewd also runs its
reconciliation loop: every 15 s it settles the steps members left pending
and closes as recovered the attempts whose reservation aimem closed outside
aicrew, reading at most 30 times a minute (`docs/CREW-CONTRACT.md`,
"Reconciliation by aicrewd"). It logs each recovered closure. Without the
read credential the loop does not run.

### Board wake

With a hub's `board_read_token_file` configured, and a team on that hub,
aicrewd reads the hub's board feed (aimem's `board.read`) at the same
15-second tick. A tick reads at most 4 pages of 500 changes, so a backlog
is read over several ticks and the reads stay far below the credential's
60 a minute. Each page is recorded in one transaction with the
`board.changed` events it journals and the cursor to read on from
(`docs/CREW-CONTRACT.md`, "Board changes"). The event core ("The event
core", below) then delivers them:
- **What wakes a coordinator:** a task of a project the team is granted
  that becomes READY, or that changes state on the board while the team has
  an attempt for it. The coordinator receives an `action.needed` message
  with a `board` subject, and the Stop hook wakes it as for any message.
- **What is skipped:** a change one of aicrew's own steps made. Each
  committed step keeps the task revision it made.
- **History:** a project's changes from before aicrewd first saw it
  granted are read and announced to no one. That covers aicrewd's first
  read, which starts at the board's first change, and a project granted
  later.
- **A restored hub:** a hub that answers `cursor_ahead` or
  `invalid_cursor` has the cursor dropped. The feed is read again from its
  start, as history.
- **A hub that asks to wait:** it is not read again before the time it
  named.
- **A coordinator's session start:** every page also records each task's
  latest state, history included. When a coordinator session starts or
  resumes, aicrewd writes one lifecycle message for each granted project
  with READY tasks that have no open attempt of the team, listing them (pilot
  finding #17). A coordinator that acknowledged an announcement in a turn
  that could not act, and then restarted, is woken by it. A restored hub's
  states are dropped with its cursor and read again from its feed. Schema
  31 drops the stored cursors once, so that an upgraded aicrewd reads every
  feed again from its start, as history, to fill the states.

### Forge events

A member waiting for a review, for CI or for a merge is woken by a
`forge.event` message, never by a background script it started: only a
message ends the Stop hook's wait (`docs/CREW-CONTRACT.md`, "Forge
events"). aicrewd reads no forge; the member's launcher does, with the
home's own forge credential:
- **The baseline:** every `aicrew-agent forge pr` command reports the pull
  request it acted on to aicrewd (`POST /v1/crew/pulls`) through the
  launcher, and prints `watch:` with whether it is watched. aicrewd matches
  it to the member's running attempt by repository and branch, and records
  it.
- **The watch:** while the member waits for its inbox, the launcher reads
  each watched pull request (the home's `state/pulls.json`) at the start of
  the wait and every 60 seconds, and reports it. A read costs one to three
  forge calls: the pull request, and on GitHub and Gitea the head commit's
  status, and on GitHub its check runs, every page of them. A read ends with
  the wait, so a slow forge cannot hold a short wait past its end.
- **The content:** when CI concluded or the comments changed since the
  launcher last reported the pull request, or the last check still
  running under a failure concluded, it also reads the content (the
  newest external review at the head with its verdict, the failed checks
  with their excerpts, the passed checks) and reports it. An observation
  also carries the declared check that failed at the head's `after-push`
  point (`pre_push`: the command, its exit and its output, with the names
  of the other checks that failed there; "The extension points", below)
  for as long as the launcher keeps it for the head. The launcher cuts an
  observation to aicrewd's request bound before sending it (the passed
  checks beyond 30, then the review's body, the excerpts and the check's
  output halved in turn, each cut marked; the message shows no more
  anyway); the route takes the server's 64 KiB, not the step routes'
  4 KiB.
- **The message:** aicrewd compares a report with the last one and
  journals one `forge.changed` event for a change, in the same transaction.
  A change that needs a decision (the review at the head asks for changes,
  CI failed, a declared check failed at the head, both gates green, a
  merge, close or reopen) is delivered by the event core ("The event
  core", below) as an `action.needed` message with that content, to the
  worker, and to the coordinators while the result is submitted or when
  the pull request was merged or closed. Progress alone wakes no one. A
  repeated report journals nothing. The failed check's need (`pre_push`)
  is the observation's: it is news at a head whose facts held no such
  failure, holds at delivery while the last observation at the head still
  carries it, and clears at a new head or when an observation at the head
  carries none (a run there passed). A worker that pushes head after head
  with the same command failing is heard by the coordinators too: the facts
  count the consecutive heads whose last observation carried a failure of
  one command (a run that passes at a failing head ends the count, and so
  does a head that never fails; a head's first observation, before its
  checks ran, does not), and from the third head on the `pre_push` wake
  goes to the team's coordinators with the worker, its text naming the
  count (the `check-streak` condition of `forge-wake`).
- **The end of a watch:** a merged or closed pull request, or one that is no
  running attempt's (`no_attempt`), is no longer watched. A command on a
  merged or closed pull request reports it and prints `watch: not watched:
  it is merged` (or `closed`).

### The event core

The board wake and the forge events are two sources of one event model
(`docs/DESIGN-TURNS.md`, section 12; increment 1b). What happens on an
event is data; the bus is core.
- **The journal** (store schema 33). A source writes each event in the
  transaction that moves its own cursor: the board page with its cursor, a
  pull request observation with the attempt's last observation. An event
  names its source, subject, kind, time and a key unique within the
  source, with a payload of at most 16 KiB. A board page read again is the
  same events, and queues nothing twice.
- **The subscriptions** are data: `internal/events/subscriptions.json`,
  embedded in the release, with its JSON Schema beside it
  (`internal/events/subscriptions.schema.json`). A subscription names its
  event kinds, its recipients by role, each with the conditions under
  which it is woken, and its handler:
  - `board-wake`: `board.changed` to the team's coordinators, when the
    change is not one of aicrew's own and the task became READY or the
    team has an attempt for it;
  - `forge-wake`: `forge.changed` to the worker always, and to the
    coordinators when the change bears on a submit or the result is
    submitted, or when the same declared check failed at the bound of
    heads in a row;
  - `blocked-wake`: `attempt.changed` to the coordinators when the change
    is a worker's blocked report (increment 1d, below);
  - `automation-wake`: `automation.run` to the coordinators when the run
    failed, and to the worker when it asks for a turn (increment 2d-a,
    "Workflow scripts");
  - `review-pickup-wake`: `timer.due` to the coordinators, for the review
    pickup below;
  - `answer-wake`: `attempt.answered` to the attempt's worker, with the
    coordinator's answer to its blocked report.

  These reproduce the routing from before the event core. The kinds, roles,
  conditions and handlers a file may name are this release's; a test
  checks the file against the schema, and the schema's names against the
  code.
- **Delivery.** The same transaction queues one delivery per matching
  subscription and team, keyed by subscription, team and subject (a task,
  or an attempt's pull request). Every 5 seconds aicrewd runs each queue
  whose events have been quiet for 30 seconds, or whose oldest has waited 2
  minutes. A run hands the queue's pending events, in order, to the
  handler, and records what it handled, in the transaction of the message
  it writes. So a burst of events about one subject wakes once, and a crash
  replays a run whole or not at all: pending events wait in the journal for
  the next start.
- **The handler** is `wake`: one `action.needed` subject per run (store
  schema 35 adds the kind), to the recipients the run's events name, read
  as they are at the run. A team's queues due at the same tick run in one
  transaction, and the subjects for the same recipients are one message.
  A pull subject carries every change of the run with the content its
  needs call for, a board subject the last change with each transition in
  its text, a blocked subject the reason with the attempt's pull request.
- **aicrewd's own sources** (increment 1d), journaled in the transaction
  of the change:
  - `attempt.changed`: an attempt's phase change (a blocked report, a
    resume, a submit, a review's decision, the finalize). A blocked
    report's reason, at most 4 KiB of it, is in the event; the attempt
    keeps the whole of it until it leaves the blocked phase.
  - `member.changed`: a member's session started, resumed, or ended (left,
    stopped or ended). For `stopped`, the operator's `aicrew member
    end-session`, its payload names the `actor`. For an `ended` session that
    a new entry of the agent replaced, the `actor` is `session:` and the new
    session's ID.
  - `attempt.answered`: the team's current coordinator answered a
    worker's blocked report (`aicrew-agent step answer`, CREW-CONTRACT.md,
    "Answer"), keyed by the request's idempotency key. Its payload is the
    attempt, the task, the worker, the coordinator and the answer's text,
    at most 12 KiB as JSON encodes it.
  - `timer.due`: a deadline stored in aicrewd (schema 34) passed. The
    delivery loop journals it once, on its first tick after the deadline,
    and a restart keeps it. The review pickup is its first user.
  - `budget.spent`: a member's attempt or daily budget is spent, as its
    launcher reported the hold (CREW-CONTRACT.md, "A member's hold"), once
    per hold. Its payload is the member and the hold.

  The default `blocked-wake` subscription wakes the team's coordinators on
  a blocked report. Its message names the reason and the attempt's last
  observed pull request (state, head, labels, CI conclusion, comment
  count), so the coordinator can answer or escalate without reading the
  forge. The report's broadcast to the team then leaves the coordinators
  out, so they are woken once for it. The coordinator answers a question
  that is its own with `aicrew-agent step answer`, and the default
  `answer-wake` subscription wakes the worker with one `action.needed`
  message holding the answer, as long as the attempt is open (a message
  to a worker whose attempt has since moved on says so). No default
  subscription takes the
  other attempt changes, member changes or spent budgets yet; a member's
  hold reaches the coordinators as aicrewd's own lifecycle message.
- **The review pickup** (DESIGN-TURNS.md 4.2, `external-review`). A
  worker whose pull request waits on its gates gets no turns and is never
  stalled, so a reviewer that never picks the request up would leave it
  waiting unseen. An observation of the attempt's pull request waits for
  a pickup while the pull request is open, carries `review-this`, carries
  no `hands-reviewing`, and the external review at its head has not
  landed. The wait begins at the first such observation, and begins again
  at a new head or a new pull request, or when the request is added again
  after an observation without it; aicrewd keeps it in the pull request's
  facts, so a restarted launcher's observations continue it. Each wait
  sets the attempt's one timer (`review-pickup/ATTEMPT`) 30 minutes on,
  which moves the deadline of a wait before it. When the timer is due, the
  `review-pickup-wake` subscription's handler reads the attempt again: if
  it is running and the same wait still holds, the team's coordinators
  (not the worker) get one `action.needed` message with a `review_pickup`
  subject naming the pull request, the attempt, the task, the head and the
  wait, otherwise no one. A pickup, a failed run (hands swaps the request
  for `hands-review-failed`), a review at the head, a new head and a merge
  or close each end the wait. The worker's own wait is unchanged, and the
  team state shows the wait as `review_wait`.
- **Failures.** A handler that fails three times in a row parks the
  queue's events and sends the team's coordinators one message naming the
  subscription, the subject and the last error. Parked events are kept;
  they are replayed by a release whose subscription file differs.
- **Upgrade and downgrade.** Schema 33 adds the `events`,
  `event_deliveries` and `event_runs` tables; nothing earlier is journaled.
  Schema 34 adds `attempt_blocks` and `timers`. Schema 35 rebuilds
  `messages` to admit the `action.needed` kind (SQLite cannot change a
  CHECK in place), every row kept, and adds `attempt_pull_facts`. Schema
  36 adds `attempt_automation_runs`, one row per automation run reported
  at an extension point. Schema 37 adds `attempt_handoffs`, each running
  attempt's handoff as its worker's launcher pushed it (CREW-CONTRACT.md,
  "The attempt's handoff"); every attempt is kept, with none. Schema 38
  adds `turn_reports`, each turn's cost as its member's launcher reported
  it (CREW-CONTRACT.md, "The turns' costs"); no turn is reported yet.
  Schema 39 adds `member_holds`, each member's current hold as its
  launcher reported it, and `member_hold_announcements`, the holds told to
  the coordinators (CREW-CONTRACT.md, "A member's hold"); no member is
  held yet.
  An older aicrewd refuses a schema-33 store, as for every schema change.
  Going back means restoring the store copy the upgrade made
  (`<store>.backup-<UTC time>`), which loses what was written since: the
  board is read again from the copy's older cursor, and the launchers
  report their pull requests again, so their changes are announced again
  rather than lost.

### Workflow scripts

A step that needs no judgement becomes a workflow script
(`docs/DESIGN-TURNS.md`, section 10): Starlark, run by
`internal/automation` (increment 2a) with the host API of 10.3 and
nothing more.
- **The dialect:** no `while`, no recursion, no reassigned globals, no
  `load`; `print` reaches nothing. The universe holds no file, network,
  clock or environment, and every global is frozen after the script
  loads.
- **The host API:** `pr()`, `attempt()`, `run(cmd, args)`,
  `step(kind, text)`, `comment(body)`, the transitions of 4.2 (increment
  2d-c) `label(add=[...], remove=[...])`, `ready()`, `submit(url)` and
  `rerun()`, the base update (increment 2e) `update_base()`, and
  `turn(kind, content, conflict=None)` as a value `main(event)` returns.
  Any other name fails the script at load, which is how a script written
  for a newer release fails on an older one: the host API version stays
  1, since the additions break no script. The results are bounded: a
  review's body and a comment at 16 KiB, a failed job's excerpt at 8 KiB,
  a command's output at 64 KiB, a `label()` call at 8 names of 64 bytes,
  a `submit()` reference at 1 KiB. `pr()` names the pull request's `url`,
  and each check's `runner_failure`: the forge's own word says the runner
  failed, not the change (`forge.RunnerFailure`: GitHub's `cancelled`,
  `timed_out`, `startup_failure` and `stale`; GitLab's
  `runner_system_failure`, `stuck_or_timeout_failure` and
  `scheduler_failure`; Gitea's `cancelled`, which its commit statuses do
  not carry, a cancelled run reading as a failure there).
- **Text, not bytes:** every host result is a Starlark string. A
  command's output is its standard output and standard error together;
  each run of bytes that is not UTF-8 becomes one U+FFFD, and the text is
  then cut on a rune boundary, keeping its start (`automation.Bound`).
- **The limits:** 1 million execution steps and 2 minutes of wall clock,
  `run()` calls included, and a memory limit of 512 MiB on the script's
  process (below).
- **The allow list:** `run(cmd, args)` runs a bare command name with an
  argument list and no shell, only when the worker turn's own list admits
  it (`agent.TurnAllowList`: the managed `Bash(...)` rules and the team's
  toolchain, under the turn's deny rules). The list is never widened for
  a script.

**The script's process** (increment 2b). The launcher runs a script with
`StepServer.RunAutomation`, in a child process, `aicrew-agent automation
run`, since the interpreter has no memory limit of its own:
- **No credential reaches it.** Its environment is empty (Windows adds
  `SYSTEMROOT`), its arguments are the command's name, and its working
  directory is the home's private state directory. Its standard input
  carries the script, the event, the allow list, the limits and a token
  that names this one run.
- **The memory limit** is set by the child before any part of the script
  runs; it refuses to run the script when it cannot set it:
  - **Windows:** a job object of the child's own with a process memory
    limit (committed memory). It nests inside the launcher's kill-on-close
    job.
  - **Linux:** `RLIMIT_DATA`, the data segment the process holds at its
    start plus the limit. `RLIMIT_AS` would not do: the Go runtime
    reserves address space it never uses and fails at once under it. The
    data limit holds every private writable mapping, a thread's stack and
    the C library's thread state with the heap, so a child near the limit
    whose runtime needs another OS thread dies there first: with the
    runtime's `pthread_create failed` line, or with a signal where the C
    library's thread start touched what it did not get. The launcher reads
    those as the limit acting, as it reads the runtime's `out of memory`:
    the script is interpreted and memory-safe and the child runs nothing
    else, so nothing but the limit ends it that way. The line is kept in
    the failure's text.
  - **macOS and the rest:** `RLIMIT_DATA` where the platform has it, and a
    watchdog that ends the process when its Go runtime holds more than
    the limit, since macOS does not enforce the data limit for the
    runtime's mappings.
- **The host** comes back over the home's step socket as `automation`
  calls carrying the run's token, valid only while the run lives, and
  served beside the steps, never under their lock. `pr()` reads the
  attempt's pull request with the home's forge credential (`behind` from
  the worktree's last fetch of the base, the one at `after-push` for the
  patch identity, so a base that moved since reads as up to date: the
  fresh reading is `update_base()`'s own answer, at the cost of one
  fetch, which is why the base-update default calls it without reading
  `behind`); `attempt()` the session status,
  with the attempt's turn cost and budget; `run()` executes in the
  attempt's worktree with the client's environment, after the launcher
  checks the allow list again; `step()` and the run's outcome go to
  `logs/automations.jsonl`, redacted, the run's end record carrying the
  event it was for (its kinds and IDs, `base_only`, and on
  `forge.changed` the change, its texts redacted as `pr()`'s are, before
  the script's process sees it) and the facts `pr()` and `attempt()`
  returned to the script, every read in the order the script made it
  (`prs` and `attempts`, at most 16 reads each, since a replay reads a
  record as one line of at most 4 MiB and a pull request's answer carries
  its comments; the reads past that are counted in `prs_dropped` and
  `attempts_dropped`, absent when none were), so a replay runs a script
  against the log (increment 2f, below). The single `pr` and `attempt`
  of a record written before the reads were kept in order are read and
  never written: the replay is the log's only reader, and it still reads
  them; `comment()` posts on the attempt's
  pull request. The transitions act with the home's credential too, and
  each is recorded as a step of the run (`host_label`, `host_ready`,
  `host_submit`, `host_rerun`, `host_update_base`): `label()` removes, then adds, labels the
  repository defines; `ready()` lifts the draft and its prefix
  (`forge.ReadyPull`); `submit(url)` asks for the submit, which the
  launcher sends once the script ended without failing: the
  before-submit point first, then the holder's own work step with `url`
  as the result reference, so the attempt is submitted as the member
  would submit it, outside the script's wall clock; a submit that fails
  fails the run (a run at `before-submit` itself cannot submit: the step
  that runs it does); `rerun()` re-runs the failed jobs at the head once
  per head, the head claimed among the pull request's re-run heads in
  `state/points.json` (kept as long as the pull request's entry is) before
  the forge is asked, so a second call at the head, in the same run or a
  later one, or after the branch came back to the head, re-runs nothing
  and says so. The forge's call is `forge.RerunFailed`: GitHub
  re-runs the failed jobs of each workflow run a failed job belongs to
  (the credential needs write access to Actions; without it the forge
  refuses and the script fails), GitLab retries each failed job, and
  Gitea offers none through its
  commit statuses (its Actions API gained a job re-run only in Gitea
  1.26, and a commit status names no job), so there `rerun()` re-runs
  nothing, leaves the head unclaimed and the CI failure reaches the
  worker as today.
- **`update_base()`** (increment 2e, the "branch behind its base" rows of
  4.2 and the worked example of 10.4) brings the pull request's branch up
  to date with its base, with the launcher's git and the clone's
  credential helper, so the script runs no network git and holds no
  credential: the launcher fetches the base and the branch, and in a
  temporary detached worktree of the attempt's clone at the branch's
  head as the origin has it (a turn's uncommitted work in the attempt's
  worktree is never touched) merges the base with no edit, computes the
  patch identity before and after (`patchIdentityAt`, around
  `git patch-id --stable` against the merge base), pushes the merge
  without force when the identity is unchanged, and posts the delta note
  of 10.4 (the old and the new head, the identity, the command) as a
  comment. The result is a struct: `updated`, `old_head`, `new_head`,
  `identity_changed`, `conflict` (None, or `base`, `files` and `hunks`,
  bounded to 50 files and 16 KiB) and `reason`. A conflict aborts the
  merge and is a result, as is a changed identity (nothing pushed), a
  push the origin refused because the branch moved (nothing else done;
  the new head is an event of its own) and a branch up to date; the
  forge or git failing is an error that fails the script. The attempt's
  worktree is fast-forwarded to the new head when it is clean and at the
  old head. The outcome is one `host_update_base` step; the temporary
  worktree is removed whatever happened. The pushed head reaches the
  launcher as an observation like any other: `after-push` fires with
  `base_only` true (the identities match), so `review-request` leaves the
  reviews standing. `turn(kind, content, conflict=u.conflict)` carries
  the conflict to the worker: the run report's `conflict` field, and the
  action subject's (CREW-CONTRACT, "Event delivery"). A run cut between
  its push and its delta note is completed at the next call (increment
  2e-2; `docs/DESIGN-TURNS.md` 12.4): the launcher records the update in
  progress on the pull request's entry in `state/points.json` (the old and
  the new head, the base, the identity, and whether the push and the note
  are done) before the push and after each effect, and clears it after the
  step once the note is posted; a later `update_base()` whose fetch finds
  the origin's head at the recorded new head posts the note unless it was
  posted, fast-forwards the attempt's worktree, records the step and
  clears the record, with no merge and no push, and the script gets
  `updated` true with the recorded heads and the reason "completed the
  update cut after its push"; at any other head the record is stale and
  goes. A push the origin refused leaves the record for the same reading,
  since a push the origin applied but did not acknowledge is one.
- **A failed run** (`fail()`, a limit, a refused command, a host error,
  the process ending) is a result and an `automation_failed` step. The
  launcher never retries it.

**Which automations run** (increment 2c, `docs/DESIGN-TURNS.md` 13.1). An
automation is an entry: a name, where its script comes from, and when it
runs, at an extension point (`after-push`, `after-ci`, `ci-failed`,
`gates-green`, `before-submit`, `after-merge`), for the event kinds it
subscribes to, or both. The entries come from three sources:
- **The release's defaults,** embedded from `defaults/automations/`:
  `subscriptions.json` holds their entries with the source `release`, and
  the scripts sit beside it. Since increment 2d-d they are the transitions
  of `docs/DESIGN-TURNS.md` 4.2 the launcher performs itself:
  `review-request` at `after-push` (clear `hands-reviewed`, add
  `review-this` once; nothing for a base-only update, while
  `hands-reviewing` or `review-this` is present, or when the external
  review at the head exists) and on `forge.changed` (task 05cf: a change
  that carries the external reviewer's failure, its could-not-run comment
  read as the notice `review-failed` or `hands-review-failed` added, gets
  `review-this` once more with the failure label removed, unless
  `hands-reviewing` or `review-this` is present; a second failure at the
  same head gets a step and no request, as the 4.2 row says; the script
  acts on the change, never on the absence of a label, so an empty label
  read adds nothing), `ci-rerun` at `ci-failed` (`rerun()` once a
  check failed on the runner) and `gates-green` at `gates-green`
  (`ready()`, then `submit(pr().url)`, unless the attempt is submitted
  already; the script reads no label, the point's edge does) and
  `base-update` at `after-ci` and on `forge.changed` (task 2e and its
  scheduling follow-up: `update_base()` unless `hands-reviewing` is
  present, without reading `pr().behind` first, since the call's own
  up-to-date answer is the fresh reading of the base at the cost of one
  fetch; on `forge.changed` only when the change removed
  `hands-reviewing`, the label is not back and every check at the head
  has concluded, so an update the review held is retried when the
  review ends, or when the change carries `checks_settled` with a check
  at the head failed: the last check that still ran when the first one
  failed has concluded, so the update `after-ci` could not make while a
  check ran is made then (task 01a1540d-38c3; a settle into success is
  `after-ci`'s own, and a re-run after a failure settles again and runs
  the update once more, at the cost of one fetch when the branch is up
  to date); `after-ci` keeps its meaning for every subscriber; a
  call that reports an updated branch with a reason, the completion of
  a cut update or a note not posted, is followed by one call more, so a
  base that moved on in between is merged; a conflict is a `fix` turn
  carrying it, a changed identity a `fix` turn with the reason, and a
  refused push, a clean update and a branch up to date ask for nothing:
  the reviews stand under the base-only rule).
  Their tests run against the fake host
  (`internal/automation/defaults_test.go`), and one asserts the scripts
  name no host, endpoint or instance: a default is universal release
  content.
- **The process manifest at the attempt's pin:** its `automations` list.
  A `process` script sits beside the manifest at the pinned commit, named
  from the repository's root as the manifest names its other files. A
  `repository` script is under the repository's `automations/` at the
  base branch's merged commit, which the launcher fetches; the attempt's
  head is never read, so a worker cannot change the script that acts on
  its own pull request.
- **Precedence by name:** the manifest's entry replaces the release default
  of the same name, or turns it off with the source `"disabled"`; a name
  the defaults lack is added; a default the manifest does not name
  applies.

A script's first line is its header, `# aicrew-automation: {"host_api":
1}`, naming the host API it was written for. The entries and the header
have published JSON Schemas, `internal/automation/automations.schema.json`
and `header.schema.json`, versioned with the host API; the tests validate
the defaults and examples against them (`internal/schematest`). The
launcher keeps the resolved set (`StepServer.Automations`) and reads it
again only when the pin changes or the base branch's commit changes
`automations/`, without a restart. A script it cannot read, or whose
header it refuses, stays in the set with its problem. `aicrew-agent check`
lists the open attempt's effective set, each entry with its name, when it
runs, its source and its commit; without an attempt, the release's
defaults.

**The extension points** (increment 2d-a, `docs/DESIGN-TURNS.md` 9.1 and
4.1). The launcher dispatches the points of its attempt's pull request
from what its forge poll observes, once per edge: `after-push` for a head
it had not seen, `after-ci` for a head and a CI conclusion, `ci-failed`
for a head whose CI failed, `gates-green` for a head whose local and
external reviews are both `READY_FOR_HUMAN_MERGE` while its CI passed and
no external review is in flight (`hands-reviewing` absent: a run then would
consume the head's one edge without the transition, so the first
observation without the label takes it), `after-merge` for the merge, and
`before-submit` in the `work` step that
carries the submit, before it is sent. The fired edges are the home's
`state/points.json`, so a restarted launcher does not fire a point it
already fired, and an edge once fired stays fired however the
observations flap (CI failed, passed and failed again at one head fires
`after-ci` twice, not three times); an edge is recorded after its run
ends, so a run cut short by a restart runs again at the next observation
(at least once, 12.4). A point that could not be prepared, because the
session status or the effective set could not be read before any entry
started, records no edge either: nothing ran, so it is not a failed run;
the next accepted observation fires it again, and the error is logged
once per edge, not at every poll.
A merged pull request leaves the watch list, so
the file keeps it until its `after-merge` ran, and the next poll runs the
point first.

**The forge event** (task 05cf, `docs/DESIGN-TURNS.md` 12.2). Beside the
points, the launcher runs the script entries whose `events` name
`forge.changed` once per accepted observation that changed the pull
request against the state it keeps per pull request in
`state/points.json`: the labels, the checks conclusion, whether a check
was still running, the comment count and the time of the newest comment
its last content read saw (no comment body is kept). A change is the head
moved, the state or the checks conclusion changed, the last running check
concluded at the same head, labels added or removed, or the comment count
risen;
the first observation of a pull request sets the state and is no change,
and the first content read sets the comment mark and names no comment as
new, so history is never acted on (a pull request observed without a
comment has its mark already, so each comment that then arrives is new,
and the ten the event carries are chosen with the external reviewer's
notice first, so the bound never drops it). The event's `change` (`event.change`
in the script; `None` at a point, so host API 1 stands) carries
`head_moved`, `state` and `checks` (the new value when it changed),
`labels_added`, `labels_removed`, `comments` (the new ones since the mark,
oldest first, each with `author`, `kind`, `body` and `notice`, at most ten
of 4 KiB), `review_failures`, the count of observations at this head,
this one included, that carried the external reviewer's failure: a new
comment the forge layer read as `review-failed` (`[hands-bot review] could
not run`) or `hands-review-failed` added, and `checks_settled`: the last
check still running at the head concluded since the poll before. Under a
failure the conclusion stays `failure` while another check runs and when
it ends, so `checks` does not show that end and no `after-ci` edge comes;
a re-run that runs and concludes again settles again. Whether a check
runs is read from each check run and commit status (the combined state
hides a pending status under a failure; GitLab's pipeline reports it
running until it ends) by the launcher's poll only: a member's own
report carries none and changes nothing of it at the same head, while
its report of a new head forgets a check running at the old one, so the
new head's first poll settles nothing. It stays with the
launcher: the observation aicrewd receives is unchanged, since aicrewd
decodes it strictly and would refuse a field it does not know. The entries run after the
observation's points, under the same run lock, and each run is reported
with `events` in place of a point. A declared command never runs for an
event. Unlike a point, the change has no edge: the kept state moves on
with the observation, so a dispatch the launcher's exit cuts, or one it
could not prepare, is logged and not repeated; a follow-up brings these
runs under the at-least-once rule of 12.4.

**The gates wake** (increment 2d-d). Each observation the launcher
reports names the automations of its attempt's effective set that run
(`automations`: every entry but a disabled one, read from the release and
the process manifest and kept per pin, so a poll reads nothing anew).
aicrewd adds the `gates` need, the worker's cue to mark the pull request
ready and submit, only when `gates-green` is not among them: with the
default in the set the launcher performs the transition, and the worker
learns of the submit through the attempt's lifecycle message. A process
that disables the default gets the wake as before, and so does a launcher
whose release or process manifest cannot be read, which names no
automation. A set that fails later, at a repository-sourced script's base
read, still names its automations: the point then records no edge and
fires again at the next observation, so the transition the names promise
is performed once the base reads.

**When the two submits meet** (task 01a206f8-24d0). A worker that submits
anyway, and the launcher's `gates-green` submit of the same attempt, both
go through the launcher's step driver, so the second begin is refused
with `attempt_state`. Only that refusal of the call's own first begin,
which the step driver marks as it drops the call's record, can be such a
meeting: a refusal after the call's own begin, by its update or settle,
is never one, whatever its code, so the call's own record is never taken
for the other submit. The launcher then answers from what it knows itself,
never from aicrewd's text (which carries the code's fixed message only).
A `work` submit of the attempt that has begun in the home's step records
and not settled makes the member's answer `pending` ("This launcher is
submitting attempt ... already"; not that it is submitted, since it may
settle as not committed) and gates-green's run "nothing to do". Otherwise
the session status, read once, must show the same attempt running in the
phase `submitted`. Then gates-green's run ends "nothing to do", and the
member's answer is `done` ("is submitted already ... there is nothing to
submit") only when `state/submits/ATTEMPT.json`, the launcher's record of
the attempt's latest committed submit, names the member's own link. For
another link, no record, or a record that cannot be read, the refusal
stands with that fact added. The driver writes the record when a work
submit settles as committed, never for a link that holds a home's token;
a step record cannot serve, since a settled step's record is dropped. A
run that ends "nothing to do" fails nothing, so it wakes nobody; if the
member's submit it met then fails, nothing retries at that head, and the
member's own step answers for it. Anything else is the refusal as it was,
so a launcher and an aicrewd of different releases get today's refusal,
and a home upgraded while its attempt was submitted has no record and
gets the refusal with "no record". Nothing removes the records: the
directory keeps one small file per attempt submitted through the home.

**The worker's wait on the launcher's submit** (the same task). A worker
that follows its guidance posts its review and leaves the submit to
`gates-green`. The turn loop counts that as a wait on the gates, costing
no turn and no stall (DESIGN-CONTROL-PLANE 1.8), while the launcher's last
observation meets `pullPoints.gatesGreen`, the condition the point fires
on, and names `gates-green` among its automations, for at most
`3 × forgePoll` from the first observation at which it held for the head
(`green_head`, `green_since` in the points state). The wait reads only a
poll's observation whose content aicrewd holds: the points take an
observation's reviews only with a report that carried them and succeeded,
so the observation waits only when its report succeeded and either
carried the content or wanted none (`wantsContent`: an earlier report
carried it at the same status). An observation whose report failed, or
whose content read failed while the content was wanted, may show what the
points do not hold, and it waits on nothing (each new observation starts
unmarked; the mark is never carried on). Content that was wanted and did
not reach aicrewd, its read or its report failing, drops what the
launcher last reported (`forgetSeen`), so the next poll reads it again at
any comment count: the count is no identity of the content.
The runner reads the watched pull requests once after each worker turn
that leaves the attempt in work, before it decides: at the next tick, or,
when the turn reached a stall count, before the stall, which it skips if
that read shows the wait. One status read per watched pull request, and
its content only when the status changed.
The event a script gets at a point names the point as its kind and the
pull request with its head as its ID, and carries `base_only`: at
`after-push`, whether the new head's patch identity (`git diff
<merge-base> <head> | git patch-id --stable`, computed in the attempt's
worktree) equals the previous head's. A manifest entry may declare a
**command** instead of a script, `"source": {"command": ["git", "status",
"--short"]}`: 1 to 32 arguments, at a point only, with no events or turn,
and never in the release defaults. The launcher runs it without a shell in
the attempt's worktree, under the turn's allow list and within the
wall-clock limit, with the client's environment only: a command runs code
from the attempt's head, so it receives no credential through its
environment or through git. Its environment holds no forge credential,
session token or other token (a test reads the environment a command
received); git's credential helpers are reset for its process (an empty
`credential.helper` through `GIT_CONFIG_*`), so `git credential fill` and
any network git at a point fail by design, and forge actions are the host
API's; the declared command itself is never the helper command
`aicrew-agent git-credential`; and its arguments cannot name
`credential.helper` (also scoped to a URL), `core.askPass` or
`GIT_ASKPASS`, as a `-c` or `--config-env` setting, a bare `key=value`
word or key, or a `GIT_CONFIG_*` word carrying one, which would re-add a
helper after the reset: such a command is refused as a failed run naming
the setting. The code it runs still has the member's OS-user access, as a
worker turn's code does (`docs/DESIGN-TURNS.md` 9.1: a command runs under
the member's own account; 5.3 for the host). Its
output, bounded, and its exit status are recorded in
`logs/automations.jsonl`. A command the launcher's own exit cut is no run
of the command: nothing is recorded or reported, and the point fires again
at the next launcher's observation (12.4). A refused command, one that did
not start or one that passed its wall-clock limit is a failed run at every
point, and so is
a nonzero exit, except at `after-push`, where it is the check's verdict on
the head (increment 2d-b, `docs/DESIGN-TURNS.md` 9.1 and 5): the run is
handled, with its exit recorded, and the first check that failed (the
command, its exit, up to 8 KiB of its output, and the names of the other
checks that failed there) is kept in `state/points.json` for the head and
sent as `pre_push` with the pull request's observations, cut to what the
observation takes (the command within 1 KiB with the cut marked, forty
names, the output without NUL; the manifest admits more), once right after
the run and with every poll at the head, so that aicrewd wakes the worker
with it and the need holds across polls and restarts; a head where the
checks pass clears it. The coordinators are not woken for a failing check:
it is the worker's change to fix. Every run is
reported to aicrewd, the report cut to what the route takes as encoded,
the steps' texts first and the command's words last, a cut marked
(`POST /v1/crew/automations`; store schema 36 keeps
one row per run, so a report sent twice is one run) and journaled as
`automation.run`. The default `automation-wake` subscription wakes the
team's coordinators on a failed run and the worker on a turn, each role in
a message of its own holding only its runs, so a queue with both does not
hand the worker a failure only a coordinator can act on; a handled run
wakes no one. A failed run is never retried (10.3): the message names
the entry, the point, the pull request and the error, with the run's
steps, and the coordinator fixes or disables the entry. `aicrew-agent
check` shows a command entry with the source `command`, the manifest's
commit and the command's words.

### Replaying a run log: `aicrew automation replay`

`aicrew automation replay --script FILE --events LOG` (increment 2f,
`docs/DESIGN-TURNS.md` 13.3) runs a workflow script against a member's
run log, `logs/automations.jsonl` under its home, with a recording host:
it is the fake host of the automation tests made a command. Each run
recorded with its event is replayed, in the log's order, with the
script's `main(event)` under the interpreter's own limits and no child
process: `pr()` and `attempt()` answer the facts the run recorded, the
Nth read with the run's Nth read, so a script that reads the pull
request, labels it and reads it again does what the run did. A read past
the recorded ones answers the last again, and the output says so with
the count the run recorded (or kept, when it dropped reads past its
bound): a replay exists to explore a script that reads differently from
the run, so it goes on and says where the reads diverged. Recorded reads
the replay did not make are listed after the script ends. A run that
recorded none answers an empty value, and the output says so; a record
written before the reads were kept in order answers its one answer to
every read, as it did then;
`run`, `step`, `comment`, `label`, `ready`, `submit`, `rerun` and
`update_base` are printed as what the script would have done and perform
nothing (`run` answers exit 0 with no output, and every command is
admitted, since none runs; `rerun` and `update_base` answer the reason
"not performed in a replay"). The output lists, per event, its kinds and
IDs, the run and the script that recorded it and how that run ended, the
actions in order, and how the replay ended: handled, a turn with its kind
and content, or failed with the error (`fail()`, a limit, a script that
does not load). A script that fails is reported per event and the replay
goes on; a line of the log that is not a record is the command's error.
The script needs the header of 13.3; the command reads no hub and no
forge, and a step record or a run recorded before the launcher kept
events is skipped.

## Teams

A team has a name and a hub. Its projects are the grants its hub's
operator gives the team's profile there (`aimem identity team grant
--peer SERVICE_ID --team-name crew --project PROJECT`): aicrew keeps no project list of its
own. The operator manages teams with `aicrew`, while `aicrewd` runs. Each
command prints the team as JSON; `list` adds each team's member count and
`show` its current members.

```sh
bin/aicrew team setup    crew --hub main --project PROJECT [--project PROJECT ...]
bin/aicrew team create   --name crew --hub main
bin/aicrew team register --team-name crew [--hub main]
bin/aicrew team list
bin/aicrew team show     --team-name crew
bin/aicrew team rename   --team-name crew --expect-revision N --name crew-2
bin/aicrew team toolchain --team-name crew --project PROJECT --toolchain dev-go
bin/aicrew team toolchain --team-name crew --project PROJECT --clear
```

- `setup` puts a team on its hub with its projects, in one command, and can
  be run again:
  - it creates the team on `--hub` when no team has the name, or registers
    an existing one there unless it is already registered. A team on
    another hub is refused, since a team keeps its hub;
  - a refused registration is reported with the hub's code and what to do,
    for example `peer_forbidden` (check `service_id` in `aicrewd.json`
    against `aimem identity peer list`) or `team_name_taken`. It exits 1;
  - it then reads the team's grants from the hub live
    (`POST /v1/admin/team/grants`, not the minute's snapshot). If the hub no
    longer knows a team aicrewd holds as registered, it registers the team
    again and reads once more. A disabled profile grants nothing, so it is
    reported as the problem, with exit 1 and no grant command;
  - each `--project` the hub grants is listed, with a note when the hub
    binds it no repository or process. For each one it does not grant yet,
    it prints the command the hub's admin runs on the hub's host,
    `aimem identity team grant --peer SERVICE_ID --team-name TEAM --project PROJECT --hub HUB_URL --admin-token-file ADMIN_TOKEN_FILE`,
    with lines that say what the two values are, and exits 3. aicrewd's
    answer names neither the hub's URL nor the admin's bearer, so the admin
    fills them in (BRING-UP.md, step 1);
  - run again once the grants exist, it registers nothing again, reports
    every project granted and exits 0.
- Wherever a command takes `--team`, the team's ID, it takes `--team-name`
  instead: one or the other, never both. A name that no team has fails
  before anything changes. Team names are unique.

- `create` and `rename` refuse a name another team already has
  (`team_exists`).
- `--hub` names the team's hub by its alias in `aimem_hubs`; a team keeps
  its hub. When that hub's block has `team_register_token_file`, `create`
  registers the team there under its name (aimem's team.register), and
  `rename` registers the new name. The outcome is the team's
  `registration`: `registered`, or the hub's refusal (`team_name_taken`:
  another team of this service holds the name on the hub; `profile_disabled`)
  or `hub_unavailable`, each with what to do in `detail`, also printed on
  stderr. The team exists whatever the hub answers. `register` tries again
  and exits 1 unless the team is registered.
- `show` and `list` print the team's `grants` as aicrewd last read them
  from the hub (`team.read`): each granted project with its repository and
  process pin, the `grants_state` the hub answered (`enabled`, `disabled`,
  `not_registered`) and `grants_read_at`. An offer or a claim never uses
  this copy: each reads the hub live, and is refused `project_not_granted`
  when the hub does not grant the task's project, or `hub_unavailable` when
  the hub does not answer.
- `register --hub ALIAS` names the hub of a team created before teams named
  one, then registers it; a team keeps its hub.
- `rename` applies only to the revision `show` or `list` printed, and
  refuses a team that changed since (`revision_conflict`).
- `team projects` and `--project` of earlier releases are removed; the
  service refuses a request that still carries `projects`.
- `toolchain` selects the development toolchain a worker's headless turn
  runs for one of the team's projects (pilot finding #18), or clears it
  with `--clear`. The name is one of aicrew's named lists (today only
  `dev-go`; "Wake modes" below lists its rules); aicrew and aicrewd both
  refuse any other. aicrewd keeps one selection per team and project
  (`POST /v1/admin/team/toolchain`, store schema 32) and prints the team
  with its `toolchains`. A project the hub does not grant as last read is
  accepted, with a note on stderr, and applies once it is granted. Members
  read the selection with their projects (`GET /v1/crew/projects` carries
  `toolchain`) at their next session start, so a member's launcher is
  restarted after a change. The coordinator's turn ignores it.
- Members join through invitations (below); `aicrew team` does not change
  membership.

### Team state, pause and nudge

The operator's control of a running team (`docs/DESIGN-CONTROL-PLANE.md`,
section 4.2 and decision D12; increment C1):

```sh
bin/aicrew team state    --team-name crew
bin/aicrew team pause    --team-name crew [--reason TEXT]
bin/aicrew team resume   --team-name crew
bin/aicrew member pause  --team-name crew --agent builder [--reason TEXT]
bin/aicrew member resume --team-name crew --agent builder
bin/aicrew member remove --team-name crew --agent builder
bin/aicrew member restore --team-name crew --agent builder
bin/aicrew member end-session --team-name crew --agent builder
bin/aicrew member nudge  --team-name crew --agent builder --note TEXT
bin/aicrew member nudge  --team-name crew --agent builder --note-file PATH|-
```

**Team state.** `state` prints the team's pause and, for each current
member:
- its label, role, and the client and model its agent reported;
- its active session: ID, generation, start, and when aicrewd last heard
  from it (`last_seen_at`) and last saw its wake read the pending list
  (`last_waited_at`);
- its own pause;
- its newest open attempt: ID, state, phase, task, and when it last
  changed (`updated_at`). While the worker has reported it blocked,
  `block` gives the reason and when the block began; `hub_block` is the
  hub's own, when the team's project is no longer granted. The two are
  kept apart (schema 34), and a block reported before schema 34 shows no
  `block` until the next report. While its pull request asks for the
  external review and the reviewer has not picked it up, `review_wait`
  gives the pull request, its head, since when the request has waited
  there, and `overdue: true` once that is 30 minutes or more (the review
  pickup, "The event core");
- its unacknowledged messages;
- its `state`, derived as follows until the runner reports it (B2):
  - `paused`: the team or the member is paused;
  - `unconfirmed`: its active session's token was never used, however long
    ago it entered (CREW-CONTRACT.md, "A session is confirmed by its token");
    the session then carries `unconfirmed: true`;
  - `offline`: no active session, or aicrewd has heard nothing from it for
    30 minutes;
  - `waiting`: its wake read the pending list within the last 15 seconds,
    which the Stop hook's `wait-inbox` does every 3 seconds while it waits;
  - `working`: otherwise.

  What aicrewd heard is kept in memory, so after a restart a session counts
  from its start or resume until its next call. `needs_login` and
  `limit_reached` arrive with the provider profile (A5), the current turn
  with the turn reports (A4), and the runner and host with B2.

**Pause and resume.**
- **What a pause does.** A pause is a scheduler state, not a message that a
  model has to obey. While the team or the member is paused, the member's
  pending read (`GET /v1/crew/inbox/pending`) lists nothing and names the
  pause: `{"pending": [], "paused": {...}}`. So the Stop hook's `wait-inbox`
  starts no turn on a new message, and its keep-alive turn tells the member
  that the operator paused it. aicrewd decides this, so it holds for an agent
  of any release.
- **Where it shows.** The session status (`GET /v1/crew/session`) names the
  pause in force, for the turn loop (A3) to read before a turn.
- **What it leaves alone.** A pause never touches attempts, reservations or
  sessions. A turn already running ends normally and may still read its
  inbox.
- **An offer to a paused worker** is accepted and waits for the resume,
  unless a turn that still runs accepts it.
  The settle's answer says `worker_paused` (CREW-CONTRACT.md, "Attempt
  steps"), and `aicrew-agent step offer` prints it as a sentence in
  `next_action`, with the withdraw command.
- **Resuming.** Messages that arrived during the pause stay in the inbox,
  and the next wake after the resume delivers them.
- **The team and a member.** The team's pause holds every member. A
  member's pause holds that member alone and outlasts a resume of the team.
- **Repeating a call.** Pausing what is paused, or resuming what is not,
  changes nothing: `changed` is false and stderr says so.

**Nudge.**
- `nudge` writes one lifecycle message to the member alone. Its `text` is
  "A note from the operator: " followed by the note, and its `operator`
  carries the note and who sent it. Notes are at most 4 KiB.
- The message wakes the member like any other, once it is not paused. The
  member's rules (`docs/ROLES.md`) say to act on it within the member's role
  and acknowledge it, and that it assigns no task.
- Use it to tell a member something the board does not carry, for example
  that its upgraded agent is installed and it should restart with `run`.

**Naming a member and the team.**
- `--agent` names the member by its agent ID, or by its label when exactly
  one current member has it. The team is named by `--team` or `--team-name`.
- Every route is the operator credential's alone. An unknown team or a
  non-member is `404 not_found`.
- A team route naming a member, a member route naming none, or a resume with
  a reason is `400 invalid_request`.

### Pull requests waiting for the merge: `aicrew merges`

```sh
bin/aicrew merges [--team TEAM]
```

The merge is a human click on the forge, and nothing else told the operator
that a pull request waits for it (`docs/DESIGN-CONTROL-PLANE.md`, section
4.2; increment C3). `aicrew merges` (`GET /v1/admin/merges[?team=ID]`) lists
the attempts whose latest result the team's coordinator reviewed and
accepted, and whose delivery is not confirmed yet, oldest first:
- **Each entry** names the team, the attempt, the task, the worker (agent
  ID and label), the accepted result's sequence and reference (the pull
  request), when it was submitted, and the branch.
- **`pull`** is the pull request as the worker's launcher last observed it
  ("Forge events"): its number, URL, state, head commit, labels, CI
  conclusion and comment count, and when it was seen. It is absent when the
  worker never reported one.
- **What is not listed:** a result only submitted, one sent back for
  rework, and one whose delivery is confirmed or finalized.

aicrewd reads only its own records: no forge call, no merge, no change to
the pull request. The operator credential reads it, and so does an
architect credential (`/arch-merges`), which still reaches no operator
write. A team is named by its ID, since an architect credential cannot
resolve a name through the team routes; without `--team` the list covers
every team.

### The hub's gate check: `aicrew gate`

```sh
bin/aicrew gate [--json] ATTEMPT_ID
```

`aicrew gate` (`GET /v1/admin/gate?attempt=ID`) answers whether the hub's
merge decision holds for an attempt's pull request, and why not when it
does not (`docs/DESIGN-HOST-BOUNDARY.md`, sections 11 and 12; aicrew task
01a2607b-34f3). aicrewd reads every gate itself, and nothing a member's host
reports is an input:
- **The store's gates.** G2, the attempt's accepted result, which must be its
  latest, with the pull request on the attempt's branch in the repository the
  hub binds to the project now, at the head the coordinator's accept named
  ("The accept's head", below); and G13, no stop of the attempt.
- **The forge's gates**, read with the project's forge identity
  (`aicrew forge-identity`): G1 the identity, G3 to G5 the pull request, its
  state and head and its base, G6 the base branch's rule, G11 CI, G12 merge
  rule A and G14 one head across the check. The head H is the one the hub
  reads, never the one a launcher reported.
- **The board's gates**, through the hub's peer reads: G7 the external review
  by the account the project's review gates record names, G8 and G9 the
  internal and architect reviews from the task's review records, and G10 the
  task's typed size. G7 reads the project's review gates record from
  `team.read`, only when its three keys (`status`, `external_review`,
  `external_reviewer`) are all present: a record without one gives no
  status. G10 reads the size from `task.read`, which only a binding of
  one peer credential carries: with the per-operation files, G10 answers
  unknown and says to move the binding. A size other than `XS`, `S`, `M`,
  `L` and `XL` is unknown, shown quoted and cut to 16 characters. Both
  inputs are read by their exact keys, each named once: for G7 every key on
  the path to the record, read once from the team read's answer as sent
  (`team_id`, `projects`, every entry's `project`, then the project's
  `review_gates` with its three keys and `repository`), with the project in
  one entry; for G10 `project`, `task_id` and `size`. A key in another case or Unicode fold
  is absent, and a key named twice leaves the input unread, so the gate is
  unknown.

Each gate answers `pass`, `fail`, `unknown` or `person` with one fixed
sentence. The answer is `merge` only when every gate passes at one head H;
otherwise it is the first of `person`, `unknown` and `fail` that a gate
holds, so a pull request a person merges under merge rule A never reads
`merge`. The command prints the attempt, the pull request and H once, the
answer, then every gate in the order G1 to G14 (`--json` for the document),
and exits 0 on `merge`, 3 on `fail` or `person`, 4 on `unknown`, 1 on a
refusal and 2 on a usage error.

The operator credential reads it, and so does an architect credential. The
credential is checked before the attempt is looked up, so an unknown attempt
is `404 not_found` only to a caller that may read it. One check makes a
bounded number of forge reads within 12 seconds; a read the bound ends is
unknown. Nothing is written to the forge, the store or the board.

### The accept's head

The coordinator's accept names the full commit SHA it reviewed: the review
step's body is `{"result_seq": N, "decision": "accept", "head": SHA}`
(CREW-CONTRACT.md, "Review"; aicrew task 01a2781e-7386). Before the store
step, aicrewd reads the attempt's pull request with the project's forge
identity and compares its head with the named one:
- A head that is absent, or not 40 or 64 lower-case hexadecimal digits, is
  refused `400 invalid_request` before any read. A rework that names a head
  is refused the same way.
- The same head: the accept is recorded with it, also for a pull request a
  person already merged at that head.
- Another head, a closed pull request, or none known for the attempt:
  `409 accept_refused`, with a sentence that names it.
- The forge refuses or does not answer, gives no full head, or the
  project's identity cannot be used: `503 forge_unavailable`.
- A project with **no** forge identity set: the accept is recorded with no
  head, and the answer's `note` says that the head was not checked.

Nothing is recorded on a refusal. The store keeps the head in
`attempts.accepted_head` (store schema 42, one-way: an older aicrewd refuses
the store). A rework or a stop forgets it with the accept, and a re-accept
replaces it. G2 then fails while the pull request is at another head than
the accepted one, and answers `person` for an accept with no head, one
recorded before schema 42 or while the project had no forge identity, once
the project has one. While it has none, G1 answers `person` and G2 stays
`unknown`: the check reads no pull request without an identity.

A head pushed between aicrewd's read and the store step is recorded as
accepted at the head the coordinator reviewed, never at the pushed one, so
the next gate check fails G2. A replay of an accept after the head moved
answers the 409; the record stands.

**Upgrade order: the hub first, then the members.** An older aicrewd
decodes the review body strictly and refuses the `head` field, so a member
upgraded first cannot accept until the hub is upgraded. A member of an older
release against the new hub sends no head, and its accept is refused with
the sentence that asks for one; its coordinator can accept again with
`head`, also before its home is upgraded, since the launcher forwards the
step's body as it is.

### The team's state from the architect seat: `aicrew status`

```sh
bin/aicrew status [--team TEAM]
```

The operator sees the crew's members, who work in their own sessions,
through the architect seat. `aicrew status`
(`GET /v1/admin/team-states[?team=ID]`) lists each team's state, as
`aicrew team state` prints it ("Team state, pause and nudge", above), for
every team (at most 100, by name) or for the one named:
- **What it adds.** Each open attempt's `updated_at` and
  `handoff_updated_at` (when its worker last pushed its handoff, absent
  when it has none), and `stalled: true` on a member that looks stalled.
- **Stalled.** A member is stalled when it is working or waiting, has an
  open attempt, and that attempt has not changed for over an hour (twice
  the working window). A paused or offline member is never stalled, since
  its state already says why it does nothing. Nor is one whose attempt
  waits on someone else through a channel of its own: an accepted result
  waits for the human merge (`aicrew merges`), a blocked one for an
  escalation's answer, and a finalized one is done.
- **Who reads it.** The operator credential reads it, and so does an
  architect credential (`/arch-status`). The architect credential still
  reaches no pause, resume or nudge, and not `GET /v1/admin/team/state`.
- **Naming the team.** A team is named by its ID, as for the merges.

### An attempt's handoff: `aicrew attempts handoff`

```sh
bin/aicrew attempts handoff --id ATTEMPT [--json]
```

The worker's launcher pushes its session doc to its attempt after each turn
(CREW-CONTRACT, "The attempt's handoff"), so the doc says what the worker
recorded: its decisions, what it verified, and its next step. The operator
reads it with `aicrew attempts handoff` (`GET /v1/admin/attempt/handoff?id=ID`),
for instance before deciding on a stalled or blocked attempt; the team
state's `handoff_updated_at` says whether there is one.
- **Who reads it.** The operator credential, and an architect credential.
- **Any state.** The doc is kept after the attempt closes, and reads the
  same.
- **The print.** The header names the attempt, its team and the push time;
  the doc follows. The text is the worker's, redacted and bounded by its
  launcher only, so the plain print removes terminal escapes and control
  characters other than newline and tab. `--json` prints aicrewd's answer
  as it is.
- **None.** An attempt without a handoff prints that it has none.

## The hub's forge identities: `aicrew forge-identity`

A project's forge identity is the account or GitHub App that aicrewd's own
forge reads use for that project: one per aimem project ID. The operator
sets, replaces, removes and shows it; no member, coordinator, architect or
peer credential reaches these routes.

```sh
bin/aicrew forge-identity set --project PROJECT --forge gitea --host git.example.org \
  --kind token --account crew-bot --secret-file FILE
bin/aicrew forge-identity set --project PROJECT --forge github --host github.com \
  --kind github-app --app-id N --installation-id N --secret-file KEY.pem
bin/aicrew forge-identity show [--project PROJECT]
bin/aicrew forge-identity remove --project PROJECT
```

- **The secret** is a token, or a GitHub App's private key in PEM (RSA of
  2048 bits or more). It is read from an owner-only file, or from standard
  input with `--secret-file -` when that is a pipe; a terminal, or a file
  redirected to standard input, is refused (give the file with
  `--secret-file PATH`, where it is checked), and there is no argument form.
  A token is at most 8 KiB, a key at most 12 KiB.
- **Where it is kept.** aicrewd keeps the public parts (forge, host, kind,
  account or app and installation IDs, generation, when and by whom it was
  set) in its store, and the secret in a file of
  `forge-identities/` beside the store (`~/aicrew/lib/forge-identities/`
  under the installer), private to the service user. The secret is never in
  the store, its audit, the upgrade's store copies, a log or an answer.
  `show` reports whether the file is `present`, `missing` or
  `not private`, never its content or path. `remove` deletes the project's
  file; removing the hub's directory removes them all. When a set or a
  remove is made but the replaced or removed file could not be deleted,
  the command prints so on standard error and exits 1: the change stands,
  the file is removed at aicrewd's next start, and running the command
  again does no harm.
  Keep one aicrewd store per directory: each start removes the secret files
  its own store does not name, so two stores in one directory would remove
  each other's.
- **Use.** For a GitHub App, each use signs a JSON Web Token with the key
  and exchanges it for an installation token used for that one check;
  nothing is cached. Any identity that gives no token (none set, another
  host, its file missing or not private, a key the forge refuses, the forge
  unreachable) is "unknown" to its caller, never another credential.
- **After restoring a store backup or a rollback,** set each project's
  forge identity again: a restored store names secret files that a later
  set or remove deleted, and those identities answer "unknown" until set.

## Invitations

An invitation lets one agent join a team, or link or rebind an agent record
(`docs/ONBOARDING-CONTRACT.md`). The operator manages them with `aicrew`,
while `aicrewd` runs.

```sh
bin/aicrew invitation issue  --team-name crew --role worker --hub HUB_ID --label builder --expect-user AIMEM_USER_ID --output invite.code
bin/aicrew invitation issue  --team TEAM --role worker --hub HUB_ID --purpose link --agent AGENT --output invite.code
bin/aicrew invitation issue  --team TEAM --role worker --hub HUB_ID --purpose rebind --agent AGENT --expect-user AIMEM_USER_ID --output invite.code
bin/aicrew invitation list   [--team TEAM | --team-name NAME]
bin/aicrew invitation revoke --id INVITATION
```

- The code is generated by `aicrewd`, answered once and never kept: the
  store holds only its digest.
  `issue` writes it only where `--output` names ("Secrets the client
  writes", above), never to a terminal, and refuses without `--output`
  before issuing anything. If it cannot be written, the invitation just
  issued is revoked. The invitation's metadata names its team by ID and
  name.
- The code is never an argument. Give it privately to the person running
  the agent, who enters it at the client's hidden prompt.
- `--purpose` is `join` (the default; names the new agent's `--label`),
  `link` or `rebind` (each names the `--agent`).
  - `--expect-user` pins the aimem user the proof must name. It is required
    for `rebind`. For `join` and `link` it is optional, and `issue` warns
    without it: anyone holding the code and an aimem credential for the hub
    could redeem it.
- `--expires` sets the lifetime: 24 hours by default, at most 72.
- `list` shows metadata only (state, attempts, expiry), never a code.
  `revoke` ends an invitation that is not yet redeemed. Undoing a redeemed
  one means removing the membership.

## The architect directory: `aicrew architect init`

The architect is the operator's own interactive Claude Code session, which
plans with the operator and writes epics and tasks to the aimem board
(`docs/DESIGN-CONTROL-PLANE.md`, section 7). It is not an agent home:
- no aicrew membership or team session;
- no forge credential, and no Stop hook;
- the control plane does not run it.

`aicrew architect init` writes its directory. It calls no service. A
team's bring-up makes it in docs/BRING-UP.md, step 8; this section is the
directory's reference.

```sh
bin/aicrew architect init --dir ~/aicrew/architect --project PROJECT [--project PROJECT ...] [--hub HUB] \
    [--url URL --tls-trust-mode MODE --tls-trust-value VALUE]
cd ~/aicrew/architect && claude
```

**The managed files.** A rerun follows the agent home's rule: a managed file
is updated only while it is unchanged since its last managed write, and
otherwise the new version is written beside it as `<file>.aicrew-new`. The
command then exits 1 and names the merge to do.
- `AGENTS.md` and `CLAUDE.md` point to `docs/ARCHITECT.md`.
- `docs/ARCHITECT.md` is the guidance:
  - planning with the operator, from goal to epic to tasks;
  - how a task is written so that a worker can take it, including the kind
    of work and the capability it needs;
  - what READY means. A task moves to READY only on the operator's word.
  - how escalations are read and answered;
  - the limits.

  It lists the projects, and the session names the project on every task
  call.
- The commands:
  - `/arch-plan` plans a goal into an epic and tasks;
  - `/arch-task` writes one task;
  - `/arch-ready` checks a task against READY, and moves it on the
    operator's word;
  - `/arch-escalations` lists the coordinator's open escalations with
    `aicrew escalations list --open`, and answers on the operator's word
    (below). Without a connection, it reads them from the tasks' comments
    headed `[escalation.request ID]`; while the worker holds the task, the
    coordinator's comment waits for the hold, so this fallback shows such a
    request only after the delivery. It also makes sure that
    `aicrew escalations wait` runs.
  - `/arch-merges` says in words which pull requests wait for the
    operator's merge, with `aicrew merges` ("Pull requests waiting for the
    merge", below). It never merges and never changes a pull request.
  - `/arch-status` says in words what each member is doing, with
    `aicrew status` ("The team's state from the architect seat", above),
    and points out a member that looks stalled. It never pauses, resumes
    or nudges.
- An escalation need not wait for this session: the operator can answer
  it from the operator's own command line, outside any session ("The
  operator's own command line", under the escalations). The record then
  names `operator:aicrew-operator`, not this directory's credential, and the
  operator pastes the mirror that `answer` prints.
- `.claude/settings.json` denies the session the directory's `creds/`,
  through the Read and Edit tools and in Bash or PowerShell command text,
  with the limit `docs/WORKSPACE.md` states. `creds/` is created
  owner-only, for the architect credential (`creds/aicrew.architect`,
  below).
- `.mcp.json` has one `aimem` entry, which names no `AIMEM_*` variable. So
  the session uses the user's own aimem installation, in personal mode, as
  the human's own aimem user.

**Written once, never changed:**
- `docs/NOTES.md`, the session's own notes;
- `.aimem.json`, aimem's binding of the directory to the first project and,
  with `--hub`, to that hub. If your aimem installation needs more for this
  directory, such as a task credential's name, add it there as aimem
  documents it.

**The record.** `architect.json` records the projects, the hub and the
managed files' digests. A directory recorded with another layout is
refused, never migrated.

**The escalation commands.** With `--url`, `--tls-trust-mode` and
`--tls-trust-value`, init writes them into the managed settings' `env`,
with `AICREW_OPERATOR_TOKEN_FILE` naming `creds/aicrew.architect`. The
session's `aicrew escalations` commands then connect with no flags, and
never name the credential's path in a command, where the deny rules would
stop them. docs/BRING-UP.md, step 8 ("The team's architect"), puts the
credential there: issued straight into the directory where the operator
credential is, or issued to a file on aicrewd's host and carried to the
directory on another machine, with each line's check. The credential's
commands are:

```sh
bin/aicrew architect credential issue  --label LABEL --output PATH|-
bin/aicrew architect credential list
bin/aicrew architect credential revoke --id ID
```

`--output` creates a new owner-only file and refuses one that exists; `-`
writes to a pipe and refuses a terminal.

An architect credential reads and answers escalations and reads the
merges list (`aicrew merges`) and the team states (`aicrew status`), and
nothing else, so the full operator token
never enters an AI session. It lives 90 days.

**Being told of an escalation.** With the connection, init also writes:
- `AICREW_ESCALATIONS_SEEN` into the settings' `env`, naming
  `state/escalations-seen.json` in the directory;
- a `SessionStart` hook that runs `aicrew escalations list --open`. Every
  open escalation, up to the list's bound, is then in the session's first
  context.

Without `--url`, init writes neither.

`docs/ARCHITECT.md` tells the session to keep `aicrew escalations wait`
running as a background command:
- When the wait returns, the session reads each escalation with `show`,
  tells the operator, and answers only on the operator's word.
- It then starts the wait again.

**A wait left behind.** The client leaves a background command running
when a session ends, so a directory can have two waits:
- **The newest takes over.** A wait takes the seen set over as it starts,
  by writing its own owner mark into it.
- **An older wait ends.** On its next read it finds another owner. It then
  ends with exit 3, records nothing and prints nothing, so it never takes
  an escalation from the session that is there.
- **With no new wait started,** the one left behind keeps reading. At the
  next new escalation it records it and returns to nobody. The next
  session's start hook still lists that escalation, because the hook lists
  every open escalation, seen or not.

An existing directory gets the hook and the texts by running init again,
with the same flags. A settings file a person changed is kept, and the new
version is written beside it as `.claude/settings.json.aicrew-new` to
merge. Personal settings belong in `.claude/settings.local.json`, which
init never writes.

**The smoke** with real Claude Code is
`go test -tags realclaude -run TestRealClaudeArchitectIsTold ./cmd/aicrew`,
with a logged-in `claude` on PATH:
- **The setup:** a disposable directory from the built `aicrew architect
  init --url`, and a stand-in for the list and show routes in the test.
- **What it shows:** the session starts the wait in the background and
  goes idle. An escalation raised then is told and shown with no further
  input, and nothing answers it.
- **At the end:** the session stops its wait before its input closes, so
  no wait is left running after the test.
- **Keeping the log:** `AICREW_SMOKE_KEEP=FILE` keeps the session's event
  stream.

**First start.** The first `claude` in the directory asks to trust it and
to approve its `aimem` MCP server, and each aimem tool asks once for
permission: the operator answers, as for any session.

## Running aicrew-agent

`aicrew-agent` is an agent's client. It opens no store and needs no operator
authority: it proves the agent's aimem identity and keeps the agent's team
session through `aicrewd`'s client session API (`docs/CREW-CONTRACT.md`,
"Client session API").

### Starting a member

After `join` reports the home `ready`, the member is started with one
command, from a terminal, as the member's user:

```sh
aicrew-agent run --client claude --home HOME
```

`--client` is the client the home was joined for (`claude` or `opencode`).
The launcher enters the team session, starts the client in the home and
keeps the session while the client runs ("Running aicrew-agent" below). It
is the command `join` prints and the home's `docs/START.md` names.

A command that aicrew-agent prints with a home in it quotes the home for
the shell of the host that prints it, when the home needs quoting: a POSIX
shell on Linux and macOS, PowerShell on Windows. On Windows such a line is
for PowerShell, not cmd. A home without a space or a shell character prints
bare and works in both. A line that holds a placeholder, such as `FILE`,
names its subcommand and the home apart instead.
`aicrew-agent session start` is not a way to start a member: it holds the
session with no client, and says so.

A home in `turns` mode (`join --wake turns`, "The turn loop" below) runs
without a terminal, as a service of the member's account:

```sh
aicrew-agent service install --home HOME
```

`join` runs it itself for a ready home in `turns` mode, so the member is
already running when `join` ends, and says so; `join --no-service` or
`AICREW_NO_SERVICE=1` leaves it out, and `join` then prints this command.
A home run without the service needs a supervisor of its own that does
what the service does: it starts `aicrew-agent serve` again after a
failure and leaves it stopped after exit 0 or exit 2. serve exits 1 when,
for example, the hub stays unreachable at a session refresh for longer
than the old handle lives, at most 60 seconds (the pilot simulation's case
F8-long). A running turn ends with it, and the next start resumes the
session.

serve does not exit while its member is kept out of the team. It checks the
turn model once, then repeats the entry step in the same process until aicrewd
takes the entry (`internal/agent/entrywait.go`). The wait doubles from 10
seconds: up to 5 minutes after a final refusal, whatever its code, and up to 1
minute when aimem gives no proof or the entry used up its challenges. A failure
before the entry step or after aicrewd took the entry ends the process as
before. A stop (SIGTERM or an interrupt) before the member is in session ends
serve with exit 0. When aicrewd had just taken the entry, serve leaves the
session first and exits as after a later stop: 0, 3 when open work keeps the
session, 1 when the leave failed. A session whose answer the stop cut off, and
one that the home records and serve did not get to resume, stay at aicrewd
with exit 0: the next start replaces the first and resumes the second. A stop
during the model check is read once the check has ended; exit 2 for a model
that is not served comes first. `aicrew-agent run` does not wait: a refusal
ends it with exit 1.

A running turn survives a shorter outage when a verification that started
while the old handle lived succeeds (case F8-short). aicrewd has issued the
new handle, but aimem cannot verify it with the hub, so the launcher tries
the same handle again, 10 seconds after each failed try. It does so only
when more than 10 seconds of the old handle's life are left at the failure;
otherwise that try was the last. An outage that ends after the last try
costs the turn, even if the old handle still lives. When each try fails at
once, the tries start at about 0, 10, 20, 30, 40 and 50 seconds, so a hub
that returns after 55 seconds is too late.

Each failed try is one line in the launcher's log, "the hub could not
verify the new handle", and the try that succeeds is "the hub verified the
new handle". The launcher does not try again when the hub refuses the
handle, or when aimem gives a reason that the launcher does not know as an
outage.

### The member's service: `aicrew-agent service`

A member started in a terminal lives as long as the window. Its service
outlives the window, and starts again at the next login and after a
failure:

```sh
aicrew-agent service install|uninstall|start|stop|restart|status (--home HOME | --all) [--json]
```

- **One service per home**, named `aicrew-member-<label>-<8 hex digits of
  the home path's hash>`. It runs `aicrew-agent serve --home HOME --log
  HOME/logs/serve.log` under the member's own account, with no elevation:
  - **Linux:** a systemd user unit,
    `~/.config/systemd/user/<name>.service`, enabled for the user's login.
    It restarts the serve after a failure, but not after a refusal (exit
    2). The unit carries the `PATH` `install` ran with, on which the serve
    finds `claude` and `aimem`; rerun `install` after it changes. **The user
    manager stops at the last logout** unless lingering is on;
    `install` notes when it is off. To keep the member running without a
    login, as the hub's service does: `loginctl enable-linger USER`.
  - **macOS:** a launchd agent,
    `~/Library/LaunchAgents/io.github.blackvs.aicrew.<name>.plist`, loaded
    in the user's login session (`gui/UID`), with the same `PATH`. Without
    a login session (an ssh login with nobody at the console) it is
    written, and loads at the next login.
  - **Windows:** a logon task, `\aicrew\<name>`, registered from its
    definition in `%APPDATA%\aicrew\tasks\<name>.xml`. It runs
    `conhost.exe --headless` around the serve, so no window opens, with
    the member's interactive token and no elevation, and never twice at
    once.
- **The verbs.** `install` writes and registers the service and starts it;
  rerun, it rewrites the definition from the current binary and `PATH`,
  which a running service takes at its next start (`restart` applies it
  now). `start` does the same for an installed service. `stop` stops it and
  registers it not to start at a login or a boot, so it stays stopped until a
  person runs `start`, `restart` or `install`; when that could not be
  confirmed, the command fails and says so. `restart` stops it and starts it
  again. `uninstall` stops and removes it. `status` says `running` (with the
  serve's process ID), `stopped`, `not installed`, or `started by hand`.
  `--all` acts on every home with a service, as listed in the user's registry
  (`<user config directory>/aicrew/services.json`).
- **One serve per home.** `serve` holds `state/serve.lock` for its whole
  life and records its process ID in `state/serve.pid`. A second `serve`
  of the same home, from a terminal or a service, is refused (exit 2), so
  two never fence each other's session.
- **A serve started by hand** is reported, never duplicated: `install` and
  `start` refuse while one runs and the service does not, and say to stop
  it (Ctrl-C in its terminal) and then run `aicrew-agent service start
  --home HOME`. `stop` leaves it running.
- **Stopping.** systemd and launchd send the serve SIGTERM, which stops a
  running turn, records it, and leaves the session. Ending a Windows task
  ends only its `conhost`, so `stop` then ends the serve's own process, by
  the ID the serve recorded while it holds the lock, never by name. That
  ends the process without leaving the session; the next start resumes it
  with a new proof, and records a turn it found running as `interrupted`.
- **`check`** reports the home's service: `service: NAME: STATE (MANAGER)`,
  with a `to do:` line when a home in `turns` mode has none, a stopped one,
  or a serve started by hand, except when the report is `entry_refused`. A
  `stop-hook` home uses none.
- **Upgrades.** The member one-liner stops every registered home's service
  before it swaps the binaries, and starts them again after
  ("Installing and upgrading" below).

### Installing and upgrading: `boot.sh` and `boot.ps1`

To bring up a team's members on hosts of their own, from an empty host to a
running member, follow [BRING-UP.md](BRING-UP.md).

On a member's machine, `aicrew-agent` and the operator CLI `aicrew` are
installed and upgraded with the release's one-liner, from any directory,
as the member's own user. The operator's machine uses the same one-liner:
`aicrew architect init`, `aicrew architect credential` and
`aicrew escalations` run there.

- Linux and macOS:

  ```sh
  curl -fsSL https://raw.githubusercontent.com/BlackVS/aicrew/v0.13.0/boot.sh | bash
  ```

- Windows, in a PowerShell window that is already open:

  ```powershell
  irm https://raw.githubusercontent.com/BlackVS/aicrew/v0.13.0/boot.ps1 | iex
  ```

  From cmd, or from the Run dialog (Win+R):

  ```bat
  powershell -NoProfile -ExecutionPolicy Bypass -Command "irm https://raw.githubusercontent.com/BlackVS/aicrew/v0.13.0/boot.ps1 | iex"
  ```

  The second form starts a new `powershell.exe`. Typed into a PowerShell
  window that is already open, a host policy may refuse it
  (`Program 'powershell.exe' failed to run: Access is denied`), so use
  the first form there.

It replaces copying the binary by hand. Each script installs the release it
pins (`RELEASE=` or `$release`), which is the release of the tag it is
fetched from:
- it downloads `aicrew-agent` and `aicrew` for the platform, and refuses
  them unless each one's SHA-256 is listed in the release's `SHA256SUMS`.
  Both are checked before either is installed, so a mismatch installs
  neither. In a closed network it reads them from an aiforge export
  instead ("Installing in a closed network", below);
- it installs them as `~/.local/bin/aicrew-agent` and `~/.local/bin/aicrew`
  on Linux and macOS, or as `aicrew-agent.exe` and `aicrew.exe` in
  `%LOCALAPPDATA%\aicrew\bin` on Windows, where the directory is added
  to the user's `PATH` when it is missing;
- a binary that already reports the release is left alone, and the
  script says it is current. An older one is replaced, and both versions
  are printed;
- on Windows a running binary (a launcher or a Stop hook) keeps its file:
  the old file is renamed aside to `<name>.exe.old-<UTC time>`, and a
  later run removes it.

`aicrew-agent check` reports the `aicrew` beside it (`operator_cli` in
`--json`): the same release, another release, or none, with a notice for
the last two. A member does not need `aicrew`, so it never blocks.

The one-liner installs the binaries and nothing else. It creates no agent
home, does not join, touches no client settings, and writes no file outside
the bin directory, whatever directory it runs from. `join` writes the
home's Stop hook with the absolute path of the `aicrew-agent` that ran it.
So after a first install, or after moving from a copied binary, run
`aicrew-agent join --home HOME` again for each home, so its hook names the
installed binary. Upgrades keep the path, and the hooks keep working.

**The members' services: stop, swap, start.** When the one-liner replaces
`aicrew-agent`, the new binary, still in the temporary directory after its
checksum passed, runs `aicrew-agent service stop --all --upgrade` before the
swap: it stops only the services that run, and flags each in the service
registry as stopped for the upgrade. The installed binary runs
`aicrew-agent service start --all --upgrade` after the swap: it starts the
flagged services again, unless a person stopped one since, and rewrites the
definition of each one it starts with the installed path. A service that
was not running, one a person stopped with `aicrew-agent service stop`
included, stays stopped. The script prints the services it stopped and the
ones it started. A flag is cleared only once its service has started, so it
outlives a run interrupted anywhere between the stop and the end of the
start. A flagged service the start finds already running (a run interrupted
after its start, or a stop that failed) is left as it is, its flag is
cleared, and it is not listed. A systemd unit still on its way down (a stop
ended before the unit stopped) is not running in that sense: the start
waits for the stop to finish, starts it, and lists it. A systemd state that
could not be read (`systemctl --user` without the user bus, as over ssh
with no login session) is an error, not "not running": the stop does not
stop that service, says that it runs the previous binary until it is
restarted, and exits 1, and the script warns and goes on with the swap.
`service status`, `stop`, `restart` and `uninstall` report the same error.
A person's stop keeps the mark it writes first, and its rerun completes
it. A stop or restart that had already acted says what it left: a stopped
service whose hold could not be confirmed (it may start again at the next
boot or login), or one not started again. Each names the subcommand to run
and the home apart, not a command line. A command whose own action was
done can still report the error of the read after it. The start runs at the end of every run, whatever happened: after a
failed download or swap, and also when both binaries are already current,
so the next run starts what an interrupted one stopped. With no flagged
service it starts nothing. It also holds again every service a person
stopped, in case that person's stop was interrupted before its own hold. On
a Mac with no login session, launchd cannot load an agent now: the start
leaves it enabled for the next login, clears its flag, does not list it as
started, and names it in a line of its own. A machine with no service, or
`AICREW_NO_SERVICE=1`, is left alone. A swap that fails starts them again on the binary that
stayed. Where that binary is older than the
`--upgrade` form, it refuses that form with a usage error, and the script
starts each home the stop printed with `aicrew-agent service start --home
HOME`, which every release knows; such a binary has no person's stop
marked.

Knobs:
- `AICREW_BIN_DIR`: another bin directory, for example to upgrade a binary
  where it already is;
- `AICREW_BASE`: install from an aiforge export ("Installing in a closed
  network", below);
- `AICREW_VERSION`: another release than the pinned one;
- `AICREW_REPO`: a fork;
- `AICREW_NO_SERVICE=1`: leave the members' services alone;
- `AICREW_PREBUILT_DIR` (`boot.sh` only): a directory holding
  `aicrew-agent` and `aicrew` to install instead of downloading. Nothing is
  downloaded, and curl is not needed. A `SHA256SUMS` in the directory, when
  present, is checked as a release's is, by the binary's name or its
  release asset name; without one the binaries are installed as they are.
  An installed binary that is the same file (by hash) is current; a
  prebuilt binary is never run before its checksum is checked.

`internal/installer` checks both pins and the documented one-liners against
the CHANGELOG, and runs both scripts' install step against a local release:
a fresh install of both binaries, the same release, a refused hash for
either binary (installing neither), and an upgrade while the old agent is
running. The release check refuses a tag either script does
not pin.

### Installing in a closed network: `AICREW_BASE`

A closed network installs from an aiforge export instead of github.com:
one directory that aiskills' `aiforge-export` writes on a connected
machine, copied into the network or served from an internal https server
(docs/DESIGN-INSTANCE-BOUNDARY.md, D4). The export's `README.txt` prints
the commands below with its tags filled in.

The layout, format 1:
- `<base>/MANIFEST`: the line `aiforge-export 1`, then one `<product> <tag>`
  line per product (`aimem`, `aicrew`, `aiskills`). An installer reads its
  own product's line and ignores the others, and stops on any other format
  number.
- `<base>/aicrew/<tag>/`: the release's assets under their published names,
  unchanged, with the release's own `SHA256SUMS`. From the first release
  after 0.10.0 these include the three installers, `boot.sh`, `boot.ps1`
  and `install-aicrewd.sh`. 0.10.0 and earlier releases do not publish
  them, so they cannot be installed from an export (the export script
  refuses them).

`AICREW_BASE` names the base: an absolute directory, on Windows also a
drive path or a `\\host\share` path, or an `https://` URL. Plain http and a
relative path are refused. With a base:
- the release is the one `MANIFEST` names; an explicit `AICREW_VERSION`
  wins, and then `MANIFEST` is not read;
- every file the installer reads comes from `<base>/aicrew/<tag>/` and is
  checked against that directory's `SHA256SUMS` on its whole name before
  it is used. A missing file is reported with its path as an incomplete
  export, a mismatch with both hashes, and nothing is installed;
- no other host is contacted, no forge URL is printed, and `AICREW_REPO`
  is not read. `AICREW_BASE` and `AICREW_PREBUILT_DIR` together are refused.

From a directory, run the installer in place:

```sh
AICREW_BASE=/media/aiforge-export bash /media/aiforge-export/aicrew/<tag>/boot.sh
# on the hub host, as root:
AICREW_BASE=/media/aiforge-export bash /media/aiforge-export/aicrew/<tag>/install-aicrewd.sh
```

From an internal https server, pipe it from the server as the connected
one-liner does:

```sh
curl -fsSL https://files.example.com/aiforge/aicrew/<tag>/boot.sh | AICREW_BASE=https://files.example.com/aiforge bash
curl -fsSL https://files.example.com/aiforge/aicrew/<tag>/install-aicrewd.sh | AICREW_BASE=https://files.example.com/aiforge bash
```

On Windows, from a directory or a share, copy `boot.ps1` to a local folder
and run the copy. Windows PowerShell refuses an unsigned script read
straight from a share named by a dotted host name or an address under
`RemoteSigned`. The copy is made inside the `try` with
`-ErrorAction Stop`, so a failed copy never runs one an earlier run left
behind, and the `finally` removes the variable and the copy:

```powershell
$env:AICREW_BASE = '\\files\aiforge-export'
$boot = Join-Path $env:TEMP 'aicrew-boot.ps1'
try {
  Copy-Item -LiteralPath "$env:AICREW_BASE\aicrew\<tag>\boot.ps1" -Destination $boot -ErrorAction Stop
  powershell -NoProfile -ExecutionPolicy RemoteSigned -File $boot
} finally { Remove-Item Env:AICREW_BASE; Remove-Item $boot -ErrorAction SilentlyContinue }
```

From an https server, in an open PowerShell window:

```powershell
$env:AICREW_BASE = 'https://files.example.com/aiforge'
irm https://files.example.com/aiforge/aicrew/<tag>/boot.ps1 | iex
Remove-Item Env:AICREW_BASE
```

**Join with the base set.** The forms above set `AICREW_BASE` for the
installer only, and the Windows forms remove it. Run `aicrew-agent join`
for each member home with `AICREW_BASE` set to the same export: the join
records it as `export_base` in agent.json, and `aicrew-agent check` then
gives aimem's export form, with no forge host, when it tells a member to
install aimem ("The instructions of a blocked report", under the check).
A join without it records nothing and keeps a base recorded earlier;
then the check's line for a missing aimem is the connected form at the
tested tag with one sentence that a closed network installs from its
export. An `AICREW_BASE` in the check's own environment overrides the
recorded one.

```sh
AICREW_BASE=/media/aiforge-export aicrew-agent join --home ~/aicrew/agents/builder
```

An https export behind a private CA needs that CA trusted where the
installer runs: the system store on Linux, which curl reads, and the
machine's Trusted Root store on Windows, which PowerShell reads.

**Downloads stay on https.** Every https download, from github.com or from
an https base, follows redirects only to https: curl runs with
`--proto =https --proto-redir =https`, and `boot.ps1` follows each redirect
itself, one hop at a time, refusing a hop that is not https. Windows
PowerShell 5.1 would otherwise follow a redirect from https to http and
download over http (observed by aimem; PowerShell 7 refuses one).

**A cut download runs nothing.** `boot.sh` and `install-aicrewd.sh` run
from `main`, called on their last line; `boot.ps1` is one script block
closed on its last line, which a cut download leaves unparsed.

**Releases before the installers were assets.** The installers read only
`SHA256SUMS` and the binaries, which every release since 0.1.0 publishes,
so a connected install of an older release is unchanged: its own
one-liner at its tag, or the current script with `AICREW_VERSION`.

`internal/installer` runs each installer against a temporary export, from
a directory and from a local https server: the release `MANIFEST` names, an
explicit version, a missing file, a mismatch, a file listed only under a
longer name, a missing or unknown `MANIFEST`, plain http and a relative
base. With a directory it checks that no host is contacted (a `curl` that
records being run) and no forge URL is printed. Over https it follows a
relative https redirect and refuses one to http with nothing requested
over http. It also runs every line prefix of the two shell scripts under
`bash -x` and checks that it runs nothing, and parses every line prefix
of `boot.ps1`.

For development, build it from source:

```sh
CGO_ENABLED=0 go build -o bin/aicrew-agent ./cmd/aicrew-agent
bin/aicrew-agent run --client claude --home ~/aicrew/agents/builder
bin/aicrew-agent session start  --home ~/aicrew/agents/builder   # the session only, no client
bin/aicrew-agent session status --home ~/aicrew/agents/builder
bin/aicrew-agent session leave  --home ~/aicrew/agents/builder
bin/aicrew-agent step pending   # from the client run started ("Driving steps")
bin/aicrew-agent inbox          # likewise ("Reading the inbox")
```

It reads the `aicrew` section of the agent home's `agent.json`, which holds
no secret; other sections belong to onboarding:

```json
"aicrew": {
  "url": "https://aicrew.example:8443",
  "tls_trust_mode": "ca_dns",
  "tls_trust_value": "aicrew.example",
  "agent_id": "01a0...",
  "team_id": "01a0...",
  "aimem_command": "aimem",
  "aimem_hub": "main",
  "client_command": "claude"
}
```

- `run --client claude|opencode` does what `session start` does, then
  starts the client (from `PATH`, or `client_command` in the `aicrew`
  section) as its child in the agent home, with `AIMEM_TEAM_SESSION` set in
  that child's environment only; arguments after `--` go to the client.
- **The client's PATH.** `run`, each turn of `serve`, and every `check`
  probe put the directory of the running `aicrew-agent` first on the
  client's `PATH`, ahead of the inherited entries, which stay as they were.
  The guidance has a member run `aicrew-agent` by name, and the user's
  `PATH` need not hold the installed one, or may hold another. A `PATH`
  that already starts with that directory is left alone. On Windows the
  variable keeps its name (`Path` or `PATH`). The user's shell and profile
  do not change.
- **The first turn.** For Claude Code, `run` passes a first instruction as
  the client's initial prompt, ahead of the arguments after `--`. The
  member's first turn then needs no typed message: it reads
  `docs/START.md` and `docs/ROLES.md`, runs `aicrew-agent inbox`, says in
  one short message what it will do, and acts within its role.
  - The instruction names only those files and `aicrew-agent inbox`: no
    secret, handle or ID.
  - After that turn, the Stop hook ("Waking a member") wakes it on its
    inbox.
  - `--no-start` turns the instruction off. Use it for debugging, when you
    pass the client your own prompt after `--` (for example `-- -p "..."`),
    or when `client_command` is not Claude Code itself (the real-aimem
    harness runs `/bin/sleep` as a stand-in client).
  - OpenCode starts without one: its first argument is a project directory.
- When the client exits, it leaves and closes aimem's binding, exiting with
  the client's code (128 plus the signal if a signal ended it), or 3 if
  open work kept the session. Before the client starts, Ctrl-C or SIGTERM
  stops the startup, including its retries, and leaves any session it
  entered; the client then never starts, and one that races the client's
  start stops it at once. Once the client runs, the launcher
  does not exit on Ctrl-C, which the terminal delivers to the client;
  SIGTERM is forwarded to the client, which is killed if still running
  10 s later. A killed launcher takes the client with it on Linux
  (parent-death signal) and Windows (job object); on macOS the client keeps
  running without team access once its handle expires, within 15 minutes,
  and the next `run` resumes the session.
- `session start` enters the team, or resumes the session a previous run
  recorded, binds aimem to it with `aimem team-session open` (or `refresh`
  when aimem already holds the session's file), prints
  `AIMEM_TEAM_SESSION=<path>`, and keeps the session until interrupted: it
  refreshes the handle when a third of its life remains (never later than
  90 s before it expires), tries again every 10 seconds, for at most 60
  seconds, when the hub cannot be reached to verify the new handle, and
  resumes with a new proof 10 minutes before
  the session token's 8-hour ceiling. On SIGINT or SIGTERM it leaves, then
  runs `aimem team-session close`; a second interrupt stops it at once, and
  the next `start` resumes the session.
- `session status` shows the recorded session, the member's role, aimem's
  binding and the team's projects as the launcher last read them
  (`state/team.json`, WORKSPACE.md "Initial guidance"). It shows no secret
  and does not call `aicrewd`. Inside a client that `run` started, `--home`
  defaults to the launcher's home.
- `session leave` proves afresh and resumes the recorded session, which
  fences any client still holding it, then leaves. It never enters the
  team: if the recorded session has already ended, it only closes aimem's
  binding of it and clears the record.
- Inside a client that `run` started (both `AIMEM_TEAM_SESSION` and
  `AICREW_AGENT_HOME` are set), `session start`, `session leave` and `run`
  refuse with exit 2 before reading the home, and name `aicrew-agent inbox`
  as the next action. The launcher holds that session, and a new proof would
  resume it under a new generation and fence the launcher's token, cutting
  the client off from its inbox and steps. `session status`, `inbox`, `step`
  and `check` work there. To restart the session, exit the client and `run`
  again from a terminal.
- A proof that aicrewd refuses while its challenge is still valid (the
  receipt lives only 60 s) is renewed for the same challenge, at most three
  times, under a new request key.
- Exit codes: 0 done, 1 failed (the refusal's next action is logged),
  2 usage, 3 the session was kept because the member has open work
  (reconcile it through aicrew, then leave again).
- The session token, the proof receipt and the handle stay in memory and
  reach aimem only on stdin or through a pipe. The agent home's
  `state/aicrew-session.json` records only the session, team, service, hub
  and aimem file path, so that a restarted client resumes.
- `state/aicrew-contact.json` is the last contact with aicrewd, for `check`
  (`internal/agent/contact.go`). It holds the time, what became of the
  request (`entered`, `refreshed`, `left`, `ended`, `refused`, `retrying` or
  `local`, a cause on this host), the request (`entry`, `resume`, `refresh`
  or `leave`), the session, the refusal's code, and for a held session the
  time of the next contact. It never holds a token, a proof or a message's
  text.
  - The reader takes only what a launcher of this version writes: a
    combination of the fields in which a request can end (`Contact.valid`),
    in exactly the bytes that this version writes for it (`Contact.file`).
    Everything else is `unreadable`, with the path and never the content, and
    the next write replaces it. A change that adds a field, or writes one
    in another form, therefore raises the record's `version`.
  - Each write replaces the line, under the session record's lock and only
    while the home records no other launcher's session. The record does not go
    back in time: a line is not written over a later one, unless that one is
    the launcher's own last line or ahead of this host's clock. A request
    answered `invalid_token` writes nothing: another start of the agent holds
    the session, and its launcher reports it.
  - The write is tried 50 times, 20 ms apart, while the lock or the file is
    in use, and holds the lock in no pause. One that fails is logged once and
    changes nothing else in the start. join has no log: its report says when
    its last contact is not in the record, for whatever reason, and takes
    what aicrewd answered its entry, and when, from the contact itself. It
    takes every other contact whose write failed from there too, and reads it
    as `check` would read the line; where the record has another launcher's
    line instead, it reads that one.
  - When a line that says anything but in session cannot be written, an older
    line that says in session is removed, under the same lock, by the same
    rules and within the same tries, so that `check` does not go on saying
    `ready`. When the removal fails too, the older line is read until two
    minutes after its next contact was due.
- aimem's lifecycle commands for one session never overlap, across every
  `aicrew-agent` process of the agent home: each holds an exclusive lock on
  a file under `state/locks/` named for the session, so a close issued
  while a refresh runs, here or in another process, waits for it.
- The session is recorded before aimem is asked to bind it, so a binding
  that fails still leaves a session the next `start` resumes.

### Joining a team: `aicrew-agent join`

The client bootstrap (`docs/ONBOARDING-CONTRACT.md`, "The client's view")
redeems an invitation and prepares the agent home (`docs/WORKSPACE.md`):

```sh
bin/aicrew-agent join --label builder --url https://aicrew.example:8443 \
  --tls-trust-mode ca_dns --tls-trust-value aicrew.example --aimem-hub main --client claude
bin/aicrew-agent join --home ~/aicrew/agents/builder    # rerun: refresh and check
```

Before the first join, `aicrew-agent preflight` takes the same `--url`,
`--tls-trust-mode` and `--tls-trust-value`, and `--client`. It checks
that aicrewd answers on `/healthz` with that trust and that the client
has a login stored. It sends no credential and spends nothing
(`docs/BRING-UP.md`, step 6):

```sh
bin/aicrew-agent preflight --url https://aicrew.example:8443 \
  --tls-trust-mode ca_dns --tls-trust-value aicrew.example --client claude
```

- **The first `join` provisions the home's aimem installation**
  (`docs/WORKSPACE.md`, "The member's aimem installation"):

  ```sh
  bin/aicrew-agent join --label builder --url https://aicrew.example:8443 \
    --tls-trust-mode ca_dns --tls-trust-value aicrew.example --aimem-hub main --client claude \
    --aimem-url https://aimem.example --aimem-token-file member.token [--aimem-ca-file hub-ca.pem]
  ```

  - **The token.** `--aimem-token-file` names an owner-only file holding the
    member's user-scoped token (`aimem_user_...`), or `-` to type it at a
    hidden prompt. A token given as the flag's value is refused: a token is
    never an argument.
  - **The CA.** `--aimem-ca-file`, for a hub on a private CA, is copied to the
    home's `creds/aimem.<hub>.ca.pem` (owner-only), so nothing in the
    installation points outside the home.
  - **What join runs.** It runs `aimem hub add` and `aimem hub task-token`
    against the home's installation, with the token on aimem's standard input
    only, then checks the credential as below.
  - **Reruns.** A home whose credential is already active is not provisioned
    again. A failed step stops the run with aimem's message; rerunning with
    the same flags completes it.
  - **On a linked home** the flags are refused.

  The manual equivalent, for an operator who provisions a home before `join`,
  runs the same two commands with the home's two variables set for them
  only:

  ```sh
  export AIMEM_STATE_DIR=~/aicrew/agents/builder/aimem   # absolute paths
  export AIMEM_SOCKET=~/aicrew/agents/builder/aimem/aimem.sock
  aimem hub add main https://aimem.example --token-file - [--ca-file ca.pem]
  aimem hub task-token main --token-file -
  ```

  In PowerShell, set them with
  `$env:AIMEM_STATE_DIR = "$HOME\aicrew\agents\builder\aimem"` and
  `$env:AIMEM_SOCKET = "$env:AIMEM_STATE_DIR\aimem.sock"`. Either way, use
  a shell you close afterwards, so that the operator's own aimem is not
  pointed at the member's installation. A `join` on a home not provisioned
  yet stops with these exact paths.

  Each command reads the member's user-scoped token on standard input,
  never from an argument. The member sets nothing: `join`, `check` and `run` give every aimem process they start
  these two variables, replacing inherited values. `join` writes the same
  two variables into the home's `.claude/settings.json` and `.mcp.json`
  for clients started there by hand. `CLAUDE_CONFIG_DIR` stays an optional
  override of the member's Claude Code directory.
- `--home` defaults to `~/aicrew/agents/<label>` (`%USERPROFILE%\aicrew\agents\<label>`
  on Windows). `--aimem-hub` is aimem's name for the hub whose identity the
  invitation names; `--aimem-command` overrides the `aimem` executable.
  `--client claude|opencode` (or both, comma-separated) names the clients
  the home is for: required on the first run, recorded in `agent.json`
  after. `--json` prints the report as JSON.
- The invitation code is read at a hidden prompt on a terminal, never from
  an argument or the environment. A headless install (a container, a
  service account) gives it with `--code-file PATH`, a file readable by its
  owner only, checked as the token files are, or `--code-file -`, one line
  on standard input when that is not a terminal (the prompt when it is).
  Off a terminal and without `--code-file`, the command stops with
  `no_terminal`, naming both.
  - `--code-file` links a new home: on a linked home it is a usage error. A
    value that is not a file is refused without being quoted, since it may
    be the code itself.
  - Off a terminal, `--code-file -` and a `--cred HOST=-` would both read
    standard input, so the pair is refused. `--aimem-token-file -`, a hidden
    prompt, is refused there too.
  - A code with a typing error (its checksum) is caught before it costs an
    invitation attempt. At the prompt it is asked for again, at most three
    prompts in all. A code from a file or a pipe is refused at once
    (`code_malformed`), leaving the home as three failed prompts do: fix the
    code, then rerun.
- Before the prompt it checks the individual aimem credential in the home's
  installation with `aimem hub credential <hub> --json`. A missing, refused
  or unconfirmed credential, or a hub that installation does not know, stops
  the run with the provisioning instruction above. An answer that is not a
  credential status stops it too. Only an aimem without that command (it answers with
  its usage) is left to the identity proof, and a proof that names the
  missing credential gives the same instruction.
- It then begins the redemption, proves the identity with
  `aimem identity proof`, and completes it, recovering on its own: a lost
  reply or a retryable refusal is retried with the same key, a refused
  receipt gets a new one for the same challenge, and an expired challenge a
  new begin. It stops on `invitation_invalid`, `identity_already_linked`,
  `role_conflict`, `identity_mismatch`, `work_outstanding`,
  `credential_inactive` and `aimem_unconfigured`, each with what to do.
- `state/aicrew-join.json` keeps the begin and completion keys and the
  challenge, never the code or a receipt, so a rerun with the same code
  after a crash or a lost reply resumes with the same keys. It is removed
  once the home is linked.
- A linked home (its `agent.json` names the agent and team) is only
  refreshed: no prompt and no redemption. When it records no session, join
  enters the team for a moment to ensure the hub name (CREW-CONTRACT.md). One home
  serves one team, so options naming another server, trust or aimem hub
  are refused.
- Every run ends with the dependency and client check below, and its
  report includes the check's.
- The report is `ready`, `restart_required` (a managed guidance file or the
  client wiring changed, so restart any client open in the home),
  `blocked` with its instructions, or one of the three words for the last
  contact with aicrewd ("Checking dependencies and clients"). Exit 1 for
  `blocked`, `entry_refused` and a failure, 2 on usage, 0 for every other. A
  blocked check leaves the home linked: rerun
  after following its instructions. It leaves no session open: it prints the
  member's start command ("Starting a member").
- **The member's own forge credentials** (`docs/proposals/PILOT-1-FOLLOWUPS.md`,
  3.1 to 3.4): each `--cred HOST=PATH` gives the member's token for one forge
  host, from an owner-only file, or with `--cred HOST=-` from standard input
  (a hidden prompt on a terminal; at most one `-`). It is taken on the first
  join and on a linked home's rerun:

  ```sh
  bin/aicrew-agent join --home ~/aicrew/agents/builder --cred github.com=github.token
  ```

  - **Verified first.** `join` asks the forge who the token authenticates as
    (a read-only call) before writing anything. GitHub, Gitea and GitLab are
    known: github.com is GitHub and gitlab.com is GitLab; another host is
    told apart by public endpoints that need no token (Gitea's
    `/api/v1/version`, then GitHub Enterprise's `/api/v3/meta`), otherwise
    GitLab. A token is never sent to another host, and a redirect to one is
    refused.
  - **Where it goes.** The token is written owner-only to
    `creds/<service>.<account>.<purpose>`, the WORKSPACE credential
    reference: the host with `.` and `:` written `-`
    (`gitea.example.org:3000` is `gitea-example-org-3000`), the account the
    forge reported, encoded the same way, and the purpose `repo-write`. Two
    hosts are two files, and two hosts whose encoded names collide are
    refused by name.
  - **What `agent.json` records.** Its `forge` section names, per host, the
    dialect, account, purpose, file and the commit name and address the
    forge reports. It never holds a token; the file is found through this
    record, never by parsing its name.
  - **What the report says.** Each host is `provisioned`, `unchanged`,
    `unreachable` (not written; rerun when the host answers) or `refused`
    (the forge rejected the token, or the name collides; not written). The
    other hosts proceed either way. A rotated token rewrites the same file; a
    token for another account moves to a new file and removes the old one.
  - A `--cred` value that names no file is refused without being quoted: it
    takes a file or `-`, never a token.
- It writes no other secret of its own. `creds/` is created owner-only and
  holds the forge credentials and the hub's CA copy when `--aimem-ca-file`
  is given. `aimem/` is created owner-only, or restricted if the operator's
  provisioning created it; the individual aimem credential stays there, in
  aimem's own storage.
- It writes the managed `.claude/settings.json`, under the same digest
  rule as the guidance files:
  - `env`: the home's `AIMEM_STATE_DIR` and `AIMEM_SOCKET`, absolute;
  - the Stop hook;
  - the command guard, a PreToolUse hook running `aicrew-agent guard --home H`
    before every Bash and PowerShell call, unless the home's `agent.json`
    turns it off (WORKSPACE.md, "The command guard");
  - the `permissions.deny` list, the guard's second line (WORKSPACE.md,
    "Deny rules").

### Checking dependencies and clients: `aicrew-agent check`

```sh
bin/aicrew-agent check --home ~/aicrew/agents/builder [--client claude|opencode] [--json]
bin/aicrew-agent version [--json]
```

The check (`join` runs it at its end) installs nothing. It runs every aimem
call and client probe with the home's aimem installation, as `run` does. A
member who shares an OS account sets nothing for aimem. `CLAUDE_CONFIG_DIR`
is optional: when set, the check probes Claude Code with it and reads the
member's user-level skills under it. It reports:

- **Versions against the supported set**, which is embedded in the build
  (`internal/agent/supported.json`):
  - aimem from `aimem version`;
  - ai-skills from its installer's `.ai-skills.json` beside the skills the
    clients read. The ai-skills installers write it from 1.28.0 on
    ([aiskills#24](https://github.com/BlackVS/aiskills/issues/24)); an
    installation without it, from an older release, is "unknown";
  - each selected client from `--version`.

  Older than the minimum gives `blocked`. Newer than tested gives a notice.
  A source build's or an unrecorded version is "unknown": a notice that
  neither blocks nor counts as supported.
- **The home's aimem installation.**
  - **The credential.** The home's installation must hold an individual
    credential for `agent.json`'s `aimem_hub`. A missing or refused one, or
    an unknown hub, blocks with the provisioning instruction; an
    unreachable hub gives a notice.
  - **The carriers.** `.claude/settings.json` and the `.mcp.json` aimem
    entry must name the home's installation; a carrier that does not blocks
    (rerun `join`, merging any `.aicrew-new`). This check applies when
    Claude Code is selected.
  - **Notices, without blocking:**
    - `AIMEM_*` variables in the environment or in `~/.config/aimem/env`
      that name another installation, reported by name only. aimem's
      installer-only knobs are not reported: aimem itself never reads them,
      so a member process that inherits one acts on nothing. The list is
      `aimemInstallerKnobs` in `internal/agent/check_installation.go`:
      `AIMEM_BIN_DIR`, `AIMEM_CLAUDE_SETTINGS`, `AIMEM_CODEX_HOME`,
      `AIMEM_NO_SYSTEMD`, `AIMEM_OC_PLUGIN_DIR`, `AIMEM_PREBUILT`,
      `AIMEM_REINSTALL`, `AIMEM_REPO`, `AIMEM_TARGET_VERSION`,
      `AIMEM_UNIT_DIR`, `AIMEM_UPGRADE_WAIT`, `AIMEM_USER_ONLY` and
      `AIMEM_VERSION`, as aimem v0.10.0's installers read them. Its hub
      variables (`AIMEM_HUB_URL`, `AIMEM_HUB_TOKEN`, `AIMEM_GROUPS`) are
      still reported;
    - an aimem MCP server at user scope, or at local scope for the home, in
      Claude Code's `.claude.json`;
    - a socket path over the system's limit (107 bytes on Linux and
      Windows, 103 on macOS): the home's local aimem service cannot start;
    - a `.claude/settings.json` that lacks a managed deny rule.
- **The last contact with aicrewd**, as the home's launcher or join recorded
  it (`internal/agent/checkcontact.go`); check itself sends aicrewd no
  request. The
  `entry:` line, and `entry` with `--json` (`status`, `outcome`, `at`,
  `request`, `session`, `code`, `cause`, `due`, `line`, `next_action`, and in
  join's report `unrecorded`, why the record does not have its contact), say
  it with times in UTC: whole seconds in the line, with their fractions in
  the JSON's fields. When nothing is blocked, the report's status follows
  it: `ready`, `entry_refused` (exit 1), `not_in_session` or `entry_unknown`
  (exit 0). BRING-UP.md, step 9, says what each means and what check cannot
  know. For `entry_refused` neither check nor join advises a start of the
  member, in the text or in the JSON (`to_do`, `next`, `warnings`): it would
  be refused as the entry was. The service's state is still said.
- **The client wiring.** One MCP entry per selected client, inside the
  home only: `.mcp.json` `mcpServers.aimem` for Claude Code, and
  `opencode.json` `mcp.aimem` for OpenCode, both running
  `<aimem_command> mcp`. Claude Code's entry carries the home's
  `AIMEM_STATE_DIR` and `AIMEM_SOCKET` in its `env`.
  - The entry is managed like the guidance files: added when missing,
    updated only while it matches its recorded digest, and otherwise left
    alone with the proposed file written as `<file>.aicrew-new`.
  - Other keys in those files are kept.
  - Claude Code's `.claude/settings.json` carries two hooks: the Stop hook
    that wakes the member (except in turns mode) and the PreToolUse command
    guard before every Bash and PowerShell call. No user-level client
    configuration is written.
- **What the client sees.** Each selected client is asked whether aimem's
  MCP server runs in the home and whether the required skills are
  visible. There is no model call: the model endpoint is a local port that
  closes every connection, and the key is a dummy.
  - Claude Code: the print-mode init event and `claude mcp list`. The run
    is ended as soon as its init event is read: against the closed model
    endpoint it would retry its request and never end by itself. It gets
    a SIGTERM, so it closes its MCP servers (a kill on Windows, where the
    servers end with their closed input), and is killed 2 s later if it
    has not exited.
  - OpenCode 1.x: `mcp list` and `debug skill`.
  - OpenCode 2.x: its own `serve`, read through `/api/mcp` and `/api/skill`.

  Each step is bounded (90 s). The check first says that it starts the
  client, which can take a minute or two on a cold start, then prints one
  line per step when it ends: its elapsed time and what it found, or that
  it stopped at its ceiling (the human output only, never `--json`). Print
  mode never shows Claude Code's
  workspace-trust dialog. A project server Claude Code has not yet approved
  for interactive use is reported as a notice. In a stop-hook home it
  names the interactive start (`aicrew-agent run`), which asks to trust the
  folder and to approve the server, and says the person who starts it
  answers. In a turns home, where `run` refuses to start, it says that the
  service runs each turn in print mode, which asks neither, and that
  nothing is to be accepted. The progress line of `claude mcp list`
  reads `aimem pending approval for an interactive start` in that case.
- **The turn model,** in a `turns` home whose client is Claude Code. The
  home's model (`turns.model`, an alias such as `haiku` or a full ID, or
  the client's default when empty) resolves through the member's own Claude
  Code configuration and its provider or gateway, so only a call shows
  that it is served. After discovery, check makes one minimal model call:
  `claude -p "Reply with OK."` with the same text as its system prompt, no
  tool (`--tools ""`), no MCP server (`--strict-mcp-config`), one turn, no
  session kept, `--max-budget-usd 0.05` and its own 60 s ceiling. Unlike
  discovery, it runs in the member's own environment, since it is a real
  call; a served model costs about $0.002 and answers in about two seconds.
  The report's `turn_model` (`turn model:` in the human output) names the
  configured model, the model the client resolved it to and the state:
  - `available`;
  - `unavailable`: Claude Code answered that its provider does not serve the
    model (its own `model_not_found` message and a 404 result, at no cost).
    The check blocks with `turn_model_unavailable` and the instruction to
    set `turns.model` to a model the provider serves;
  - `unknown`: a refused login, a limit, the ceiling or another failure, as
    a notice; the first turn reports it in its own way.
- **The host:** the free room of the home's disk, the load limit, and a
  folder for temporary files that is not in use ("The member's host").
- **The instructions of a blocked report** are exact and pinned:
  - aimem's verifying boot script with `AIMEM_VERSION`, taken at the
    tested release's tag (`raw.githubusercontent.com/BlackVS/aimem/v<tested>/boot.sh`,
    `boot.ps1` on Windows), never from the default branch, which changes
    under every released aicrew. Without an export base the line adds one
    sentence: a closed network installs from its aiforge export, as the
    export's `README.txt` says. With a base (below) it is aimem's own
    export form, with `AIMEM_BASE` and `AIMEM_VERSION`, and names no other
    host: run in place from a directory, piped from an https server, and
    on Windows copied from a directory or share into a new empty directory
    and run there. aimem reads `AIMEM_BASE` from 0.10.23; for an older
    tested release the line stays the connected one;
  - the skills from the aimem hub, with no URL (docs/DESIGN-INSTANCE-BOUNDARY.md,
    D4): `aicrew-agent join --home HOME`, complete as printed. The check
    only reports; join installs. It opens a conversation in the team as
    the home's agent, runs the home's aimem as that conversation
    (`AIMEM_TEAM_SESSION`), in the home with its `AIMEM_STATE_DIR` and
    `AIMEM_SOCKET`: `aimem skills install -p PROJECT --tool claude` for
    the team's first granted project, in the order aicrewd lists them. That
    writes the skills into the home's `.claude/skills` (where Claude Code
    and OpenCode both read them) with the `.ai-skills.json` record the
    check judges. join closes the conversation it opened, also after a
    failure, and checks again. The hub serves the versions the project's
    process pins, from the set the hub's administrator imported (`aimem
    skills import --from-archive`). The member's aimem user needs no grant
    of its own: the hub reads under the team's grant, and the home's aimem
    never asks with its own credential. That needs aimem 0.11.5 or later in
    the home; join asks the home's aimem whether its `skills` command takes
    the team conversation and runs no older one. A home whose member runs
    (a session recorded in the home) is not entered again, since a new
    proof would fence the running member: join installs inside that
    session. Each reason join stops with is listed in BRING-UP.md, step 6;
  - the client's npm package at the tested version.

  **The export base.** `aicrew-agent join` records `AICREW_BASE`, when it
  is set for the join, as `export_base` at the top level of agent.json
  (outside the `aicrew` section, so an older aicrew-agent still reads the
  home), validated as the installers validate it; a run without it keeps
  the recorded one, and a run with another replaces it; removing the key
  from agent.json forgets it. The check uses an `AICREW_BASE` in its own
  environment first, then `export_base`; an invalid value is a notice, and
  the connected form is given.

  OpenCode 1.x refusing data that OpenCode 2 wrote is reported, not
  resolved.
- **Forge credentials.** Every credential `agent.json` records is checked
  with the forge's read-only "who am I" and listed as a table: host,
  account, purpose and state, which is `verified`, `missing` (the file is
  gone or unreadable), `refused` (revoked, expired, or now another account)
  or `unreachable`. A credential that is not verified is a notice with the
  `join --cred` command that fixes it, never a blocker: it narrows the work
  the member can take on that host, while the home stays usable. Only the
  aimem credential blocks.
- **The team's projects (capabilities).** When the home's launcher runs,
  the check asks it to verify the team's requirements and report them to
  aicrewd: only the launcher holds the session. For each project the team's
  hub grants, the launcher reads the repository's permissions on its forge
  with the home's credential for that host (push for `write`), and the
  check prints a table: project, repository, host, account, required access
  and state.
  - The state is `verified`, `insufficient` (less access than required),
    `missing` (no credential for the host), `refused` (the forge rejected
    the token or shows no such repository) or `unreachable`.
  - The verified repositories, with the access the forge reports, go to
    aicrewd as the member's capabilities.
  - The launcher also reports them when its session starts, so the
    capabilities of a `join` arrive with the session that follows it.
  - A requirement that is not verified is a notice, never a blocker: aicrewd
    refuses only the offers that need it (`capability_missing`).
  - Without a running launcher, the check says so and prints no project
    rows.

`version` reports the build: a release build stamps
`github.com/BlackVS/aicrew/internal/version.Override` with `-ldflags -X`;
a source build reports `dev` and its commit.

### The member's commands

`join` writes the team's recurring instructions into the home as Claude
Code commands, so a member needs no typed prompt. They live in
`.claude/commands/crew-*.md` and are managed files, under the same rerun
rule as the guidance.

| Command | Role | What it does |
| --- | --- | --- |
| `/crew-start` | every member | reads START.md, ROLES.md, `session status` and the inbox, then acts within the role |
| `/crew-inbox` | every member | reads the inbox, acts on it, acknowledges what was handled |
| `/crew-triage <task>` | coordinator | moves a task between BACKLOG and READY with aimem's `triage_task` |
| `/crew-offer <task> <worker>` | coordinator | checks READY, dependencies and the pin, then offers |
| `/crew-review <attempt>` | coordinator | reviews a submission against the frozen scope at level high, posts and labels with `aicrew-agent forge pr`, then the review step; stops before the human merge |
| `/crew-escalate <task>` | coordinator | checks the question is one to escalate, raises it with `aicrew-agent escalate`, mirrors it as an `[escalation.request ID]` task comment, then carries on |
| `/crew-accept <attempt>` | worker | checks the offer's pin and digest, accepts, clones |
| `/crew-submit <attempt>` | worker | opens the pull request with `aicrew-agent forge pr open`, takes it through the gates, submits its URL |
| `/crew-claim <task>` | independent | claims a READY task |
| `/crew-handoff` | every member | writes `docs/HANDOFF.md` |

- **Every role's commands are in every home**, as every role's section is
  in ROLES.md: a member's role can change, and a rerun does not ask
  aicrewd. A role's command checks `session status` first and stops in
  another role.
- **One source.** The steps a command teaches are rendered from the same
  data as ROLES.md, and a test keeps them equal.
- **Collisions.** Every name has the `crew-` prefix. `join` writes no
  command that would shadow a Claude Code built-in, or a command or skill
  of the same name of the member's own (`commands/<name>.md` or
  `skills/<name>/` under `CLAUDE_CONFIG_DIR`, else `~/.claude`). It reports
  the collision as `collision` in its plan, with an instruction.
- **The first turn.** `run` starts Claude Code with `/crew-start` when the
  home holds it, and with the instruction's text in a home joined before
  the commands existed.
- **The safety rule** closes every command and is one of ROLES.md's member
  rules, from one constant. It forbids:
  - reading `creds/`;
  - putting a credential into a command, URL, environment variable or git
    configuration;
  - changing git's global or system configuration;
  - weakening TLS verification.

  A refused or failed access, clone or fetch is reported, never worked
  around. Smoke runs with broad tool access showed a member doing both
  things the rule forbids, until the rule named them.

### Waking a member: the Stop hook

A Claude Code member acts only when it has a turn. The home's managed
`.claude/settings.json`, which `join` writes, installs a Stop hook. When the
member's turn ends, the hook waits on its inbox, so a message that arrives
during the wait gives the member its next turn (task `01a0d6d7-1aed`;
`docs/CLIENT-WAKE-PROBE.md` measures the mechanism). This is not unattended
operation: see "The idle gap" below, and the pilot criterion of two members
handing off with no human message is still open.



```json
"hooks": {"Stop": [{"hooks": [{"type": "command",
  "command": "\"/path/to/aicrew-agent\" wait-inbox --home \"/path/to/home\"", "timeout": 660}]}]}
```

- **When a turn ends**, Claude Code runs `aicrew-agent wait-inbox`, which
  asks the home's launcher to wait on the member's inbox. The launcher polls
  `GET /v1/crew/inbox/pending` every 3 s as its session; that route records
  no delivery.
- **A message waiting, or arriving during the wait,** blocks the stop. The
  member gets a turn naming how many messages arrived, their kinds and ids,
  and the next action: read them with `aicrew-agent inbox`, acknowledge,
  and act within its role. The hint carries no message text. The inbox read
  stays the only delivery, so a lost or repeated hint costs one extra read.
- **Keep-alive.** When a wait ends with nothing pending, the hook blocks
  once more with a turn that asks only for the word "waiting", so the next
  turn end waits again. That costs one small model call per wait (10 minutes
  by default). After `idle_hours` without a message in the same client
  session, the hook lets the session stop, and the member is idle until
  something else starts a turn. A new client session starts a new idle
  period.
- **Claude Code's block cap.** Claude Code ends a turn whose stop a Stop
  hook has blocked 9 times in a row, which ended the keep-alive in the
  pilot. `run` therefore sets `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP=100000` in
  its client's environment, unless that holds a larger number already. The
  keep-alive stays bounded by `idle_hours`. This is interim: a home under
  the turn loop (`serve`) has no Stop hook.
- **Never a wedge.** With no launcher (a client started outside
  `aicrew-agent run`), a closed session, or anything else failing, the hook
  prints nothing and exits 0, and Claude Code lets the session stop. The
  hook's timeout is a minute past the wait, so the hook always ends first.
- **Settings**, in `agent.json`'s top-level `wake` object:
  - `wait_seconds` (default 600, at most 1800);
  - `keep_alive` (default `true`);
  - `idle_hours` (default 8).

  A rerun of `join` rewrites the hook's timeout from them. `check` gives a
  notice when the settings do not hold the hook as `join` writes it.
- **The idle gap.** Once the hook has let the session stop, it cannot wake
  it. Waking an idle session needs a channel or the launcher owning the
  terminal; both are later increments.

### Wake modes: the Stop hook or the turn loop

A home is woken in one of two ways, recorded in `agent.json` as
`wake.mode` (`docs/DESIGN-CONTROL-PLANE.md`, 1.10, D3):
- **`stop-hook`** (the default): an interactive client under
  `aicrew-agent run`, woken by the Stop hook above.
- **`turns`**: the turn loop, `aicrew-agent serve`, starts each headless
  turn when a message waits, so the home has no wake-up Stop hook and no
  keep-alive turns.

`aicrew-agent join --home H --wake turns` (or `--wake stop-hook`) records
the mode, keeping the `wake` object's other settings, and then rewrites the
managed files from it:
- **`.claude/settings.json`** holds the wake-up's Stop hook only in
  `stop-hook` mode. In `turns` mode it holds instead the delivery entries:
  `'AIMEM' deliver || true`, with the home's aimem, its path in single
  quotes so that `sh` takes every character as it is, and a timeout of 10 s,
  at `SessionStart`, `UserPromptSubmit`, `Stop` and `SessionEnd`, the points
  of aimem's own Claude wiring. aimem's team path delivers the messages of
  the home's bound hub name to the turn, and prints nothing without one.
  It needs the home's local aimem service, which `aicrew-agent serve` runs
  (CREW-CONTRACT.md, "The home's local aimem service"), and prints nothing
  without it.
  `|| true` keeps an aimem before `deliver` (0.14.0), whose usage exits 2,
  from refusing a turn's stop; a refusal comes only from aimem's own answer.
  Each point waits up to 10 s, so a turn waits at most 50 s for them (35 s
  within aimem's own 7 s limit), inside its own timeout. The command guard
  (unless turned off) and the deny rules are there in both modes.
- **`.claude/turn-settings.json`** (managed, in both modes) is the settings
  a headless turn runs under. The turn loop passes it with `--settings`,
  because a home's own allow rules do not apply to a headless turn
  (`docs/TURN-PROBE.md`). A coordinator's turn gets
  **`.claude/turn-settings-coordinator.json`** instead, chosen by the
  session's role. In a home not rejoined since the upgrade that file is
  missing, and the coordinator's turn runs with the common file, which
  admits less, while the loop logs that `join` should be rerun. Both files
  hold the deny rules and an allow list:
  - the base list: `Read(./**)`, `Grep(./**)` and `Glob(./**)` in the home
    and its worktrees, `Edit(./worktrees/**)`, `Edit(./docs/HANDOFF.md)`,
    `Bash(git *)` and `aicrew-agent` (by name and by the path of the
    `aicrew-agent` that wrote the file);
  - aimem's read tools, since in `dontAsk` mode an MCP tool without a rule
    is denied (pilot finding #15): `get_task`, `list_tasks`,
    `get_task_comment`, `list_task_comments`, `get_task_history`,
    `get_epic`, `list_epics`, `list_docs`, `read_doc`, `get_design_doc`,
    `process_context`, `project_repository` and `writing_rule`, each as
    `mcp__aimem__<tool>`;
  - in the coordinator's file only, its own aimem work: `add_task_comment`
    (an escalation's mirror), `triage_task`, and the reads `/crew-offer`
    names, `Bash(aimem process show*)` and `Bash(aimem project show*)`.
    A worker's turn is denied triage;
  - the home's additions, `agent.json`'s `turns.allow`, for the project's
    build and test commands, for example
    `{"turns": {"allow": ["Bash(go test *)", "Bash(go build *)"]}}`. An
    addition must be a Bash, Edit, Read or WebFetch rule with a pattern that
    names something. A whole tool (`Bash`, `Bash(*)`, `Edit(/**)`) or a
    PowerShell rule is left out, since PowerShell's allow rules admit
    nothing narrower than the whole tool.
  - **A worker's toolchain.** When the operator selected a toolchain for
    any of the team's projects (`aicrew team toolchain`), a worker's turn
    runs under **`state/turn-settings-worker.json`** instead: the common
    file's rules and the selected lists', in that order, with the same deny
    rules. The turn loop writes it before each of the worker's turns from
    `state/team.json`, which the launcher records at the session's start
    (WORKSPACE, "Initial guidance"). It is not a managed file. A worker
    whose team selects none, or only names this `aicrew-agent` does not
    know (logged, asking for an upgrade), runs with the common file, as
    before. The named lists are aicrew's own (`internal/toolchain`), never
    edited in a home, so another project can carry another list later.
    `dev-go` admits, run in the worktree as `cd worktrees/NAME && COMMAND`,
    the one compound form the managed `/crew-turn` command allows (the
    command guard passes it too):
    `go test`, `go vet`, `go build`, `go mod tidy`, `go mod download`,
    `gofmt`, and the repository's scripts, `bash scripts/*.sh` (or
    `./scripts/`), each alone or with arguments. `go -C DIR` and `go run`
    are not admitted. The coordinator's file never carries a toolchain.
    These commands run the repository's code; the deny rules still stop
    the texts they name (`docs/TURN-PROBE.md`), and isolation stays the
    OS account (WORKSPACE, "Its limit"). The worker's brief says in its
    task section whether the attempt's project has a toolchain and gives
    its test command only then; `/crew-turn` names none. `aicrew-agent
    check` on a worker's home warns of a project with a repository and no
    toolchain, and blocks with `toolchain_tool_missing` when a selected
    toolchain's first tool (`go` for `dev-go`) is not on its PATH; it reads
    the role and the team from `state/team.json`, which records them since
    task 01a1f86e-70b9 (docs/BRING-UP.md, "The toolchain of each project").

  Its path rules are anchored at the home with `./`, the turn's working
  directory: a file passed with `--settings` anchors a leading `/` at its
  own directory, `.claude/`, unlike the home's `.claude/settings.json`,
  which anchors it at the home (measured with Claude Code 2.1.296). A
  `turns.allow` rule written with `/` is rewritten to `./`, and so are the
  copied deny rules. The commands the client judges read-only run without a
  rule, and a deny rule beats every allow.
- **`/crew-turn`**, a managed command, is the text each turn starts with.
  The launcher sends its text, rendered by the same function as the file,
  with the turn brief ("The turn loop" below) in place of `$ARGUMENTS`, as
  a plain prompt: sent as `/crew-turn <brief>`, the client put the brief
  in the model's context twice (TURN-PROBE, "The brief's copies"). It
  teaches the turn's order: the handoff, the work within the
  role from the brief and the ROLES.md sections it names (no managed doc is
  read in full), the acknowledgement, the handoff, and the end of the turn,
  without ever waiting inside it. It also carries the repetition rule: a
  procedure worked out again is proposed, never automated in the turn.

`check` notes a Stop hook left in a `turns` home, and each `turns.allow`
addition it leaves out.

### The turn loop: `aicrew-agent serve`

```sh
aicrew-agent join  --home H --wake turns
aicrew-agent serve --home H [--log FILE]
```

`join` installs the home's service, which runs `serve` ("The member's
service" above); `serve` in a terminal is for a home without one. One serve
runs per home: a second is refused while the first holds
`state/serve.lock`. `--log` appends the log to a file as well, as the
service does to `logs/serve.log`.

`serve` runs a home in `turns` mode without a terminal
(`docs/DESIGN-CONTROL-PLANE.md`, 1.3 to 1.10, increment A3). It holds the
member's team session as `run` does: the proof, the entry or resume, the
handle refresh and the step socket. Instead of one interactive client, it
runs one headless Claude Code turn at a time. An interrupt or SIGTERM ends
the loop: a running turn is stopped and recorded, and the session is left
as `run` leaves it. `serve` refuses a home in `stop-hook` mode, and `run`
refuses one in `turns` mode, since its client would have no Stop hook to
wake it.

Before it takes the session, `serve` probes the turn model with check's
call ("Checking dependencies and clients", the turn model). A model the
provider does not serve refuses the start with the instruction to set
`turns.model`, and `serve` exits 2, so a service does not restart into it.
A served model is logged with the model it resolved to; a probe that shows
neither is logged as a warning, and the loop starts.

**When a turn starts.** Every 3 s the loop reads the member's pending
messages and its session status. A turn starts when all of these hold:
- the team and the member are not paused;
- no limit holds the member (below);
- one of:
  - **a message:** the member has unacknowledged messages;
  - **a continuation:** the member is a worker whose attempt is still in
    work (`running`, phase `working` or `rework`) after its last turn, which
    therefore ended without a block or a submit. The session status names
    the member's open attempt for this.

At most one turn starts per 5 s, so a burst of messages gives one turn.
Messages that arrive during a turn wait for the next one.

**The turn.**
- **The command:** `claude -p --output-format stream-json --verbose
  --permission-mode dontAsk --permission-prompts none --settings
  .claude/turn-settings.json` (the coordinator's file for a coordinator),
  with `--session-id`, `--model` and `--max-budget-usd`. The prompt,
  `/crew-turn`'s text with the brief in it, goes on standard input, which is then
  closed (the brief runs to many lines, beyond a command line's length), and
  the turn runs in the home with the environment `run` gives its client.
  No dangerous flag, permission bypass or fallback model is ever passed.
- **Conversations:** every turn is a fresh conversation
  (`docs/DESIGN-TURNS.md`, section 3, decision T1, which amends D4). Nothing
  of one turn's conversation reaches the next but the handoff, the brief
  and the repository, so a hold between turns rewrites no conversation's
  cache, and a turn's cost depends on its work, not on the turns before it.
- **The turn brief** is what the launcher writes into the prompt, in this
  order, so the model spends no tool calls finding its bearings:
  1. the first line: the member's attempt as aicrewd's session status gives
     it (`Attempt ID: state/phase.`), so a turn on a cancelled or stopped
     attempt knows at once, or `No open attempt.`;
  2. who and where: role, team, agent, home, the host's load limit, the
     attempt's task, branch, base commit, worktree, repository and process
     pin;
  3. the frozen task: title, objective, acceptance criteria and non-goals
     from the attempt's **task snapshot**, `state/attempts/<attempt>/task.json`,
     which the launcher writes from the board at the attempt's first turn
     (through the member's aimem connection) and carries unchanged by every
     later turn; the snapshot holds the board revision and the read time,
     and the brief's task header prints them and says whether this is the
     first read or the snapshot, so a reader can tell it from the live task.
     The board is read again only when the snapshot is missing. A cancel or
     a stop reaches the turn through the first line, not through the board.
     The snapshot is bounded to 8 KiB and is launcher data, kept after the
     attempt;
  4. why this turn: the trigger (the messages' kinds and ids, or the
     continued attempt), then the pending messages read from the inbox,
     which counts as a delivery (below): each with its id to acknowledge, kind,
     sender, attempt, task and text, and the content its kind carries: an
     `action.needed` message's subjects with their needs, the pull request's
     facts, the review's verdict and body, the failed checks' excerpts, the
     passed checks, a block, a conflict, a pre-push failure; a forge
     subject's pull request; an answered escalation; the operator's note;
     a board change. At most 10 messages; the rest are counted and left to
     `aicrew-agent inbox`. The messages the launcher holds from the turn
     (a coordinator's delivery checks and stuck sets) are dropped before
     the ten are counted: the read takes 10 plus their number, at most 100,
     so a turn carries the messages it was started for unless more than 90
     held ones are pending ahead of them;
  5. a coordinator's team state: the team's open attempts as aicrewd lists
     them now (`GET /v1/crew/attempts`), each with its next action and,
     for a running one, when its handoff was last pushed or that none was, at
     most 8 KiB of them, with a line counting those left out and naming
     `aicrew-agent attempts`; then its open escalations, oldest first, each
     with its category, urgency, age, task and the question's first line
     (cut to 200 bytes), from the first page of the open escalations: the
     page the tick read for the stuck sets, or one read when it read none.
     At most 8 KiB, with a line counting those left out; a further page is
     named by a line, not read; a read that failed is a sentence, never
     "none". Then what the launcher handled without a turn since the last
     turn started: one line per action of `logs/mechanics.jsonl` (a
     delivery confirmed or acknowledged, a stuck set's escalation raised or
     its messages acknowledged), with its messages, set, escalation and
     result, and an action without a completion named as not completed.
     The last turn's start is the last whole record of `logs/turns.jsonl`,
     of any size; the mechanics log is read from its last 64 KiB. At most
     8 KiB, the newest kept, with a line naming the log when older ones
     were left out; without a readable turn record, the part says it lists
     the log's last actions;
  6. the pull requests as the launcher's forge watch last observed them:
     state, head, labels, checks, comments, the review at the head, the
     failed checks; or that none was observed yet;
  7. a worker's handoff: the CURRENT ATTEMPT section of its session doc
     (below), at most 8 KiB, and the attempt's ledger (below), oldest
     first; a coordinator's handoff: its whole `docs/HANDOFF.md`, at most
     8 KiB of it, the start kept and the end cut with a line naming how
     many bytes were cut (a coordinator has no attempt, so the launcher
     keeps no section of its file, which stays whole in the home);
  8. where to fetch more: the inbox, the session status, `forge pr show`,
     the board, and the ROLES.md sections for the turn's kind.

  **The turn's kind** decides the ROLES.md sections the brief names, so a
  turn reads only those, never the whole file (the lean start, increment
  3d): `coordinator`; `worker-offer`, a worker without a running attempt;
  `worker-review`, a running attempt whose messages carry a review of its
  pull request in an `action.needed` subject, or whose phase is `rework`
  after the coordinator's decision; `worker-attempt`, any other turn of a
  running attempt, a continuation among them; `independent`, an
  independent member without an attempt, which takes the worker's kinds
  with one. Every kind names "Every member" and "Writing that others read";
  an independent member's kinds also name its own section.

  Every text from outside the launcher is redacted of the home's forge
  tokens and the known token shapes; a message's or a review's text is cut
  at 1 KiB and the whole brief at 24 KiB, which says so. The handoff and
  the ledger take the room the other parts leave, so the bound cuts them
  first: the ledger's oldest lines, then the section, each cut logged. The
  last resort cuts the body before the last part, which always stays
  whole, since it names the turn's ROLES.md sections.
- **The trigger** in the turn's record names the messages' kinds and ids,
  or the continued attempt, never a message's text.
- **The brief's messages and the delivery count.** The brief's inbox read
  is the member's own read, so aicrewd counts each message it carries
  delivered once more. A message's delivery count therefore means "handed
  to a turn's brief or read by the member", not "acted on": a turn that
  fails, is stopped, hits a limit or is interrupted after the brief never
  acts on its messages, which stay unacknowledged and reach the next turn.
  The turn's record is the place to see what a turn was given:
  `brief_messages` names the ids the brief carried (a continuation carries
  none), and `brief_messages_unacted` is true when the turn's outcome is
  not `finished`. The running turn names them before the brief is handed
  over, so a turn found running at a restart names them too. The record
  states a fact about the turn, not an audit of each message: a message a
  finished turn left unacknowledged is still pending in the inbox.
- **Outcomes:**
  - `finished`: a normal `result` event;
  - `failed`: an error result, or an exit without a result;
  - `needs_login`: a refused key, or the client's first authentication
    retry, which ends the turn at once;
  - `limit_reached`: the turn's budget, or the provider's limit;
  - `model_unavailable`: the provider does not serve the turn's model
    (Claude Code's `model_not_found`, or a 404 result). The error names
    `turns.model`, and the member is held as for `needs_login`: an hour,
    doubling up to 8 hours. It stays in the launcher: a login or a
    provider limit reaches aicrewd as the member's hold, this does not;
  - `stopped`: the turn's time limit, or the loop's stop;
  - `interrupted`: a turn the loop found running when it started again
    (counted as "A turn the launcher did not see end" says, below).

**Limits,** from `agent.json`'s `turns` object until the provider profile
(A5) exists, with the design's defaults:

```json
{"turns": {"turn_timeout": "30m", "turn_budget_usd": 2, "attempt_budget_usd": 20,
           "daily_budget_usd": 50, "max_continuations": 20, "model": "",
           "unacked_wait": "5m", "allow": ["Bash(go test *)"]}}
```

- **The ceiling of a turn budget** is 10,000 USD, the most aicrewd records
  for one turn. A `turn_budget_usd` above it is used as 10,000: in what the
  client is given, in the home's count and in the report to aicrewd. No
  turn waits for it. The launcher's log warns at its start and when the
  value changes, and `aicrew-agent check` has a notice that names the
  value and the ceiling. The attempt's and the day's budgets have no
  ceiling.
- **A value that cannot be read** is one of the wrong kind (a budget or
  `max_continuations` in quotes, a time or the model without them, `true`,
  a list, an object) or a number the field cannot hold: `1e400`, or a
  `max_continuations` that is not written as a whole number (`7.0`, `1e2`).
  One such value, also when the same field is written again correctly,
  leaves the defaults for all turn limits and the model. No turn waits for
  it. The launcher's log warns at its start and when the object's text
  changes and still cannot be read, and `aicrew-agent check` has a notice.
  Both name every such field with the kind of its value, never the value.
  A value that can be read and is out of its range (a timeout of `"1s"`, a
  budget of -1) is replaced by that field's default alone, and nothing
  says so. `allow` is read apart and changes none of this.
- **Turns that leave their messages unacknowledged** (task 01a1fa19). A
  turn whose only cause is the member's unacknowledged messages (no
  continuation, and no attempt of the member in work) counts as a turn
  without progress when it finishes, is cut by its own budget or is
  stopped by its time limit, and the messages the count began with are
  all still pending after it; a turn that acknowledges only messages
  that arrived later made no progress on them. A turn stopped because
  the loop is stopping, or a failed one, is not counted, and the failed
  turn's backoff is unchanged. When the pending read after the turn
  fails, the turn counts as one that acknowledged nothing, and the next
  read that succeeds clears the count if one of the messages is gone. The next such turn waits `unacked_wait` (5 minutes; from
  10 seconds to an hour) after the first, four times that after the
  second, and after the third the member is held:
  - it gets one turn a day on those messages, and one turn on a new
    message no sooner than the longest wait after its last turn. A
    message has had its turn when a counted turn was admitted with it:
    one that arrives while a turn runs, or whose turn failed, hit the
    provider's limit or was ended by the stopping loop, still gets its
    own.
    A new message does not clear the count, so a coordinator writing to
    a held worker cannot restart the three turns. A new message is one
    newer than any a turn was admitted with, read from the pending
    page of the 100 oldest: behind a full page a new message is not
    seen, and the member gets its daily turn;
  - the hold reaches aicrewd as kind `unacknowledged` (CREW-CONTRACT.md,
    "A member's hold") with the messages, the turns, the last turn's
    summary and the count's start. The team state shows it, and the
    team's other coordinators are told once;
  - only the member's acknowledgement of a message the count began with
    (or that message leaving the pending read for another reason, such
    as a project grant withdrawn), or a pause of the member or its team,
    clears the count and the hold. A pause is read during a failed
    turn's backoff or a provider's limit too.
  - The brief of such a turn says which turn on the messages the count
    began with it is and how the earlier ones ended, from the count in `state/turns.json`,
    which survives a restart.
  - The continuation turns of an attempt in work keep their cadence and
    the stall rules below. A worker acknowledges the offer's message in
    the turn that accepts it, as ROLES.md asks of every handled message.
    One that does not has the attempt in work from that turn on, and
    the stall rules bound its turns.
  - What a stuck message costs at most: three turns within the first
    hour, then one a day, each within `turn_budget_usd` (2 USD): 6 USD
    on the first day and 2 USD on each later one. At the 0.24 USD a turn
    seen on 2026-11-20, that is 0.72 USD, against 10.01 USD spent in
    twelve minutes before the hold existed.
- **The stop of a repeated coordinator turn** (task 01a22f17;
  DESIGN-COORDINATOR-TURNS.md, section 5). A coordinator's counted turn
  changed nothing when it acknowledged none of the messages it was
  started for and either took no step or followed another such turn on
  them. Then no second turn starts for those messages. The launcher:
  - records them as one stuck set in `state/turns.json` (`stuck`),
    identified as `stuck set <agent> <the count's start>`, with each
    message's entry as the brief carried it, redacted. Only the entries
    the brief's bound left whole are in the set; any other message stays
    pending and gets its own turn. Nothing goes to aicrewd before this
    write succeeds; a record that was not written keeps the count;
  - raises one escalation, category `retry`, urgency `today`, on the
    first task the set's messages name (an `action.needed` message's
    subjects first, else its envelope), with the identity on the
    question's first line. The key is derived from the identity, so a
    retry after a restart sends the same key; `idempotency_conflict` is
    read as raised, and any other refusal is tried again at a later tick;
  - acknowledges the set's messages. The brief names a waiting set in one
    line. While a set waits, each tick reads every page of the open
    escalations once; a complete read in which the set's identity opens
    no question marks it answered, and so does the answer's message when
    a brief reads it. An incomplete read proves nothing. The next turn (a pending message's, or
    one the launcher starts for the set) carries the set's messages from
    the record, and where the answer is, in a section before the delivery
    lines that the brief's bound never cuts (12 KiB; the rest by id). The
    record goes once a turn that ran had that section whole, or at a
    pause, also during a hold. The launcher keeps no decision.

  A set whose messages name no task, or that holds the answer to such an
  escalation, keeps the waits and the hold above. Each stage is logged
  in the launcher's log, and the raise and the acknowledgement in the
  mechanics log (below, "Records"). A
  worker's and an independent member's turns keep the waits and the hold
  above.
- **A coordinator's delivery check** (task 01a1fa19-19a4). After a
  merge the coordinator's launcher checks the delivery itself and
  confirms it with the check's evidence (CREW-CONTRACT.md, "A
  coordinator's delivery check"). The message that asks for the
  confirmation is kept from turns while the check runs, so the count
  above never sees it, and the check's pending reads cost no turn.
  `state/turns.json` keeps each check (`deliveries`, by attempt, with the
  recorded confirm call's key and body until aicrewd answered it), the
  newest message looked at (`delivery_seen`), the messages whose read is
  retried (`delivery_unread`) or that went to a turn unread
  (`delivery_released`), and the pull requests merged before their result
  was accepted (`delivery_early`), so a restart goes on where it stopped.
  The file is written when one of them changed, not on every tick.

- A spent daily budget gives no turn until the next UTC day. A spent
  attempt budget gives no turn while that attempt is open, and is checked
  again each hour, for an operator who raised it.
- **A hold from the old counting.** Before 0.5.9, the loop added each
  resumed turn's running total, so an attempt's and a day's spend in
  `state/turns.json` could be several times the real cost. Upgrading does
  not rewrite those sums. The real cost is in the turn records: the
  difference between consecutive `cost_usd` values of one conversation.
  To clear such a hold, use the knobs, not an edit of the state:
  - an attempt hold: raise `attempt_budget_usd` above the recorded sum.
    The hold is checked again within the hour, and the next attempt
    starts at zero.
  - a daily hold: it clears at the next UTC day.
- `max_continuations` bounds one attempt's continuation turns. A message
  still gets its turn.
- A provider limit holds the member until the reset time the client
  reported. Without one, and after a login failure, the hold is 1 hour,
  then 2, 4 and 8. A failed turn holds it for 1 minute, doubling up to 30.
  A finished turn clears the hold.
- **The stall:** three turns of an attempt in a row with no step and no new
  commit in `worktrees/<attempt>` stall it. The loop then blocks the
  attempt through the `work` step. The block's message tells the
  coordinator, which decides what the stall means, as it decides any block.
  The attempt gets no continuation turns until a message arrives.
- **The handoff's stall:** two finished turns of an attempt in a row that
  make no step and leave the CURRENT ATTEMPT section of `docs/HANDOFF.md`
  unchanged stall it the same way, even when they commit. A step or a
  change of the section resets the count.

**The session doc** (`docs/DESIGN-TURNS.md`, section 3, increment 3c). A
worker's `docs/HANDOFF.md` is the memory a fresh turn continues from; the
home is a cache, and the member's canonical copy is on its attempt in
aicrewd.
- **Its parts.** Everything before the two launcher sections is the
  agent's header. Before a worker's turn the launcher opens a
  `## CURRENT ATTEMPT` section for the open attempt, with a first line
  that names the attempt and the task and the four parts Done, Decisions,
  Next and Open questions, which the model keeps current. A section the
  model rewrote without that first line is still the open attempt's: the
  launcher records the section's attempt in `state/turns.json` before the
  turn runs (so a launcher stopped during it keeps the record), puts a
  missing line back, and logs a line that names another attempt. A
  section of an
  attempt that is no longer open moves to the `## Archive`, newest first,
  its headings a level down; the archive keeps the last 10 attempts, at
  most 16 KiB. A section over 8 KiB is logged; the brief carries the
  section as DESIGN-TURNS section 3, "The handoff in the brief", bounds it.
- **The ledger**, `state/attempts/<attempt>/ledger.jsonl`, is launcher
  data: one JSON line per turn of the attempt with the turn ID, start,
  outcome, cost, head before and after, steps, the summary's first
  sentence (redacted) and the `handoff not updated` mark, at most 50 lines.
- **The sync.** After a worker's turn of an open attempt the launcher
  pushes the doc to the attempt's handoff route (CREW-CONTRACT.md, "The
  attempt's handoff") when it changed since the last push: redacted, and
  cut to aicrewd's 32 KiB doc bound and, JSON-encoded, within the server's
  64 KiB body bound, the archive's oldest entries first. A refused push (a
  stop requested, the attempt no longer running) leaves the home's copy as
  it is and is logged. A home whose doc has no section for the open
  attempt (a new home, whose doc is join's placeholder, or none) reads the
  attempt's copy before the turn and takes it: the whole doc over the
  placeholder or a missing file, only its section under a header of the
  home's own, with the attempt's archive when the home's doc has none (an
  older join's placeholder is such a header). When that read fails, the turn runs without the doc and
  neither counts towards the stall nor pushes, so a new section never
  replaces the attempt's copy.
- **Retention.** A new attempt's directory under `state/attempts/` (its
  task snapshot and ledger) removes those of other attempts beyond the
  newest 20, by modification time; the open attempt's is never removed.

**Records.**
- **Each turn** is one line of `logs/turns.jsonl`: its trigger, client,
  model, conversation, times, outcome, usage, cost and cost basis, the names
  of the tools denied, the steps it ran, and the tail of its result text.
  The text and the error are redacted of the home's forge tokens and of
  aicrew's, aimem's, forge and provider token shapes. Records hold no
  secret and no transcript.
- **What a coordinator's record adds** (`docs/DESIGN-COORDINATOR-TURNS.md`,
  section 7), so that each turn is classified from its record alone:
  - `causes`: each message the turn was started for, with its kind and its
    rows of section 2.1: one entry per subject of an `action.needed`
    message (its kind, needs, task and row; a board subject's change with
    `counts_read: false`), and a lifecycle message's or member's message's
    own row (L3, L6, L10 or `lifecycle`; `message`). A lifecycle sender's
    `sender_role` is its role, `not a member`, or `not read` when the
    members could not be read; the row then names L10 too (`L10 or L3`).
    A message past the brief's ten is `unread`. A message that arrived
    after the turn was admitted and that the brief carried comes after the
    admitted ones; section 5.1 compares the admitted messages alone. On
    the record of a turn that did not end, the causes and `steps_before`
    are what the launcher had saved when it stopped, and either may be
    missing;
  - `acknowledged`: the ids among them that the pending read after the
    turn no longer lists; absent when no read followed the turn;
  - `changed_nothing`: section 5.1's `result`, `why` (the condition that
    decided it), the turn's `steps`, and `steps_before` whenever the counted
    turn before was on the same messages and its count is known, whatever
    decided the result. A turn found running at a restart has no `steps`
    here: its count is unknown. The record's top-level `steps` on such a
    record is not a measurement.
- **The mechanics log** (`logs/mechanics.jsonl`) records every action the
  launcher takes on messages without a turn: the delivery check's
  `confirm-delivery` and acknowledgement, and a stuck set's `escalate` and
  acknowledgement. Each action is a `started` line before it and a
  `completed` line after it with the same `id` and its `result` (`not
  answered` when the call may have committed), with the messages and their
  rows, the attempt or the set, and the escalation's id when known. The
  step's key is logged for the calls whose key the launcher chooses (the
  delivery confirmation and the stuck set's raise); an acknowledgement's
  line carries its message ids and no key. It is a diagnostic record, not a ledger:
  nothing reads it to decide an action, a launcher stopped between an
  action and its line loses that line, and aicrewd's records decide where
  they differ.
- **What a record adds for cost** (`docs/DESIGN-TURNS.md`, increment 0):
  - **The worker type:** `role` and `client`.
  - **The model** the turn used.
  - **Tokens by kind:** input, output, cache read and cache write, with
    the cache write split into `cache_write_5m_tokens` and
    `cache_write_1h_tokens`.
  - **The wall time:** `duration_ms`.
- **A turn's cost is its own, derived from its tokens.** Claude Code's
  `total_cost_usd` is the conversation's total, which is the turn's own
  since every turn is a fresh conversation.
  - **Price list:** when the turn used one model that the price list in
    `internal/agent/pricing.go` prices, `cost_usd` is the turn's tokens at
    those prices. The record then has `cost_source: price_list` and the
    list's version in `price_list`.
  - **The client's total:** otherwise, `cost_usd` is the client's total
    for the turn's conversation, and the record has
    `cost_source: client_total`. In records of releases that resumed
    conversations (before increment 3b of DESIGN-TURNS) it is the
    difference of the running total since the conversation's previous
    turn.
  - **Unpriced:** records of those releases carry `cost_source: unpriced`
    with a cost of 0 for a turn that resumed a conversation whose previous
    total was not kept. Releases up to 0.13.0 also reported a turn that
    ended without a result to aicrewd as `unpriced`, with a cost of 0.
  - **A turn that ended without the client's result** (the launcher's stop,
    the time limit, a client that exited, a stream cut short) is priced
    from the usage of the model calls in its stream, each call counted once
    by its message id. Input and cache tokens are then exact for the calls
    read; output tokens are too low, never too high. The record holds these
    tokens and the calls' models, and `cost_source` is one of:

    | `cost_source` | When | `cost_usd`, as the budgets count it |
    | --- | --- | --- |
    | `lower_bound` | at least one model of the turn is in the price list | those calls' tokens at the list prices; the turn cost at least this |
    | `lower_bound` | the client started, and no call's usage was read | 0; the turn cost at least this |
    | `not_known` | calls were read, and no model of them is in the price list | the turn's budget, `turn_budget_usd`, in place of the cost |
    | `no_call` | the client did not start, sent no `init` event, or was refused its authentication before any call | 0, the turn's cost |

    `cost_note` says what a lower bound leaves out: `no call's usage was
    read`, or the models and kinds of token without a price. A token
    count is a whole number in plain digits, at most 10 million; any other
    value, one with a sign, a fraction or an exponent included, counts 0. A
    lower bound is only ever rounded down: to a whole millionth of a dollar
    in the record, where an exact millionth may read one lower, and to a
    whole cent in words. The ledger says the same in words, such as `at least $0.31` or `cost not
    known (counted as $2.00)`.
  - **A turn the launcher did not see end** (the launcher was killed or
    crashed) is counted once, at the launcher's next start. If the turn's
    record is already in `logs/turns.jsonl`, that record's cost counts.
    Otherwise the turn is recorded as `interrupted`, with the cost its raw
    stream shows, by the table above, with two differences. A stream
    without an `init` event is a `lower_bound` of 0, because nobody saw the
    client end; only a turn without a stream file is `no_call`, since the
    client starts after the file is created. And a stream file that could
    not be created or read is `not_known`. The budget counted for
    `not_known` is the one the turn was started with. aicrewd gets the
    report at that start, or before the next turn. An older launcher could
    record a `not_known` turn at a budget above the ceiling: such a record
    counts as 10,000 USD in the home and on aicrewd, and its line in the log
    stays. A report it left waiting is sent as 10,000 too. The home keeps
    the higher figure it had counted, on the day of the turn; aicrewd counts
    the report on the day it arrives, as every late report. Limits:
    - On macOS nothing ends the client with its launcher, so it may go on
      and spend. The record then says "at least" the cost up to the last
      line the launcher copied, and nothing says how much came after.
    - A turn that opened its attempt and was cut before its record counts
      on the day and not on the attempt.
    - The attempt's ledger in the next brief has no line for such a turn, so
      the worker does not see its cost there. The budgets count it.
  - **The client's figure** is kept, never summed, as `client_total_usd`.
  - **The sums:** the attempt's and the day's spend add up the turns' own
    costs.
  - **Older records:** records written before this version carry the
    running total in `cost_usd`, without a `cost_source`. They are not
    rewritten.
- **The raw stream** of each turn is kept in `logs/turns/<turn id>.jsonl`,
  owner-only. It is the home's own log of the turn and never leaves the
  host (D7).
- **The loop's state** is `state/turns.json`, nonsecret: each attempt's
  turns, cost and progress, the cost per day, and any hold. The costs are
  a cache of the totals aicrewd keeps: each turn's cost is reported to
  aicrewd after the turn, a report that does not reach it is kept (the
  last 50) and sent again before the next turn, and a home with no figure
  for the day or the attempt reads aicrewd's totals before the budgets are
  checked (CREW-CONTRACT.md, "The turns' costs"). The attempt's
  task snapshot is `state/attempts/<attempt>/task.json` ("The turn brief"
  above).

**While idle,** the loop also reads the watched pull requests every 60 s
("Forge events").

**The smoke** with real Claude Code is
`go test -tags realclaude -run TestRealClaudeTurns ./internal/agent`, with
a logged-in `claude` on PATH. It uses a disposable home and aicrewd in the
test. A message gives one turn that reads the inbox and acknowledges it; a
second gives another turn, a fresh conversation; idle ticks give no turn. `AICREW_SMOKE_KEEP=DIR` keeps the turns' logs.

### The member's host

Three rules belong to the host a member runs on. The launcher carries them
out, for `serve` and for `run`. It sets variables and reports. It limits no
process, and it deletes nothing it did not write.

**Temporary files.** For each turn, each client `run` starts and each
command the launcher runs for the member (an automation's `run()`, the
team's declared commands), the launcher sets `TMPDIR`, `TMP`, `TEMP` and
`CLAUDE_CODE_TMPDIR` to `HOME/work/tmp`. `check` starts its client probes
the same way. All four are set on every system, because no reader knows them
all: programs on Linux and macOS read `TMPDIR`, most on Windows read `TMP` or
`TEMP`, Git Bash's `mktemp` reads `TMPDIR` alone, and Claude Code keeps its
own files in `/tmp` on macOS unless `CLAUDE_CODE_TMPDIR` names another folder
(https://code.claude.com/docs/en/env-vars). A value the launcher's own
environment has, from the service's unit for example, is replaced for these
processes only.

- The launcher makes the folder when it is missing (0700) and writes one
  small file to it, which it removes. `serve` does this again before each
  turn, so a repair needs no restart. `check` does it too.
- When the folder takes no files (it cannot be written, a file is in its
  place), no turn waits for it. The turn runs with the launcher's own
  `TMPDIR`, `TMP` and `TEMP`, and without `CLAUDE_CODE_TMPDIR`: that one
  could name the folder of a session the launcher was started from. The
  launcher's log says so once until it changes, and `check` has a notice.
- **To keep these files on another disk,** put a link to an existing folder
  in the place of `HOME/work/tmp` (on Windows, a junction). The launcher's log
  and `check` then name that folder. The launcher makes no folder outside
  the home: a link to a missing one counts as a folder that takes no files.
- **To free the room,** a person may delete `HOME/work/tmp` whole while no turn
  and no client of the member runs. The launcher never cleans it, and the
  operating system does not clean it as it may clean `/tmp`. A build that was
  killed leaves its files there.

Not covered:
- **A path written out,** such as `/tmp/x` in a script, and a program that
  reads none of the four, such as Java on Linux.
- **A run inside a container or a virtual machine** that needs a Linux
  filesystem. Its files belong inside: a folder of the host mounted there
  does not behave as one (file modes, locks, sockets), and the variables of
  the host's process do not reach it.
- **Build caches,** which are kept between runs and can grow larger than
  everything else. They do not follow these variables. Go's is `GOCACHE`:
  `go env GOCACHE` prints where it is, and `go env -w GOCACHE=DIR`, run as the
  member's user, moves it to another disk.
- **Long paths.** A Unix socket's path has at most 107 bytes on Linux and
  103 on macOS, and a test that makes one in its temporary folder has that
  much less room as `HOME/work/tmp` is long. Give a home a short path.

**The home's disk.** `check` prints `home disk:` with the free room and the
size of the disk that holds the home, as the member's user may use them: a
quota, and what the system keeps for root, count as used. With less than 10
percent free it adds a warning beside the status line. It never blocks. A
disk that cannot be read is a notice. The disk of a linked `work/tmp` or of a
build cache is not reported.

**The load limit** is how many threads the member's builds and tests may use
together. It is one field of the home's `agent.json`:

```json
{"host": {"threads": 4}}
```

- **The default** is half of the processors Go sees, and at least 1. A
  container's processor quota counts, and so does `GOMAXPROCS` in the
  launcher's environment. Two members on one host each have
  their own limit, so divide the host's processors between them.
- **Where the member reads it:** each turn's brief has the number `agent.json`
  gives at that turn. In an interactive session, `session status` prints it
  under `host`. `check` prints `host load limit:`.
- **It is guidance.** Nothing stops a member that uses more, and the commands
  the launcher runs itself are not told the number.
- **A value that is not used:** 0, a negative number, one above the host's
  processors, or one of the wrong kind (`"4"`, `4.0`, `true`, a list, an
  object). The default is used, the launcher's log warns at its start and
  once when the object's text changes, and `check` has a notice. `host` is
  read in small letters only: another spelling is not seen, and `check` then
  prints the default.

### Driving steps: `aicrew-agent step`

The launcher drives every attempt step for its client, which never holds the
session token or a coordination proof. The client (the model, or a script in
its conversation) asks the launcher for one step at a time:

```sh
aicrew-agent step claim   --body - < claim.json
aicrew-agent step work    --attempt A1 --task T1 --body '{"intent":"submit","detail":"https://forge.example/pr/12"}'
aicrew-agent step release --attempt A1 --task T1 --body '{"target":"BLOCKED","blocker":"waiting on design"}'
aicrew-agent step confirm-stop --attempt A1
aicrew-agent step pending
aicrew-agent step recover
aicrew-agent step offer --repository https://github.com/team/app --process --body - < offer.json
```

`--repository CLONE_URL`, on `offer` and `claim` only, fills the body's
`repository` object: the `url` (when the body names none), the forge's
`kind` (from the home's credential for that host, when the body names
none), the `default_branch`, and that branch's head as the `base_commit`,
read through the forge with the home's own credential for that host
(`join --cred`). It prints what it resolved on stderr. What the body names
is kept: a given `base_commit` is never replaced, and the `branch` and the
`access` are always the body's. aicrewd compares `kind`, `url` and
`access` with the repository the hub binds to the project
(`repository_mismatch`). A host the home holds no credential for is refused
with the `join --cred` command that fixes it.

`--process`, on `offer` only, fills the body's `process` pin (`repo`, the
full `commit`, `manifest`) and its `instruction_digest` from the hub's
current process selection for the body's `task.project_id`. It runs
`aimem process pin -p PROJECT --json` from the home's root with the home's
aimem installation, so the coordinator needs no clone of the process
repository and no route to it: the hub checks its stored set against the
selection and hashes the manifest. The client's team session
(`AIMEM_TEAM_SESSION`) is kept, so a member reads under its team's grant;
without one the home's own credential reads. It needs aimem 0.10.18 or
later, the first that reads a pin under a team session. It prints the pin
it filled on stderr. A body that names both `process` and
`instruction_digest` is kept as it is; one that names only one of them is
refused, since the hub's digest need not be its pin's. A project with no
selection, a selection without a stored set, or a refused credential ends
the step with aimem's reason, and nothing is sent.

- **Operations.** The reservation steps `offer`, `claim`, `accept`,
  `withdraw`, `work`, `release` and `finalize` take the begin route's body
  (`docs/CREW-CONTRACT.md`, "Attempt steps"). `offer` and `claim` create
  their attempt and name the task in the body. The others need `--attempt`
  and the aimem task's `--task`. The local steps `decline`, `review`,
  `answer`, `stop`, `confirm-stop` and `confirm-delivery` need only
  `--attempt` and their body.
  A reservation step whose body names a field twice, or spells one in another
  way, is `refused` with the code `invalid_request` before anything is read,
  recorded or sent (`docs/CREW-CONTRACT.md`, "A JSON body names each field
  once"). A body on stdin has at most 256 KiB; `step` refuses a longer one and
  exits 2.
  `pending` lists the recorded steps, and `recover` finishes them.
- **Finding the launcher.** `--home` defaults to `AICREW_AGENT_HOME`, which
  `run` sets in its client's environment only, to the agent home's absolute
  path. The launcher listens on the Unix socket `state/step.sock` of that
  home. The socket exists only while `run` runs. Without it, `step` exits 1
  and says that no launcher serves the home. A client of another agent home
  reaches only that home's launcher. When the launcher stops, it interrupts
  the step in progress, which stays recorded, and answers its caller
  `failed`. A reservation step of which nothing was sent yet, because it
  waited for the one before it or was still being prepared, is not recorded,
  and its answer says so. The launcher does not wait for a request that has
  not arrived whole, nor longer than 5 seconds for a caller to read its
  answer.
- **Privacy.** The socket is reachable only through `state/`, which the
  launcher makes private before listening and then verifies:
  - on Unix, mode 0700, with the socket at 0600;
  - on Windows, a protected DACL for the current user, SYSTEM and
    Administrators, which the socket inherits. The socket's own inherited
    DACL is what refuses other accounts, since an account allowed to
    bypass traverse checking reaches a file by its path whatever its
    directory allows.

  An existing `state/` is restricted the same way. If the launcher cannot
  make it private, or cannot listen (a Unix socket's path is limited to
  about 104 bytes), it logs a warning and runs the client without the
  channel. Nothing secret crosses the socket: an answer carries the step's
  outcome, never the token or a proof.
- **What the launcher does.** For a reservation step, the launcher:
  1. begins the step under an `Idempotency-Key`, which it records first;
  2. records the step;
  3. composes aimem's body from the begin's values, with the task's
     complete content read through `aimem mcp` `get_task`;
  4. sends it with `aimem reservation OP --task T --key K`, with the body,
     and any proof, on stdin only;
  5. settles the step.

  If the task's revision moved since the begin, nothing is sent, and the
  step is refused as `stale_revision`. Steps run one at a time.
- **Pending records.** Each step in flight is recorded in
  `state/steps/<begin key>.json` (0600, replaced atomically). The record
  holds the phase, the request, the attempt, the step's nonsecret values
  and the proof's SHA-256, never the proof or the token. A settled step's
  record is removed. A pending settlement keeps it.
- **Recovery.** `run` finishes the recorded steps in the background as soon
  as it serves the channel, and `step recover` does so on request. Each
  step is finished with its recorded begin key and aimem key:
  - a step aimem has not answered begins again under the same key, for a
    replacement proof, then is sent;
  - a step aimem answered is settled;
  - a first begin that aicrewd refuses (not retryably) keeps no record. A
    refusal during recovery says nothing about an earlier begin whose answer
    was lost, so the launcher asks aicrewd, by the begin key, what became of
    the step (`docs/CREW-CONTRACT.md`, "The end of a step").

  The launcher asks at most once for each record in each recovery, when
  aicrewd refuses the begin of a record without a step, or the settle of a
  record, and the refusal is final. A refused session token is not: it says
  nothing about the step, and the record waits for the next recovery. By the
  answer:
  - the step never began: the record is removed, and `step recover` says so
    with aicrewd's refusal (`refused`). aicrewd accepts no later begin under
    that key, so a request still on its way begins nothing. Begin the step
    again only if it is still wanted;
  - the step settled: the record is removed, and the outcome is told as
    after a settle;
  - the step is pending: the launcher records the attempt and the request
    key and settles it. If aicrewd takes no settle from this session either,
    as after the member left the attempt's team, the record stays
    (`pending`), and a recovery after aicrewd has settled the step ends it.

  Otherwise the record is kept, `step recover` answers `failed` with the
  refusal's code, and `next_action` says why:
  - aicrewd could not be asked, or its answer was not complete: the next
    recovery asks again;
  - this aicrewd is older than the question: upgrade it, and the next
    recovery asks again;
  - aicrewd has the begin but no outcome of it, or answers about another
    attempt or request than the recorded one. No command makes the first.
    The second needs two faults together, and a store that an aicrewd from
    before this question wrote: one key that began a step in each of two
    sessions, and a refused settle of the first. Asking again does not
    help while the cause lasts, and the record stays until a person removes
    its file.

  A kept record does not hold up the others, nor the member's later steps.
  The launcher logs each record that a recovery ended or kept by its route
  and task, with the outcome, the refusal's code, the error or `pending`,
  and never by its begin key. When a record's file cannot be read,
  replaced or removed, the error names the operation and the system's
  reason, not the file, whose name is the key; `aicrew-agent step pending`
  shows the member the whole record, its key included. While a record of a
  `submit` that has begun is kept, a later submit of the same attempt that
  is refused with `attempt_state` is answered as if the first were still in
  flight.
- **Answers.** `step` prints one JSON answer, whose fields are `ok`,
  `status`, `result`, and `error` with `code`, `message`, `retryable` and
  `next_action`. Its exit codes:
  - 0: `done`, committed or answered;
  - 3: `refused`, by aicrewd or aimem, settled as not committed, or found
    by a recovery never to have begun;
  - 4: `pending`, recorded but not settled; run `step recover` later;
  - 1: `failed`, meaning no launcher, or aicrewd, aimem or the channel
    failed;
  - 2: usage.

  The answer itself has a `next_action` where there is something to do. A
  committed offer has one while a pause holds its worker: it says that the
  worker or the team is paused and that the offer waits until the resume,
  unless a turn that still runs accepts it, and names the
  withdraw command with both IDs. An offer or a claim that aimem refused
  because the task is not READY names the task and who may triage it. `step
  recover` says the same of an offer or a claim that it finishes. An offer
  that `run` finishes in the background prints nothing, so its pause is not
  told; `aicrew-agent attempts` shows the offer as open.

### Cloning with the member's credential: `aicrew-agent clone`

```sh
aicrew-agent clone --repository https://github.com/team/app --attempt A1   --base 0123456789abcdef0123456789abcdef01234567 --branch attempt/A1
```

It works with the member's own credential for the repository's host, which
`join --cred` provisioned (`docs/proposals/PILOT-1-FOLLOWUPS.md`, 3.4):

- **The clone** is `repos/<service>/<owner>/<name>` (the host encoded as in
  the credential reference), made once and reused by later attempts. A
  directory there that clones another repository is refused.
- **The credential helper.** The clone's own git configuration resets any
  inherited credential helper and names `aicrew-agent git-credential --home
  <home>`, which git runs when it needs a credential for the host. The
  helper answers on git's pipe only, with the account and the token read
  from `creds/` through `agent.json`; on a terminal it refuses. The token
  never appears in a URL, a git configuration, a process argument or the
  output.
- **The commit identity** of the clone is the member's account on that host,
  with the address the forge reported: commits and pushes from the attempt's
  worktree are the member's.
- **The worktree** is `worktrees/<attempt>`, a new branch at the base commit,
  after a fetch. An existing worktree for the attempt, a base the repository
  lacks, or a branch git refuses stops the command.
- Only https clone URLs are taken: the member's credential is an https
  token. The repository, base and branch are given as flags, and the member
  takes them from its offer: the attempt carries its repository, base commit
  and branch (01a105fa-337e). `clone` reads nothing from the attempt
  itself.

### Pull requests with the member's credential: `aicrew-agent forge pr`

```sh
aicrew-agent forge pr open --title "Fix the parser" --body-file pr.md --draft
aicrew-agent forge pr show --pr 12
aicrew-agent forge pr label add --pr 12 review-this
aicrew-agent forge pr label remove --pr 12 hands-reviewed
aicrew-agent forge pr comment --pr 12 --body-file note.md
aicrew-agent forge pr review --pr 12 --body-file review.md
aicrew-agent forge pr ready --pr 12
```

A member pushes its branch with the clone's credential helper. It opens,
reads, labels, comments on and marks ready the pull request with the same
credential, through these commands. Before them, no product command used that
credential for a pull request, and a worker that had pushed its branch
correctly blocked: `gh` holds another account, and handling the token by
hand is forbidden. ROLES.md, `/crew-submit` and `/crew-review` use these
commands and say never to use `gh`, `tea`, `glab` or a forge's API with a
credential.

- **The repository** is the current directory's `origin`, so the commands
  run in the attempt's worktree. `--repository URL` names another. The
  credential is the home's own for the repository's host, read through
  `agent.json` as the credential helper reads it.
- **The token** is read in the command's own process. It never appears in
  an argument, the output or an error. As for every forge call, a redirect
  to another host is refused.
- **A review is posted with `review`, and its header is the command's.**
  The gates read a member's review in one form only: the first line
  `[oh-code-review (LEVEL) review] reviewed at head FULL_SHA`, a line
  `VERDICT` with the verdict alone on the next line, and the line
  `Review: oh-code-review (LEVEL) via CLIENT`. The product's reader
  (`internal/forge/content.go`), the review skill set's `gates` and the
  delivery check all read that form. The first team's worker wrote a header
  of its own on pull request #279, and no gate counted its review
  (01a1fa07-5db2). So `review` writes the header line itself:
  - The file must not begin with a header of its own. It needs exactly one
    line `VERDICT` with `READY_FOR_HUMAN_MERGE`, `RETURN_TO_IMPLEMENTATION`
    or `REVIEW_COULD_NOT_RUN` alone on the next non-blank line, and exactly
    one attribution line at level high, max or ultra. The header takes that
    level. The line `VERDICT` is counted in code blocks and indented lines
    too, where the skill set's delivery check and `gates` also find it, so a
    review shows that layout as an example only after `> `. The posted text
    must also give the review's verdict to those two readers' own patterns
    (`skillVerdictWord` and `skillReady`, ported from the skill set), which
    allow only spaces and tabs around `VERDICT` and the word, and both
    commands refuse a carriage return without a line feed after it. A link into an agent's session or conversation is refused: on
    an agent client's own host, or a path holding `/conversations/ID` on
    any host.
  - Before it posts, the command reads the exact text it would post with
    the product's reader, `forge.ReadReview`, which is how the pull
    request's content is read for the launcher too: the text cleaned, its
    first 32 KiB, the header, and the first line starting with "verdict" in
    any case, inside a code block too. It posts only when that reader finds
    a local review at the attribution's level, at the head, with the word
    on the review's `VERDICT` line. Otherwise it refuses, naming the line
    the reader took, or saying that the verdict lies past the first 32 KiB.
    A quoted line (`> `) is not read as a verdict, so a review may quote
    another's.
  - The head is the commit the review read: the worktree's `HEAD`, or
    `--head SHA` (a full commit id), which `--repository` requires, since
    then no worktree names it. The command refuses when the pull request's
    head on the forge is another commit, and names both. A review stamped
    with a head it did not read would be worse than one that is not
    counted. The coordinator, which has no worktree on the worker's branch,
    posts with `--head`.
  - `comment` first refuses any body the product's reader
    (`forge.ReadReview`) counts as a review, whatever its head, reviewer
    or verdict; the reader trims the first line, so an indented header is
    counted too. Both `comment` and `review` refuse a header line
    (`[NAME] reviewed at head SHA`) on any line but the one `review` writes,
    fenced, indented or in an HTML comment too, since the skill set's gates
    and delivery check read a header there; a header shown as an example
    goes after `> `.
  - Beyond that, `comment` refuses a body that is a review: its first non-empty line
    shaped like a header (`[NAME] reviewed at head`, any name, after an
    optional `#`, `*` or `_`), or a `VERDICT` line with a verdict word on
    the next non-blank line or after `VERDICT:`. The refusal names
    `review`, and says to quote another's review line by line after `> `.
    A quoted line and a code block count for neither rule, so a comment
    may quote the external review's verdict. A code block is a fenced one,
    which closes only on its opening's character at least as long, or a
    line indented four spaces or a tab. An ordinary comment and a
    base-only delta note pass.
  - Both post one new comment, or nothing, on the pull request named, in
    the repository of the worktree's `origin` or `--repository`, with the
    home's own credential. They never label, mark ready, submit, edit or
    delete, and what counts as a review for the gates does not change.
- **A credential is never posted.** A body file in the home's `creds/` is
  refused unread, whether named directly or through a link. Every input
  that holds the host's token is refused as soon as the token is read,
  before an error could quote it or a request send it. That covers the
  repository's path, the title, body, head and base, the labels, and the
  comment. Everything the command prints passes through a filter that
  replaces each of the home's recorded forge tokens. This covers an input
  quoted before any check, such as a body file's name or a host without a
  credential.
- **Each command prints** the pull request's number and URL first. Then it
  prints the title, the state (open, closed or merged, and draft), the head
  branch and commit, the base, the merge commit once merged, the labels,
  a new comment's URL, and `watch:`, whether the launcher now watches the
  pull request for forge events ("Forge events", above) or why not.
  `--json` prints the same as one object.
- **`show` prints the content** as well (`docs/DESIGN-TURNS.md`, 4.1), so a
  member never reads the forge another way to learn why it was woken:
  - **the checks** of the head commit: each GitHub check run (every page)
    and commit status, Gitea commit status or GitLab job of the head
    pipeline, with its state and the forge's own conclusion;
  - **a failed job's log excerpt**, at most 8 KiB, from ten lines before the
    first line that reads as a failure (`--- FAIL`, `FAIL`, `panic:`,
    `error:`), else the runner's `##[error]`, else the log's end, with
    timestamps and terminal escapes removed. GitHub Actions jobs and GitLab
    jobs offer their logs; GitHub's redirect to a signed address is
    followed without the token, which never leaves the forge's host. A
    commit status, Gitea's included, another app's check run, a refused log
    and failed jobs past the fifth say why there is no excerpt;
  - **the comments**, oldest first, with their author, time and body (at
    most 32 KiB each): conversation comments, submitted reviews with their
    state, and inline comments with their file and line, at most ten pages
    of each list. GitLab's system notes and Gitea's review requests are
    left out. A body whose first line is a review header
    (`[oh-code-review (LEVEL) review] reviewed at head SHA` or
    `[hands-bot review] reviewed at head SHA`) is marked as the local or the
    external review, and whether it names the head.

  Every body and excerpt is printed indented under its heading.
- **`open`.** The head is the checkout's branch unless `--head` names one,
  and the base is the repository's default branch unless `--base` names
  one. `--draft` sets GitHub's draft flag. Gitea and GitLab take no draft
  flag on create, so there it prefixes the title with `WIP: ` (Gitea) or
  `Draft: ` (GitLab), unless the title already has one. A forge's refusal
  is reported with the forge's own message.
- **`open` again, after an answer that came too late.** The command waits
  20 seconds for each answer of the forge, which can make the pull request and answer
  later. The error then says that the forge may have opened it, and to run
  the same command again. The forge refuses a second pull request for the
  same branches (409 on Gitea and GitLab, 422 on GitHub), and only after
  such a refusal the command looks for the first:
  - It answers with a pull request that is open, from the same branch of
    this repository itself into the same base, and opened by the home's own
    account. Where several members share one forge account, the branch is
    what tells them apart. It says "It was open already: nothing was opened, and its title
    and body are unchanged." (`existing` in `--json`), and shows the head
    commit, which follows the branch. Its title, URL and labels are cut to
    300 bytes and a mark each.
  - Otherwise the forge's refusal stands: for another account's pull
    request, one from a fork's branch of the same name, or a refusal for
    another reason. Nothing of another account's pull request is printed
    beyond the forge's own refusal, at most 300 bytes and a mark. After a
    closed or merged one, or beside one into another base, a new pull request
    is opened; where the forge refuses it all the same, its refusal stands.
  - It reads at most 25 pages of 20 open pull requests, and takes at most
    20 seconds for all of its requests together. When it ends at one of
    these limits, or a read fails, the refusal says that it was not found
    out whether the member's own is open.
  - An answer cut off while its body was read counts as a forge that could
    not be reached. An answer whose JSON value is longer than 1 MiB, or one
    that is not JSON, such as a proxy's page, is named as that; the same
    advice follows, since the forge may have done its part.
- **`label`** adds or removes labels the repository, or on Gitea and GitLab
  its organization or group, already defines. It never creates a label:
  GitHub and GitLab would create an unknown one, so each is read first, and
  an unknown label stops the command before anything changes. Removing a
  label the pull request does not carry changes nothing.
- **`comment`** posts the file's text, or standard input's for `-`. A body
  or comment is UTF-8 of at most 256 KiB.
- **`ready`** marks a draft ready once the gates are green. On GitHub it
  drops the draft flag through GraphQL's `markPullRequestReadyForReview`,
  since the REST API cannot. In every dialect it drops the draft prefixes
  of the title, in any case: `WIP:`, `[WIP]`, `Draft:`, `[Draft]` and
  `(Draft)`. That is how Gitea and GitLab mark a draft, and how a process
  may mark one on GitHub. A pull request that is ready already is not
  written. A closed or merged one is refused, and so is a title that is
  nothing but a draft prefix. The pilot's coordinator had to answer that
  marking ready "needs a person"; it needs none, while the merge stays a
  person's.
- **Not here:** merging, which stays a person's, pull requests across forks,
  and creating labels.

### An offer's instruction digest: `aicrew-agent digest`

```sh
aicrew-agent digest --repository https://github.com/team/process --commit 0123456789abcdef0123456789abcdef01234567 --manifest processes/delivery.yaml
```

It prints the instruction digest of a process pin: `sha256:` and the
lowercase hex SHA-256 of the manifest's exact bytes at the pinned commit.
A worker computes it to verify an offer before accepting, and a coordinator
to make one.

- **The clone** is the process repository's own clone under `repos/`, made
  and reused as `aicrew-agent clone` makes one, with no checkout. The
  command fetches it, and fetches the pinned commit by name when no branch
  holds it.
- **The credential helper** is the same per-clone helper. It answers with
  the home's credential for the host when `join --cred` provisioned one,
  and with nothing otherwise, so a public process repository needs no
  credential. The worker never handles a token to verify an offer, and the
  token never appears in a URL, a configuration, an argument or the output.
- **Refusals.** An ssh pin (the home's credential is an https token), a
  commit that is not a full commit ID, a manifest path that is not a clean
  relative path, and a directory with no `agent.json` are refused before
  anything is fetched. A refused fetch, a commit the repository lacks and a
  manifest it lacks stop the command with that reason and no digest. The
  worker then declines the offer.
- `--json` adds the clone, the commit and the manifest.

### Escalations: `aicrew-agent escalate` and `aicrew escalations`

The coordinator raises a question it cannot settle within its role, through
the launcher, as it takes a step (`docs/CREW-CONTRACT.md`, "Escalations"):

```sh
aicrew-agent escalate --body - < escalation.json
```

The body is the request's JSON: `task`, `category`, `question`, `context`,
two to four `options` with their consequences, `recommendation`, `blocked`
and `urgency`. The exit codes are `step`'s.

Before raising a question, the coordinator lists the open (unanswered)
escalations through the launcher, and never raises one that an open
escalation already asks:

```sh
aicrew-agent escalations [--json]   # GET /v1/crew/escalations, every page
```

- **The coordinator** sees every open escalation of its team, whoever
  raised it.
- **Any other member** sees only those it raised itself.
- **Paging:** the route answers 20 to a page, with `next` naming the
  following page's `after`. The command follows every page.
- **What a page holds:** each item names the escalation, its task,
  category, urgency and question. Its context, options and answer are left
  out, so even a page of the largest questions stays within the launcher's
  256 KiB reply bound.

ROLES.md's "How to escalate" and `/crew-escalate` both start with this
check.

The architect, or the operator, reads and answers:

```sh
bin/aicrew escalations list [--team TEAM] [--open]
bin/aicrew escalations show --id ID
bin/aicrew escalations answer --id ID --decision TEXT --rationale TEXT
bin/aicrew escalations wait [--team TEAM] [--interval SECONDS] [--seen FILE]
```

- **Who can run them:** they take the operator credential or an architect
  credential in the token file. A team is named by its ID, because
  resolving a name reads the team routes, which an architect credential
  does not reach.
- **The ID:** `show` and `answer` take the full ID that `list` prints, or a
  prefix of it, such as the 13-character short form used for tasks and
  attempts. The prefix must be at least 8 characters and start exactly
  one escalation's ID. An ambiguous prefix is refused, and the refusal
  lists the IDs it starts, at most 10.
- **Once only:** an answer is recorded once.
- **Who answered:** the record's `answered_by` names the credential the
  answer came with: `operator:aicrew-operator` under the operator
  credential, `architect:<credential ID>` under an architect credential.
- **The operator's own command line:** the operator answers without any
  session, where the operator's `aicrew` commands run (BRING-UP.md,
  "Where the operator's `aicrew` commands run"), as the operator's login:

  ```sh
  aicrew escalations list --open
  aicrew escalations show --id ID
  aicrew escalations answer --id ID --decision TEXT --rationale TEXT
  ```

  The answer is recorded with `answered_by` `operator:aicrew-operator`, and
  the audit has the call under the `operator` caller kind. The question is
  read on the board too, in the task's `[escalation.request ID]` comment,
  but it is answered here: the board's page writes no answer. This is one
  client of aicrewd's answer route, which an architect directory's session
  uses as well. The record tells this answer apart only by custody: an AI
  session that can read the operator credential's file answers under the
  same name (DESIGN-OPERATOR-SEAT.md, section 1).
- **The mirror:** `answer` prints the recorded escalation as JSON on
  standard output and, on standard error, the comment to paste on the
  task, whose first line is `[escalation.answer ID]` with the full ID,
  followed by the decision and the rationale, each on one line (line
  breaks in them become spaces; the record keeps them). A person pastes it on the
  board; aicrew does not post it, and nothing checks that it was posted.
  The members act on the recorded answer, never on the comment.
- **The wait** tells the architect's session of a new escalation without a
  command run by hand (`docs/DESIGN-CONTROL-PLANE.md`, section 7.7). It is
  a client command on the list route, with no route of its own.
  - It reads the open escalations every `--interval` seconds: 60 by
    default, and a value under 15 is refused as a usage error (exit 2).
  - It returns (exit 0) as soon as an open escalation is not in the
    directory's seen set. It prints one line for each such escalation,
    oldest first: the short ID, the team, the task, the category, the
    urgency and the question, with terminal escapes and line breaks
    removed.
  - A failed read is retried. Five in a row end the wait with exit 1 and
    the last error.
  - The seen set is a JSON file: `--seen`, else
    `$AICREW_ESCALATIONS_SEEN`, else `state/escalations-seen.json` under
    the current directory. The architect directory's settings name its
    `state/escalations-seen.json`, never `creds/`.
  - The set holds what the directory was told of and is still open.
    Answered escalations leave it on each read of every team; a wait
    narrowed with `--team` sees only that team, so it drops nothing.
    Restarting the wait keeps the set. Each directory has its own set, so each directory is told once.
    A set that is not valid JSON is refused, not overwritten.
  - Only the directory's newest wait records anything. A wait writes its
    owner mark into the set as it starts. An older wait that finds another
    owner on its next read ends with exit 3, recording and printing
    nothing ("A wait left behind", under the architect directory).
  - On Windows a wait can meet the set while another wait has it open or is
    replacing it. Windows then refuses the step ("access denied" or a
    sharing violation), or the set is missing for a moment beside the other
    wait's temporary file (`<set>.<number>.tmp`). The wait tries again
    every 10 ms, and it gives up only after at least 50 tries and at least
    2 seconds, whichever comes later. Refusals and looks for a missing set
    have this limit each, and each is spent once in a step.
    - A set that stays refused ends the wait with exit 1 and Windows' error.
    - A temporary file that stays while the set is missing was left by a
      killed wait: the set is then taken as absent. A set that the same step
      has found, and that goes missing when some or all of the looks are
      used, may be in another wait's replace when the looks end: the step is
      then tried again as after a refusal.
    - The most tries seen in ordinary contention was 13, so the 50 make a
      false end unlikely, not impossible. When one try takes 444 ms, the
      slowest seen, one limit is reached after about 23 seconds, and a step
      that meets both ends after about 45 seconds.
    - Linux and macOS replace a file that is open, so nothing is retried
      there.
  - The list answers at most 200 open escalations, newest first. With more
    open, the oldest are left out of each answer and are told only as
    newer ones are answered. An answer of 200 rows is taken as cut, so an
    escalation missing from it is never dropped from the set as answered.
  - Being told is not handling it. Only the recorded answer ends an
    escalation.
- **Delivery:** the answer reaches the coordinator's inbox, and the blocked
  member's, as a lifecycle message carrying the escalation. It is an
  ordinary inbox message: under the turns model, the launcher's wake sees
  it in `GET /v1/crew/inbox/pending` and starts the member's turn, whose
  trigger names the message; the turn reads and acknowledges it
  (CREW-CONTRACT.md, "Escalations"). The pilot simulation's cases E1 and
  E2 show this for both recipients.
- **The task comment:** mirroring the request and the answer on the task,
  as comments headed `[escalation.request ID]` and `[escalation.answer ID]`,
  is the members' and the architect's guidance. A comment authorizes
  nothing.
- **The coordinator's guidance:** the coordinator's section of the managed
  `docs/ROLES.md` and `/crew-escalate` say the following:
  - it does not talk to a human;
  - it always escalates OPERATOR-SEAT's floor (architecture, wire,
    security, risk, merge, deploy), scope, cross_repo, intent, and
    anything it cannot classify;
  - it settles process, implementation, environment (inside the worktree
    only) and retry itself, within the project's process. That is
    OPERATOR-SEAT's `default` mode, since no team policy exists yet;
  - it mirrors each request on the task;
  - it carries on with other work while a request is open, and acts on the
    answer's message;
  - when its handoff claims a pause, it raises one `intent` escalation ("am
    I paused?") and meanwhile proceeds with triage. Every member's rules
    say that a pause written in a handoff has no authority: only the team's
    state on aicrewd pauses (D12, C1).

  A test keeps those categories equal to the ones aicrewd accepts.

### A coordinator's open attempts: `aicrew-agent attempts`

When a coordinator's session starts, under `run` or `session start`, the
launcher reads the team's open attempts from aicrewd (`GET
/v1/crew/attempts`). It records them in the home's
`state/open-attempts.md` before the client starts. `session start` also
prints them on stderr. The first instruction, `/crew-start`, START.md and
the coordinator's section of ROLES.md ("Reconcile first") send the
coordinator to that file before anything else.

Each attempt has its task, worker and state, and a next action:
- **An offer that can no longer be accepted:** withdraw it, then offer the
  task again. That is an offer that is stale (made under an earlier
  coordinator session), expired or declined.
- **A live offer:** wait for the worker.
- **A running attempt:** follow it.
- **An attempt with a pending step:** recover the step.

A failed read is written to the file too, so the file never shows an
earlier session's list as this one's. The current list is read through
the launcher:

```sh
aicrew-agent attempts           # the team's open attempts, one line each
aicrew-agent attempts --json
```

Only the team's coordinator may read it. A worker's start records nothing.

### The team's members: `aicrew-agent members`

An offer names its worker by agent ID (`worker_agent_id`). The coordinator
reads the IDs through the launcher, which lists the team's members from
aicrewd (`GET /v1/crew/capabilities`) with the repositories each member's
last capability report verified:

```sh
aicrew-agent members            # one line each: agent ID, label (role), verified repositories
aicrew-agent members --json
```

The offer step in ROLES.md, `/crew-offer` and the `capability_missing`
refusal of an offer name the command. Any member of the team may read it.

### Reading the inbox: `aicrew-agent inbox`

Offers, acceptances, submissions, stops and other lifecycle messages reach
a member's team inbox, each naming its attempt; a worker accepts an offer by
the attempt ID its inbox shows, and reads the offer's base commit, branch,
process pin, instruction digest and expiry from the offer's message. The
agent home's managed `docs/ROLES.md` teaches each role these steps. The client reads it through the launcher,
which holds the session, like a step:

```sh
aicrew-agent inbox                 # the oldest unacknowledged messages, 20 at most
aicrew-agent inbox --limit 50 --json
aicrew-agent inbox --ack ID,ID      # acknowledge what was handled
```

- A message stays in every later read until it is acknowledged, so a
  crash between reading and acting loses nothing; the next page comes once
  the current one is acknowledged.
- A page holds at most `--limit` messages and at most 128 KiB of JSON, and
  always at least one message; only the messages returned are recorded as
  delivered.
- Only messages the inbox delivered can be acknowledged
  (`message_not_delivered` otherwise); acknowledging twice reports them as
  `already`.
- Exit codes and the no-launcher failure are `step`'s.
- aicrewd serves it as `GET /v1/crew/inbox` and `POST /v1/crew/inbox/ack`
  (`docs/CREW-CONTRACT.md`, "Client session API").

## Releasing

A release is a `vX.Y.Z` tag on a commit of main. Cutting it is the
operator's decision. `.github/workflows/release.yml` builds and publishes it;
`scripts/release.sh` holds the steps, and CI runs its build and its tests on
every pull request (`release-build`), publishing nothing.

**The CHANGELOG rule.**
- Ordinary pull requests do not edit `CHANGELOG.md`. Parallel pull requests
  would collide on it, and resolving that collision turns a base-only update
  into an edited one, which costs a new review.
- One release-preparation pull request writes the version's section,
  `## [X.Y.Z] - YYYY-MM-DD`, from the titles of the pull requests merged since
  the last tag. That section is the release's notes. Its upgrade steps
  show the Windows member one-liner in both forms, as "Installing and
  upgrading" does: the bare `irm ... | iex` for a PowerShell window that is
  already open, and the `powershell -NoProfile ...` form for cmd or the
  Run dialog.
- The workflow refuses a tag whose section is missing.
- The release-preparation pull request carries the label
  `e2e-real-aimem`, and its `real-aimem` check (workflow
  `e2e (real aimem)`) must be green at its head
  (`docs/E2E-REAL-AIMEM.md`, "In CI"). The label starts the run, and a
  push reruns it.
- The release-preparation pull request also carries the label
  `pilot-sim`, and the four jobs of the workflow `pilot simulation`
  (`docs/E2E-PILOT-SIM.md`, "In CI") must be green at its head:
  `pilot-sim` (the cycles and the cases), `pilot-sim-upgrade`,
  `pilot-sim-upgrade-below-minimum` and `pilot-sim-queue` (the queue
  scenario in strict mode: two tasks in a row, and a task filed on an
  empty board, each offered within the bound, and no turn while the board
  is empty). This is the whole simulation that a release needs once
  (`docs/E2E-PILOT-SIM.md`, "Which run a pull request needs").
- The pilot simulation's upgrade check (`pilot-sim-upgrade`,
  `docs/E2E-PILOT-SIM.md`, "The upgrade scenario") upgrades the previous
  release to the tree under test, and nothing has to be moved after a
  release: the previous release is the newest `vX.Y.Z` tag merged into
  HEAD that does not sit on HEAD itself and was published, so a tag whose
  release run failed is passed over (`PILOTSIM_PREVIOUS` overrides it for
  a run by hand). So a release-preparation pull request upgrades from
  the last release, and main's tagged commit upgrades from the release
  before it, never from itself.

**Cutting a release:**

1. Merge the release-preparation pull request (the CHANGELOG section).
2. Tag main and push the tag:

   ```sh
   git fetch origin && git tag -a vX.Y.Z origin/main -m "aicrew X.Y.Z" && git push origin vX.Y.Z
   ```

3. The workflow checks the release, refusing it when:
   - the tag is not `vX.Y.Z` (no pre-release or build suffix);
   - its commit is not on main;
   - the section is missing;
   - the release already exists;
   - the tag no longer points at the commit the run started at (it was
     moved after the start), since the attestation names that commit.

   The publish job also refuses to publish when it cannot read the tags
   from the forge to decide "latest".

   It then runs the tests, builds and checks that the built `aicrew-agent`
   reports exactly the tag, in a job with read access only. A second job
   tests and builds the same commit on macOS and checks its sums there; a
   Mac-only failure stops the release.
   The build job hands its files over as an artifact. A check job, which
   holds no permission at all, downloads it and checks:
   - `SHA256SUMS` and the notes are the ones the build job produced (their
     digests travel as job outputs, apart from the files);
   - every file matches its line in `SHA256SUMS`;
   - the files are exactly the ones `SHA256SUMS` lists.

   The publish job runs once the build, macOS and the check have passed.
   It is the only job allowed to write and to sign, and it checks out
   nothing and runs no code from the repository. It downloads the files
   itself and runs the same checks on them: the very steps of the check
   job, by YAML alias, so the two cannot drift. It then attests the build
   provenance of every file, `SHA256SUMS` included, and creates the
   release with all of them in one step. A release is marked latest only
   when no higher tag exists.
4. Running the workflow by hand republishes an **existing** tag after a
   failed run. It never creates a tag. The attestation names the ref the run
   started from, so a run that publishes starts from its tag, and a run
   started from anything else is refused before any runner builds:

   ```sh
   gh workflow run release.yml --ref vX.Y.Z -f tag=vX.Y.Z -f dry_run=false
   ```

   Such a run executes the workflow and `scripts/release.sh` as they are at
   the tag. A workflow broken at a tag is fixed in the next version, not
   by republishing the tag from main.

   With `dry_run` (the default), started from main, it checks, builds,
   stamps and prints the sums of a tag that need not exist yet, main's tip
   standing in, and attests and publishes nothing. Use it before the first
   real tag, and after a change to the release workflow or to an action it
   uses:

   ```sh
   gh workflow run release.yml --ref main -f tag=vX.Y.Z
   ```

   What a dry run covers, and what only a release covers:
   - A dry run runs everything up to the publishing job: the ref guard,
     the release checks, the tests and the build on Linux and macOS, the
     upload of the artifact, and the check job, which downloads it and
     runs the publishing job's three checks.
   - Only a release runs the publishing job itself: its own download and
     the same checks again, the attestation and `gh release create`.

   Its sums are not the release's, by design. Go stamps the main module's
   version from the VCS tag (`go version -m` shows
   `mod github.com/BlackVS/aicrew v0.1.0` in a released binary), and a dry run
   builds before the tag exists. So every binary differs while `LICENSE`
   matches (v0.1.0: dry run 37019427980 and release run 37019971021, same
   commit and Go version, all 15 binary digests different). A dry run proves
   the build, the checks and the asset list, not the digests. The published
   sums are reproduced by rebuilding from the tag with the same Go version and
   the same flags (`-trimpath`, `-s -w`, `CGO_ENABLED=0`, an unmodified tree).

**What is published:**
- `aicrewd`, `aicrew` and `aicrew-agent` for linux/amd64, linux/arm64,
  darwin/amd64, darwin/arm64 and windows/amd64, as single binaries named
  `<binary>-<os>-<arch>` (`.exe` on Windows);
- `LICENSE`;
- `SHA256SUMS` over every other asset.

The notes end with the license URL and its `Required Notice:` lines. Each
binary is stamped with the tag through
`-ldflags "-X github.com/BlackVS/aicrew/internal/version.Override=vX.Y.Z"`,
and reports it with `aicrewd -version`, `aicrew version` and
`aicrew-agent version` (`--json` for the build as JSON).

**Verifying a download.** In the directory holding the downloaded assets and
`SHA256SUMS`:

- Linux:

  ```sh
  sha256sum --ignore-missing -c SHA256SUMS
  ```

- macOS:

  ```sh
  shasum -a 256 --ignore-missing -c SHA256SUMS
  ```

- Windows (PowerShell), for each downloaded file, here `aicrew-agent-windows-amd64.exe`:

  ```powershell
  $h = (Get-FileHash aicrew-agent-windows-amd64.exe -Algorithm SHA256).Hash.ToLower()
  if (-not (Select-String -Path SHA256SUMS -Pattern "^$h\s+aicrew-agent-windows-amd64.exe$" -Quiet)) { throw 'checksum mismatch' }
  ```

Then the binary's version must be the release's.

**Verifying who built it.** `SHA256SUMS` shows that a download arrived as
published, not who built it: one who could change an asset could change the
sums with it. Every published file, `SHA256SUMS` included, carries a build
attestation that ties it to this repository's release workflow at the run's
tag. GitHub's CLI checks it:

```sh
gh attestation verify aicrew-agent-linux-amd64 --repo BlackVS/aicrew
gh attestation verify SHA256SUMS --repo BlackVS/aicrew
```

Releases up to 0.10.0 carry no attestation.

**The workflows' actions.** Every action in `.github/workflows` is named by
a full commit SHA with its version in a comment, and every checkout sets
`persist-credentials: false`; dependabot updates the pins in that form, and
`internal/installer/release_workflow_test.go` fails on an action named any
other way or a checkout that keeps the token. Dependabot groups the
actions' updates: one pull request a week carries every pin it moves, with
a table of the versions. Its review checks the 7-day rule for each action
in that table (the release's date and the commit its tag points at), and a
group with one action younger than 7 days waits as a whole.
