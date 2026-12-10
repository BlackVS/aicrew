# The boundary on a member's host

Status: **design for review** (task `01a25e29-a4be`). Nothing here is
implemented. It lays out two variants side by side and does not choose one:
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

**A finding from the code.** No turn runs inside the client's own sandbox
today: the turn settings the code writes carry no `sandbox` key
(`internal/agent/homeaimem.go`, `turnSettings`), and Claude Code's sandbox is
off by default (section 3).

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
5. Read the home's guidance (A7) and write `H/docs/HANDOFF.md` (C3).
6. Use the client's login (A9) and the model provider's network.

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
`failIfUnavailable` and `allowUnsandboxedCommands: false`, would keep a
turn's shell commands from writing outside the worktree and from reading a
path we deny. It does not cover the file tools, MCP servers or hooks (C5),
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

**What changes, by need (section 2).**

1. *The working copy.* A worktree of the launcher's clone shares its
   `.git`, whose objects, refs, config and hooks the turn user would then
   need to write. Instead each attempt gets its own clone owned by the turn
   user (or a worktree of a clone that only the turn user owns). The
   launcher never runs git inside a directory the turn user can write: its
   own operations (`update_base` and the others, `internal/agent/automation.go`)
   stay in its own clone. One of them reaches into the attempt's worktree
   today: `update_base` fast-forwards it to the new head when it is clean
   (`internal/agent/automation.go:942`). Under A that becomes a step the
   turn does itself, or a note in the step's answer that the branch moved.
   git's `safe.directory` check refuses to operate in a repository owned
   by another user, which makes a slip here fail loudly.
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
4. *The steps.* `step.sock` moves to a directory the two users share
   through a group (for example the socket 0660 in a directory 0750 owned
   by the launcher user and that group). The rest of `H/state/` stays the
   launcher user's alone. Every call on the socket already comes from a
   turn today; what the step server checks of a call is unchanged by the
   move, and its review against a caller of another user is part of
   implementation task 2.
5. *The guidance and the handoff.* A7 and A8 stay readable by the turn user.
   `H/docs/HANDOFF.md` (C3) becomes a file in the shared area that the turn
   user writes and the launcher reads; the launcher already reads it as the
   agent's text, not as an instruction.
6. *Starting the turn as the other user.* The launcher cannot switch users
   by itself. The options:
   - **S1.** A sudoers rule lets the launcher user run exactly one command
     as the turn user (`aicrew-agent turn-exec …`), with no password.
   - **S2.** A small turn runner runs as the turn user under a system unit
     (owned by root), and the launcher hands it each turn over a socket.
   - Running the launcher as root and dropping privileges is not proposed:
     it puts a root daemon on every member host.

**The client's own sandbox in A.** Optional and additive: with it on,
a turn's shell commands are also kept inside the working copy (C3), which
narrows what the turn user's home exposes.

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

## 6. The installer's and the upgrade's writes, per variant

Today `boot.sh` runs as the member user with no root (it holds no `sudo`)
and writes A1; it then restarts the services (`aicrew-agent service start
--all --upgrade`, `boot.sh:270`). `join` and its rerun write A3 (through
aimem), A5 to A8, B1, B2 and the layout. aimem's installer writes A2 and
A9's hooks.

| Write | Variant A | Variant B |
| --- | --- | --- |
| First install | **Changes:** root once, to create the turn user, the shared group, S1's sudoers rule or S2's unit, and the shared directories. The rest runs as the launcher user as today. | **Changes:** root, to create the root-owned directories, the system unit and the root-owned `H` (or settings directory). |
| `boot.sh` upgrade of A1 | Works unchanged, as the launcher user. | **Breaks:** the binaries are root-owned; the upgrade needs root every time. |
| `join` rerun: managed files A7, A8 | Works unchanged (launcher user); the turn user reads them. | **Breaks:** they are root-owned; the managed update needs root. |
| Skills install and update (A3, `aimem skills install`) | Works unchanged, as the launcher user. | **Breaks:** the skills live in a root-owned directory; the install needs root, and the binary's embedded digests must match the installed release. |
| Service install and restart (A5) | Works for the launcher's unit; S2 adds a system unit (root, once). | **Changes:** a system unit; install and restart need root. |
| Forge credential (B1) and aimem provision (B2) | Works, as the launcher user; P2 adds the turn user's own token; M2 adds the turn user's own aimem state. | Works unchanged. |
| Clone and worktree (A6) | **Changes:** each attempt gets a clone owned by the turn user; the launcher's clone stays its own. | Works unchanged (and stays writable by the turn). |
| Client install and login (A9) | **Changes:** the client is installed for, and logged in as, the turn user. | Works unchanged. |
| aimem's installer (A2, A9 hooks) | **Changes:** the hooks go into the turn user's client settings. | **Changes:** aimem's binary must be root-owned or out of the launcher's `PATH`. |

## 7. Side by side

| | Variant A: two users | Variant B: one user, root-owned trusted files |
| --- | --- | --- |
| Turn cannot change what the launcher runs | yes: A1 to A8 are the other user's | yes for A1, A3, A5, A7, A8 if every parent directory is out of reach; not for the clones' config and hooks (A6) |
| Turn cannot read the forge credential | yes with P1 or P2; no with P3 | **no** |
| Turn cannot forge the launcher's state | yes | **no** |
| Skill checksum before the merge step | possible as a second measure | required, its digests out of the user's reach |
| Root on the member host | once, at install | at install and at every upgrade of a trusted file |
| New product parts | the turn user's start (S1 or S2), the push (P1 or P2), aimem's path (M1 or M2), the shared socket and handoff, per-attempt clones, `check` for both users | root-owned layout, system unit, the binary's skill digests, `check` for ownership |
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
the boundary) and reports `blocked` when a path the turn must not write is
writable by the turn's user: under A by the turn user, under B by the
member user. It reads metadata only, as the measurement above did.

## 11. The implementation tasks that follow

Named per variant, none finer than S; the ones marked **required** come
before the first run of a team in which the product merges (criterion 5).

Variant A:
1. **Required.** The installer's two-user setup and `check`'s host check
   (section 10). M.
2. **Required.** Starting the turn as the turn user (S1 or S2), with the
   shared step socket and handoff. M.
3. **Required.** Per-attempt clones owned by the turn user, and the push
   (P1 or P2). M.
4. **Required.** aimem's path for the turn (M1 or M2), with aimem's
   dependency if M1 needs one. S.
5. The skill checksum before the merge step, if decision 3 says so. S.
6. Turn settings with Claude Code's sandbox on where it is available, if
   decision 4 says so. S.

Variant B:
1. **Required.** The root-owned layout (binaries, skills, settings, system
   unit) in the installer and `join`, and `check`'s host check. M.
2. **Required.** The skill checksum before the merge step, with the
   per-file digests embedded in the binary. S.
3. **Required.** The upgrade path through root for every trusted file. S.
4. Turn settings with Claude Code's sandbox on where it is available, if
   decision 4 says so. S.
