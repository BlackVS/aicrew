# The boundary on a member's host

Status: **design for review** (task `01a25e29-a4be`). Nothing here is
implemented. Section 3 awaits the observed lab run, one per client: until
it is recorded, its statements are the clients' documentation only. It lays out two variants side by side and does not choose one:
the owner picks the variant (section 8), and no implementation task is set
READY before he accepts the design.

**The ground.** The owner's decision of 2026-12-10, after pull request 329
(the skills guard) came back three times: aicrew does not try to control a
member's shell commands by reading them. Each member works on its own host
under its own system user, and what a turn must not change is made
unwritable by a correctly set up host. The command guard
(`internal/agent/guard.go`) and the client's deny patterns stay as a first
line that catches mistakes; nothing below depends on them.

**Bounds.**
- Threat model: a member's model that tries to change what its launcher
  trusts, or to use the launcher's credential, with any shell command.
- Fault model: one turn of a member, on a host set up by the product's own
  installer.
- Non-goals: no implementation here; no reading of shell command lines as a
  means of control; no change on the workstation.

**The edge of the claim.** Sections 2a and 4 rest on two finite lists read
from the code: every `aicrew-agent` command a turn is told to run (section
2a), and every place where the launcher itself runs git or a command, or
opens a file by name, in what the turn's user owns or writes under A
(section 4, "The launcher in the turn's area"). A command or a place that
is not on these lists is outside this document's claim.

**The level of this document.** Each row of the two lists says what must
hold under each variant: who obtains a fact, who may read or write a path,
and what is refused. How a row is built (the call, the modes of each new
file, the handling of each failure) is fixed in the bounds of the
implementation task that carries the row (section 11), and is reviewed
there with its code. A row whose stated outcome is wrong or unsafe is this
document's defect; a mechanism the row does not fix is not.

**Sources.** A statement about what the code does names the file and line
it is read from, at commit `c7df6b7`. "Measured" means the architect's
metadata read of 2026-12-10 on a worker member's host of the first team,
aicrew-agent v0.11.5 (stat and find only, no file content). A statement
about a client's sandbox names the page it is read from, and is marked
"documented, not yet observed" until the lab run of section 3 is recorded.

Names used below: **U** is the member's OS user's home, **H** the agent
home (`U/aicrew/agents/<member>` on the measured host), **the turn** one
run of the client that the launcher starts (`internal/agent/turnclaude.go:101`).

## 1. What the launcher trusts and what it keeps secret, today

Every path below is written by the product's installer, by `join`, or by
the launcher. Group A is code or configuration that runs with the
launcher's or the turn's authority. Group B is secret. Group C is state
the launcher reads back and acts on.

| # | Path | Written by (code) | Mode the code sets | Measured |
| --- | --- | --- | --- | --- |
| A1 | `U/.local/bin/aicrew-agent`, `aicrew` | `boot.sh` (`chmod 755`, then rename: `boot.sh:234`, `:246`), into `AICREW_BIN_DIR` | file 755; directory from `mkdir -p` | files 755; `U/.local/bin` 775 |
| A2 | the `aimem` binary | aimem's installer | aimem's | 755, in `U/.local/bin` |
| A3 | `H/.claude/skills/forge-gates/…`, `…/verify-delivery/…`, and the version record `.ai-skills.json` | `join` through `aimem skills install -p <project> --tool claude` (`internal/agent/joinskills.go:328`) | aimem's | `skills` 755; skill directories 700; scripts 755 or 644; record 644 |
| A4 | `U/.claude/skills` (the fallback the merge step also searches: `skillDirs`, `internal/agent/check.go:641`) | the client | the client's | 775; holds no forge-gates or verify-delivery |
| A5 | the launcher's systemd user unit, `U/.config/systemd/user/<name>.service` | `aicrew-agent service` (`internal/service/backend.go:97`, `WriteAtomic`) | directory 0700, file 0600 | directory 775, file 600 |
| A6 | `H/repos/<service>/<owner>/<repo>/.git/config` and `.git/hooks/` (the worktrees `H/worktrees/<attempt>` share that `.git`) | `join`'s clone (`internal/agent/clone.go:159`, `:179`): `credential.helper = aicrew-agent git-credential …` | `repos/`, `worktrees/` 0755 (`clone.go:132`, `:173`); the rest git's | owner and repo directories 700, `.git` 700, `config` 600, `hooks` 700 with samples only |
| A7 | `H/.claude/settings.json`, `H/.claude/turn-settings.json`, `H/.claude/turn-settings-coordinator.json`, `H/.claude/commands/*`, `H/AGENTS.md`, `H/CLAUDE.md`, `H/docs/START.md`, `H/docs/ROLES.md`, `H/agent.json` | `join` (`internal/agent/home.go` `homeFiles`; `managedfiles`) | 0644 when created (`managedfiles.go:141`), 0600 after a managed update (`WriteAtomic`, `CreateTemp`) | settings 600; commands 644 or 600; AGENTS.md, CLAUDE.md, START.md 644; ROLES.md, agent.json 600 |
| A8 | `H/.mcp.json` (Claude Code) or `H/opencode.json` (OpenCode): the `aimem` entry, which names the program every turn starts | `join` (`internal/agent/wiring.go:46`) | as A7 | present |
| A9 | `U/.claude/settings.json` (aimem's installer adds `Stop` and `StopFailure` hooks there: `docs/BRING-UP.md`, step 5), `U/.claude/`, `U/.claude.json` (the client's login) | aimem's installer; the client | theirs | `.claude` 775; both files 600 |
| B1 | `H/creds/` with the forge credential `H/creds/<file>` and the aimem CA copy | `join` (`privatefile.MakeDir`; `writeSecretFile`, `internal/agent/forgecred.go:439`; `provision.go:94`) | 0700; files 0600 | 700; one file 600 |
| B2 | `H/aimem/`: the home's aimem state and the member credential `aimem hub credential` wrote, and the socket `aimem.sock` | `join` (`privateDirs`, `home.go:29`); aimem | 0700 | 700; one file 600, three directories 700 |
| C1 | `H/state/`: `session.json`, step records, `step.sock`, turn, wake, team, points, pulls, stops and handoff state, the automation and mechanics logs | the launcher (`state.go`, `steps.go`, `stepserver.go:180`, and others) | 0700; files 0600; socket 0600 | 700; ten files 600, a socket 600, three directories 700 |
| C2 | `H/logs/` and the per-turn logs | the launcher (`serve.go:763`) | `logs` 0755; per-turn 0700 and 0600 | 755; three files 600, one directory 700 |
| C3 | `H/docs/HANDOFF.md` | the agent, and the launcher (its CURRENT ATTEMPT section: `internal/agent/handoff.go:294`) | 0600 after the launcher's write | 600 |

`H/work/` is created by the layout (`home.go:28`) and is not read or written
by the launcher. The automations the launcher runs come from the binary
(embedded defaults) and from the repository's `automations/` at the base
branch's merged commit, read through git (`internal/agent/automationsources.go`),
so they add no path beyond A1 and A6.

**What the measurement shows.** On the measured host everything above is
owned by the member's one OS user (and its group of one); the umask is 0002;
nothing is owned by root. The modes protect the files from other users,
never from the member's own processes. A turn runs as that same user, so
today a turn can:
- replace the scripts the merge step runs (A3) or the interpreter it finds:
  the launcher runs them as `python -I` (`internal/agent/delivery.go:930`),
  which ignores the user site and `PYTHON*` variables, but it finds
  `python3` on its `PATH` (`delivery.go:909`), and `U/.local/bin` (A1) is
  writable by the user;
- rewrite the launcher's binary (A1), its unit (A5), a clone's config or
  hooks (A6), its own settings, deny patterns and hooks (A7, A8, A9);
- read the forge credential (B1), directly or through the clone's
  credential helper (A6), which by design gives the credential to whoever
  runs git: that is how the turn pushes today;
- forge or remove the launcher's state (C1).

**A finding from the code.** The turn settings the code writes carry no
`sandbox` key (`internal/agent/homeaimem.go`, `turnSettings`), so our
settings do not turn Claude Code's sandbox on, and its documented default,
off (section 3, C1), applies. A turn also starts in the home, not in the
worktree: the launcher runs the client with `H` as its working directory
(`internal/agent/serve.go:537`, `internal/agent/turnclaude.go:102`).

## 2. What a turn legitimately needs from the host

Any boundary must leave these working; they are read from the roles'
instructions (`internal/agent/roles.go`) and the code:

1. Read and write its attempt's worktree, `H/worktrees/<attempt>`, and
   commit there. A commit writes objects and refs into the shared `.git`
   of the clone (A6).
2. Push its branch to the forge without force (`docs/WORKSPACE.md`, the
   command guard's push rules). Today: plain `git push` through the
   clone's credential helper, which reads B1.
3. Reach aimem through the `aimem mcp` server the client starts from A8,
   with `AIMEM_STATE_DIR` and `AIMEM_SOCKET` pointing at B2.
4. Call the launcher's steps (`aicrew-agent step …`) through
   `H/state/step.sock` (C1).
5. Use the forge's API for its pull request. The roles have the turn run
   `aicrew-agent forge pr open|show|label|comment|review|ready` itself: the
   worker opens, labels, comments on, reviews and marks ready its own pull
   request, and the coordinator reads, reviews, labels and marks ready the
   pull request it reviews (`internal/agent/commands.go:116` to `:123`,
   `:163` to `:172`, and ROLES.md's rule at `:321`). Each of those commands
   reads the home's forge credential (B1) as whoever runs it.
6. Read the home's guidance (A7) and write `H/docs/HANDOFF.md` (C3).
7. Use the client's login (A9) and the model provider's network.

## 2a. The commands a turn is told to run

Read from the slash commands (`internal/agent/commands.go`), ROLES.md and
the brief (`internal/agent/roles.go`, `internal/agent/brief*.go`) and
START.md (`internal/agent/home.go`). Each row gives what the command reads
or writes as its caller, and what it becomes under each variant.

| # | Command | Reads or writes, as its caller | Under A | Under B |
| --- | --- | --- | --- | --- |
| T1 | `inbox [--json\|--ack]`, `escalations`, `escalate --body -`, `members`, `attempts` | the step socket only (`cmd/aicrew-agent/{inbox,escalations,escalate,members,attempts}.go`, `CallStep`) | the shared socket (section 4, change 4) | unchanged |
| T2 | `step <op>` | the step socket; with `--repository` on an offer or a claim, B1 and the forge (`ResolveBase`, `forgecred.go:484`; `step.go:87`); with `--process` on an offer, A7 and the home's aimem with B2 (`step.go:43` to `:48`) | the launcher resolves the base and the pin inside the step | unchanged |
| T3 | `session status` | A7, C1's session and team records, a lock in C1, and the home's aimem with B2 (`cmd/aicrew-agent/main.go:394` to `:407`) | answered by a step over the socket | unchanged |
| T4 | reading `state/open-attempts.md` (the coordinator is told to: `commands.go:34`, `roles.go:146`, `home.go:348`) | C1 | the roles point at `attempts` (T1) only | unchanged |
| T5 | `digest` | fetches the process repository into `H/repos` with the clone's helper (B1), writes A6 (`internal/agent/digest.go:52` to `:102`) | the launcher obtains the digest as a step; the turn reads no B1 | unchanged |
| T6 | `clone --repository --attempt --base --branch` | writes A6 and `H/worktrees`, reads B1 through the helper to fetch (`clone.go:114` to `:179`) | the per-attempt clone is the turn user's, and is filled without the turn reading B1 (section 4, change 1) | unchanged |
| T7 | `forge pr open\|show\|label\|comment\|review\|ready` | B1 (`cmd/aicrew-agent/forge.go:145`) | launcher steps checked to the attempt's own pull request (section 4, change 5) | unchanged |
| T8 | `check`, from which the turn reads its effective set (`commands.go:303`) | A1 to A9, the client's user configuration and the skills; runs the client discovery and the home's aimem with B2 | the effective set comes from a step; `check` run as the turn user judges the turn user's view, not the launcher's | unchanged |
| T9 | `git-credential`, run by git for every fetch and push in a clone (A6's helper) | B1 | no helper in the turn user's clone reads B1; the fetch and the push follow section 4, changes 1 and 2 | unchanged |

Beside the commands: `git push` and `git fetch` in the worktree go through
T9; `aimem mcp` (A8, B2) is section 4, change 3; the turn writes
`H/docs/HANDOFF.md` (C3) under change 7.

Not rows: the turn is told not to run `session start`, `session leave`,
`run` and `serve` (`commands.go:39`, `:79`). `join` appears in the turn's
texts only as a note on who manages a file (`home.go:287`, `:360`), and
`service start` and `run --client` only as how a person started this home
(`home.go:327` to `:329`); none of them is an instruction to the turn.

## 3. What the clients' own sandboxes add, on Linux

The check knows two clients, Claude Code and OpenCode
(`internal/agent/check.go:31`); the turn loop starts Claude Code
(`internal/agent/turnclaude.go:101`). Every statement here is **documented,
not yet observed**. The lab run that observes each one (one run per client)
needs the owner's word, because a headless turn that runs shell commands
needs tools allowed for that run. Its results replace this mark. Known from
the lab already: bubblewrap and socat are absent there, and Claude Code
2.1.337 and OpenCode v2.4.2 are installed.

**Claude Code** (https://code.claude.com/docs/en/sandboxing):
- C1. "The sandbox is off by default." It is turned on by `sandbox.enabled`
  in a settings file.
- C2. On Linux it needs bubblewrap and socat. "When the platform doesn't
  support the sandbox or the dependency check at startup fails, Claude
  Code runs commands without sandboxing", unless
  `sandbox.failIfUnavailable` is true.
- C3. "By default, sandboxed commands can write to the current working
  directory, the per-user temp directory, and any directories you've
  added."
- C4. Reads: "Most of the machine, except common credential locations such
  as ~/.ssh and ~/.aws." `H/creds/` is not such a location; a
  `sandbox.filesystem.denyRead` entry is needed for it.
- C5. "The sandbox covers shell commands only. Claude's file tools, MCP
  servers, and command hooks run outside it." Also: "A denyRead entry
  doesn't stop the Read tool"; the file tools follow the permission rules
  instead.
- C6. After a blocked command, Claude "may retry the command with the
  `dangerouslyDisableSandbox` parameter"; `"allowUnsandboxedCommands": false`
  turns that retry off.
- C7. Network: "Connections go through a proxy on your machine that checks
  each host against your allowed domains, which start empty."

**OpenCode** (https://opencode.ai/docs/permissions/):
- O1. Permissions are rules (`allow`, `deny`, `ask`) checked by the client.
  "`shell` runs with the host user's filesystem, process, and network
  authority." The page describes no operating-system sandbox; the rest of
  its documentation was not searched for one.
- O2. "The default policy allows `external_directory`, so external paths
  are not prompted unless you add a rule."

**What follows for this design.** Claude Code's sandbox, turned on with
`failIfUnavailable` and `allowUnsandboxedCommands: false`, would let a
turn's shell commands write only in their working directory, the per-user
temporary directory and the directories added to it (C3), and keep them
from reading a path we deny (C4). Today that working directory is the whole
home `H`, not the worktree, so the sandbox alone would still let a shell
command write every file of section 1 that lives in `H`. To narrow it to
the worktree, the turn settings would name the worktree in
`sandbox.filesystem.allowWrite` and the rest of `H` in `denyWrite`, or the
launcher would start the turn in the worktree. It does not cover the file tools, MCP servers or hooks (C5),
which keep the user's full authority, and it depends on two packages a
member host may lack (C2). OpenCode adds no such layer (O1). A client's
sandbox is therefore a second measure in either variant below, never the
boundary: the boundary must hold with any client and with the sandbox
absent.

## 4. Variant A: two system users

**The layout.** The member's host gets two OS users:
- the **launcher user**, which runs `aicrew-agent serve` and owns A1 to A8,
  B1, B2 and C1, C2. The turn's user can read what a turn must read (A7,
  A8, the skills' guidance) and write none of it;
- the **turn user**, which runs every turn of the client. It owns its own
  home (its client login, A9, lives there) and the attempt's working copy.
  It cannot read B1 or C1.

The parent directories matter as much as the files: a user who can write a
directory can rename any file in it away and put its own in its place,
whatever the file's owner. So every directory on the path to a trusted file
is the launcher user's (or root's) and not writable by the turn user.

**Files the turn must read.** The settings the client is started with
(`--settings`, `internal/agent/turnclaude.go:86`), the rest of A7, A8 and
the skills' guidance must stay readable by the turn user after every write,
not only after the first. Today a managed update replaces a file through a
temporary file, which leaves it 0600 (`managedfiles.go:119` to `:135`; the
measured host shows the settings at 600), and the measured skill
directories are 0700 (row A3). Under A, after every write by any writer of
these files (`join`'s managed writer, the skills install), each file is
readable and each of its directories traversable by the turn user, and
none is writable by it. The installer task carries this, and `check` tests
it (section 10).

**What changes, by need (section 2).**

1. *The working copy.* A worktree of the launcher's clone shares its
   `.git`, whose objects, refs, config and hooks the turn user would then
   need to write. Instead each attempt gets its own clone owned by the turn
   user (or a worktree of a clone that only the turn user owns). The
   launcher never runs git inside a directory the turn user can write: its
   own operations (`update_base` and the others, `internal/agent/automation.go`)
   stay in its own clone. One of them reaches into the attempt's worktree
   today: `update_base` fast-forwards it to the new head when it is clean
   (`internal/agent/automation.go:942`). Under A the launcher writes nothing
   in the turn's working copy, and the turn moves it to the new head itself
   (L3). git's `safe.directory` check refuses to operate in a repository
   owned by another user, which makes a slip here fail loudly. The turn's
   clone is filled without the turn reading B1 (section 2a, T6).
2. *The push: the open part.* The turn must not hold the launcher's forge
   credential. The options:
   - **P1, the launcher pushes.** The turn commits; a new step asks the
     launcher to push. The turn hands its commits over as data (a `git
     bundle` it writes into a directory both users share), and the launcher
     fetches from the bundle into its own clone and pushes. A bundle is data,
     not a repository, so no config or hook of the turn's runs. Cost: a new
     step and its failure modes (the bundle missing, the head moved), and
     the turn no longer sees push errors directly.
   - **P2, a second, narrower credential for the turn user.** The forge
     gives the turn user its own token, limited to pushing branches; the
     forge's branch protection keeps the base branch and the merge with the
     launcher's credential. Cost: two credentials per member, and the
     forges' scopes are coarse (a GitHub fine-grained token with contents
     write can push to any unprotected branch and can merge where
     protection allows it), so the protection rules become part of the
     boundary and must be checked on the forge.
   - **P3, the credential helper over the step socket.** The helper asks
     the launcher for the token at each push. This gives the token to a
     process the turn user controls, so it is equivalent to reading B1 and
     does **not** meet the threat model. It is named so that it is not
     taken by accident.
3. *aimem.* The turn's `aimem mcp` runs as the turn user. The options:
   - **M1.** It reaches the home's aimem service, which runs as the launcher
     user, through the socket (`AIMEM_SOCKET`), and holds no credential
     itself. Whether `aimem mcp` with a socket needs nothing else from the
     state directory is aimem's to confirm; this task changes nothing in
     aimem, so a needed change becomes a dependency on aimem's board.
   - **M2.** The turn user gets its own aimem state with the member's aimem
     credential. The turn then holds that credential, as it does today. It
     is the member's own identity on the board rather than the launcher's
     forge credential, so the threat model's words allow it; whether to
     accept it is the owner's call.
4. *The steps.* `step.sock` moves out of `H/state/` into a directory of its
   own. That directory is the launcher user's: the launcher creates the
   socket there and removes a stale one at a restart
   (`internal/agent/stepserver.go:168` to `:171`), and the turn user can
   write nothing in it. The turn user can traverse the directory and
   connect to the socket. On Linux connecting needs write permission on the
   socket itself, so the socket's own mode counts, not only the directory's:
   today the server refuses a directory that is not private and makes the
   socket 0600 (`stepserver.go:164`, `:180`), which a turn of another user
   could not connect to. The rest of `H/state/` stays the launcher user's
   alone. Every call on the socket already comes from a turn today; what
   the step server checks of a call is unchanged by the move, and its
   review against a caller of another user is part of implementation
   task 2.
5. *The forge's API.* Each `aicrew-agent forge pr` command (section 2,
   need 5) becomes a step the launcher performs with its own credential,
   called over the step socket. The step checks that the request concerns
   the attempt's own pull request and nothing else:
   - `open`: only from the attempt's branch, recorded by the launcher at the
     clone, into the attempt's base branch, once per attempt; the launcher
     records the pull request it opened;
   - `show`, `label`, `comment`, `review` and `ready`: only on the pull
     request recorded for the attempt. For a coordinator, that is the pull
     request submitted on an attempt it reviews. `review` keeps today's
     rule that the header names the pull request's head.
   - A request for any other pull request, branch or repository is refused
     with the reason, and the turn sees the refusal as the command's
     answer.

   This holds under P1 and P2 alike: with every `forge pr` command a
   launcher step, a turn under P2 holds push authority only, and no option
   in this document gives the turn pull-request write.
6. *Files in places the turn can write.* Every directory the turn user can
   write (its working copy, P1's bundle drop, the handoff's) follows one
   rule. The launcher writes nothing there. It reads a file there only as a
   regular file opened without following links, with a size bound. Content
   it reads is the turn's data, never an instruction or a path it acts on.
   The step socket's directory is not one of them: it is the launcher's
   own (change 4).
7. *The guidance and the handoff.* A7 and A8 stay readable by the turn user.
   `H/docs/HANDOFF.md` (C3) moves to the shared area; the turn user writes
   it and the launcher reads it under the rule above. This is a change:
   today the launcher writes the handoff's CURRENT ATTEMPT section itself
   (`internal/agent/handoff.go:294`). Under A it gives the section's opening
   text in the turn's brief, the turn writes it, and the launcher's stall
   check reads the file as data.
8. *Starting the turn as the other user.* The launcher cannot switch users
   by itself. The options:
   - **S1.** A sudoers rule lets the launcher user run exactly one command
     as the turn user (`aicrew-agent turn-exec …`), with no password.
   - **S2.** A small turn runner runs as the turn user under a system unit
     (owned by root), and the launcher hands it each turn over a socket.
   - Running the launcher as root and dropping privileges is not proposed:
     it puts a root daemon on every member host.

   The same start serves L5 and L6 below: the launcher runs the team's
   build and test commands and the automations' host commands as the turn
   user too.

**The launcher in the turn's area.** Every place where the launcher itself
runs git or a command, or opens a file by name, inside the attempt's working
copy or the handoff, read from the code; each one changes under A as the row
says. The launcher reads the turn's output only through the pipes it
opened: it writes the per-turn transcript itself from the client's output
pipe (`internal/agent/serve.go:766`), and opens no file the client writes,
neither the client's session files nor any result file.

| # | Where | What it does there | Under A |
| --- | --- | --- | --- |
| L1 | `serve.go:814` to `:830` (`head`) and `:840` to `:845` (`worktreeClean`), both in `waitingOnGates` (`serve.go:784` to `:795`) | `git rev-parse HEAD` and `git status --porcelain` in the worktree | the local head and the tracked files' state are obtained together under the turn user's authority; the launcher compares that head with the pull request's observed head as it does today; when the local facts cannot be obtained it does not wait, so a missing read costs a turn and never a stall (a commit made and not yet pushed must still cost a turn) |
| L2 | `dispatch.go:703` to `:765` (`baseOnly`, `patchIdentity`) | fetch, rev-parse, merge-base, diff and patch-id in the worktree | in the launcher's own clone |
| L3 | `automation.go`, `update_base` (`hostUpdateBase`, from `:944`, in the attempt's worktree) and `fastForward` (`:1129` to `:1136`) | merge-base, the patch identity, a `.base-update` worktree created beside the attempt's in `H/worktrees`, the push, and the fast-forward | all of it in the launcher's own clone and outside the turn's area; the launcher writes nothing in the turn's working copy, and the turn moves it to the new head itself |
| L4 | `automation.go:1185` to `:1189` (`behindBase`, called by `hostPR`, `:688`) | merge-base in the worktree | in the launcher's own clone |
| L5 | `automation.go:1220` to `:1225` (`hostRun`) | an automation script's host command runs with the worktree as its directory, as the launcher's OS user | run as the turn user (S1 or S2): files the turn controls, such as a Makefile or a script, would otherwise run as the launcher user |
| L6 | `dispatch.go:968` to `:1010` (`runCommand`) | the team's declared commands (build and test) run in the worktree under the turn's allow list, without the home's environment, as the launcher's OS user | run as the turn user (S1 or S2) |
| L7 | `automation.go:223` to `:224`, `dispatch.go:980` to `:981` | `os.Stat` of the worktree as an existence check | the check follows no link the turn placed (section 4, change 6) |
| L8 | `handoff.go:237`, `:294` (the CURRENT ATTEMPT section written), `:343` (the stall check's read), `briefhandoff.go` (the brief's read) | writes and reads `H/docs/HANDOFF.md` | change 7: the turn writes it, and the launcher reads it as data under the shared-file rule |

**The client's own sandbox in A.** Optional and additive. With it on and
the write paths named as section 3 says, a turn's shell commands are also
kept to the working copy and the temporary directory, which narrows what
the turn user's own home exposes.

## 5. Variant B: one user, with the trusted files out of its reach

**The layout.** One OS user runs both the launcher and the turn, as today.
The trusted code and configuration (A1, A3, A5, A7, A8) are owned by root
(or by another account) and read-only to that user, and so is every
directory on their path. Because the member user owns `U` and `H`, the
trusted files cannot stay inside them: a user who can write `H` can rename
`H/.claude` and create a new one. So:
- the binaries move to a root-owned directory (for example `/opt/aicrew/bin`),
  and the launcher's `PATH` names only root-owned directories, so the
  `python3` the merge step finds is the system's;
- the skills the launcher runs move to a root-owned directory outside `H`,
  and the merge step reads them there instead of through `skillDirs`;
- the launcher's unit becomes a system unit (root-owned, `User=` the
  member), because a user unit directory is the user's to write;
- the client's settings for the turn (A7, A8) move to a root-owned
  directory that the turn is started with, or `H` itself becomes
  root-owned with only the writable parts (`state`, `logs`, `repos`,
  `worktrees`, `aimem`, `creds`, `docs/HANDOFF.md`) owned by the user.

**The checksum check.** Before the merge step runs a skill script, the
launcher compares every file of the skill with the digests of the
installed release. The digests must come from somewhere the user cannot
write: the version record `.ai-skills.json` today holds only the archive's
digest and the list of skills, so the per-file digests would be embedded in
the `aicrew-agent` binary for the ai-skills release `supported.json` names,
or written by a root-owned install. A mismatch stops the merge and leaves the
pull request to a person.

**What B does not protect.** The launcher reads the forge credential (B1)
and the aimem credential (B2), and the turn runs as the same user, so the
turn can read both: B gives integrity of the trusted files, not secrecy of
the credentials. The launcher's state (C1) and its clones (A6) stay writable
by the turn: it can forge step records and plant a hook or a config line
that the launcher's own git operations then run. The client's user-level
configuration (A9) stays writable too, so a turn can add hooks to later
turns.

The turn's `aicrew-agent forge pr` commands (section 2, need 5) work
unchanged under B, with the credential the turn can read anyway. By the
lists: L1 to L4 run the launcher's git in a directory whose `.git` config
and hooks the turn can write, and L5 and L6 run commands among files the
turn controls, as the user that holds B1. B accepts these as residue.

## 6. The installer's and the upgrade's writes, per variant

Today `boot.sh` runs as the member user with no root (it holds no `sudo`)
and writes A1; it then restarts the services (`aicrew-agent service start
--all --upgrade`, `boot.sh:270`). `join` and its rerun write A3 (through
aimem), A5 to A8, B1, B2 and the layout. aimem's installer writes A2 and
A9's hooks.

| Write | Variant A | Variant B |
| --- | --- | --- |
| First install | **Changes:** root once, to create the turn user, the shared group, S1's sudoers rule or S2's unit, and the shared directories. The rest runs as the launcher user as today. | **Changes:** root, to create the root-owned directories, the system unit and the root-owned `H` (or settings directory). A root-owned `H` must also sit under ancestors the member cannot write, so not under `U` as the layout puts it today (`U/aicrew/agents/<member>`): for example `/srv/aicrew/<member>`, with only its writable parts owned by the member. |
| `boot.sh` upgrade of A1 | Works as the launcher user. Under S2 the turn runner, a system unit, must take up the new binary without root at an upgrade, or the upgrade needs root (section 7's root row counts on the former). | **Breaks:** the binaries are root-owned; the upgrade needs root every time. |
| `join` rerun: managed files A7, A8 | **Changes:** written as the launcher user; after every write each file is readable by the turn user and writable only by the launcher user (today a replace leaves it 0600; section 4, "Files the turn must read"). | **Breaks:** they are root-owned; the managed update needs root. |
| Skills install and update (A3, `aimem skills install`) | **Changes:** written as the launcher user; after every install or update the guidance is readable and its directories traversable by the turn user, writable only by the launcher user (measured today: 0700 directories). aimem writes them, so a change there is a dependency on aimem's board. | **Breaks:** the skills live in a root-owned directory; the install needs root, and the binary's embedded digests must match the installed release. |
| Service install and restart (A5) | Works for the launcher's unit; S2 adds a system unit (root, once). | **Changes:** a system unit; install and restart need root. |
| Forge credential (B1) and aimem provision (B2) | Works, as the launcher user; P2 adds the turn user's own token; M2 adds the turn user's own aimem state. | Works unchanged. |
| Clone and worktree (A6) | **Changes:** each attempt gets a clone owned by the turn user; the launcher's clone stays its own. | Works unchanged (and stays writable by the turn). |
| Client install and login (A9) | **Changes:** the client is installed for, and logged in as, the turn user. | Works unchanged. |
| The turn's forge commands (`aicrew-agent forge pr`) | **Changes:** each becomes a step the launcher performs, checked against the attempt's own pull request (section 4, change 5); the command line the roles give the turn stays. | Works unchanged. |
| aimem's installer (A2, A9 hooks) | **Changes:** the hooks go into the turn user's client settings. | **Changes:** aimem's binary must be root-owned or out of the launcher's `PATH`. |

## 7. Side by side

| | Variant A: two users | Variant B: one user, root-owned trusted files |
| --- | --- | --- |
| Turn cannot change what the launcher runs | yes: A1 to A8 are the other user's | yes for A1, A3, A5, A7, A8 if every parent directory is out of reach; not for the clones' config and hooks (A6) |
| Turn cannot read the forge credential | yes with P1 or P2; no with P3 | **no** |
| Turn cannot forge the launcher's state | yes | **no** |
| Turn's use of the forge's API | through the launcher's steps, only on the attempt's own pull request, under P1 and P2 alike (P2's token is push authority only) | direct, with the credential the turn can read |
| Skill checksum before the merge step | possible as a second measure | required, its digests out of the user's reach |
| Root on the member host | once, at install (under S2, if the runner takes up an upgraded binary without root) | at install and at every upgrade of a trusted file |
| New product parts | the turn user's start (S1 or S2), the push (P1 or P2), the forge commands as steps, aimem's path (M1 or M2), the shared socket and handoff with the shared-file rule, per-attempt clones, `check` for both users | root-owned layout, system unit, the binary's skill digests, `check` for ownership |
| Residue (section 9) | the turn user's own home and client configuration; the push option's cost | credential secrecy, state, clones, the client's user configuration |

## 8. The owner's decisions

1. Variant A or B (criterion 4 of the task is his acceptance).
2. Under A: the push (P1 or P2) and aimem's path (M1 or M2).
3. Whether the skill checksum (section 5) is also built under A, as a second
   measure.
4. Whether turns run with Claude Code's sandbox on where bubblewrap and
   socat are present, as a measure beside the variant.

## 9. Accepted residue

In both variants: anything the turn can do through the forge with the
access it is given (its branch, its pull request), through aimem with the
member's identity, and through the model provider's network. Under A: the
turn user's own home, its client login and user-level configuration, which
can change its own later turns but nothing the launcher runs. Under B: the
items of section 5's last paragraph.

## 10. How `check` verifies it

`aicrew-agent check` gains a host check that reads the ownership and mode of
every path of section 1 (and of each parent directory up to the root or to
the boundary). It reports `blocked`, naming the path and the rule, in three
cases:
- a forbidden write: a path the turn must not write is writable by the
  turn's user (under A the turn user, under B the member user);
- a forbidden read: under A, a path the turn must not read (B1, C1, and B2
  under M1) is readable by the turn user;
- a missing read: under A, a path the turn must read (its settings, A7, A8,
  the skills' guidance and their directories) is not readable or
  traversable by the turn user, or the step socket is not connectable by
  it: its directory not traversable, or the socket itself without write
  for the turn user, which a check of the directory alone would miss.
  Each stops a turn from working.

It reads metadata only, as the measurement above did.

## 11. The implementation tasks that follow

Named per variant, none finer than S; the ones marked **required** come
before the first run of a team in which the product merges (criterion 5).

Variant A:
1. **Required.** The installer's two-user setup and `check`'s host check
   (section 10). M.
2. **Required.** Starting the turn as the turn user (S1 or S2), also for
   the team's commands and the automations' host commands (L5, L6), with
   the shared step socket, the shared-file rule, and the handoff's CURRENT
   ATTEMPT section moved to the turn (section 4, changes 6 and 7; L8). M.
3. **Required.** Per-attempt clones owned by the turn user, filled
   without the launcher's credential (T6), the push (P1 or P2), the
   launcher's git moved to its own clone (L2 to L4, L7), and the review
   wait's local head and clean state obtained under the turn user's
   authority, with no wait when they cannot be obtained (L1). M.
4. **Required.** The `aicrew-agent forge pr` commands as launcher steps,
   each checked against the attempt's own pull request (section 4,
   change 5), and the other commands of section 2a that read B1, C1 or B2
   answered as steps (T2 to T5, T8). M.
5. **Required.** aimem's path for the turn (M1 or M2), with aimem's
   dependency if M1 needs one. S.
6. The skill checksum before the merge step, if decision 3 says so. S.
7. Turn settings with Claude Code's sandbox on where it is available, if
   decision 4 says so. S.

Variant B:
1. **Required.** The root-owned layout (binaries, skills, settings, system
   unit) in the installer and `join`, and `check`'s host check. M.
2. **Required.** The skill checksum before the merge step, with the
   per-file digests embedded in the binary. S.
3. **Required.** The upgrade path through root for every trusted file. S.
4. Turn settings with Claude Code's sandbox on where it is available, if
   decision 4 says so. S.
