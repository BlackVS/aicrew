# Agent workspace convention

Status: convention (task crew-workspace). `aicrew-agent join` (1a81-4)
implements the home layout, `agent.json`, the managed files and the rerun
rules; `aicrew-agent check` (1a81-5a) the client wiring and the readiness
check (DEVELOPMENT, "Joining a team" and "Checking dependencies and
clients"). Repositories, worktrees and credential files are not implemented
yet. The `aicrew-agent` binary is installed by the release's one-liners
(`boot.sh`, `boot.ps1`; DEVELOPMENT, "Installing and upgrading"), which
create no home: `join` does. The member's aimem installation in the home
follows decision D-STORE (2026-10-02).
Updated 2026-10-02.

This document fixes where an aicrew agent keeps its configuration,
credentials, guidance, recovery data, logs, repositories and worktrees, and
what a repeated setup may change. It follows the onboarding-workspace section
of the reviewed AIForge design
([DESIGN-AIFORGE.md at f47dc5a](https://github.com/BlackVS/aimem/blob/f47dc5a46f30e462ac2ed42011da30d01df33e93/docs/DESIGN-AIFORGE.md))
and stays consistent with the proposed
[identity and session context contract](https://github.com/BlackVS/aimem/blob/857f4639398eb0f014ba458b61312d057eadd7b3/docs/DESIGN-AIFORGE-CONTEXT.md).
Where a question belongs to one of those contracts, this document names it as
deferred and does not answer it.

## Agent home

An agent starts in its own home directory, never inside a project repository.
One home serves one agent installation for one OS user and may hold work for
several projects and repositories. The operator chooses the home path;
onboarding proposes a default under a common root:

| Platform | Default home |
| --- | --- |
| Linux, macOS | `~/aicrew/agents/<agent>/` |
| Windows | `%USERPROFILE%\aicrew\agents\<agent>\` |

`<agent>` is a readable local label (lowercase letters, digits and `-`, at
most 32 characters). It is not an identity: the actor is the linked aimem
user ID, and renaming the label must not change who the agent is. The label
is also independent of the model and client, both of which may change.

```text
<agent-home>/
  AGENTS.md          managed entry file; points to docs/START.md
  CLAUDE.md          managed entry file for Claude Code; imports AGENTS.md
  agent.json         nonsecret configuration
  .mcp.json          Claude Code's project MCP file; one managed aimem entry
  .claude/settings.json  managed; points every Claude Code session here at aimem/,
                         wakes the member (Stop hook, except in turns mode), runs the
                         command guard (PreToolUse, unless off), denies credential
                         reads and TLS weakening
  .claude/turn-settings.json  managed; the allow list and deny rules of a headless turn
  .claude/turn-settings-coordinator.json  managed; the same for a coordinator's turn, with triage and comments
  aimem/             the member's aimem installation; owner-only, secret
  creds/             credential material only
  docs/              agent guidance and handoff
  state/             nonsecret recovery data; owner-only, holds the step socket,
                     the team's projects (team.json), the turn loop's state (turns.json,
                     whose costs are a cache of the totals aicrewd keeps)
                     and a worker's per-turn settings with its toolchain
                     (turn-settings-worker.json); serve.lock, held by the running serve,
                     and serve.pid, its process ID
  logs/              redacted logs; turns.jsonl records each turn of the turn loop,
                     turns/<turn id>.jsonl keeps its raw stream (owner-only, never sent);
                     serve.log is the log of the home's service (aicrew-agent service)
                     guard.jsonl records the commands the command guard passed
                     without knowing the branch, and the wrapped scripts it
                     could not read (unjudged)
  work/              temporary artifacts
  repos/             clean clones, one per repository key
  worktrees/         one isolated worktree per attempt
```

Client entry files exist only because clients read instructions from their
working directory. They stay short and point to `docs/`; they never repeat
repository instructions.

`agent.json` records nonsecret facts: the layout version, the agent label,
hub aliases with the stable hub IDs they locate, the configured clients,
credential reference names (never values), and the managed-file record used
for reruns (see below). The bootstrap writes these keys and keeps every
other key as it finds it:

```json
{
  "layout": 1,
  "label": "builder",
  "aicrew": {
    "url": "https://aicrew.example:8443",
    "tls_trust_mode": "ca_dns",
    "tls_trust_value": "aicrew.example",
    "aimem_hub": "main",
    "agent_id": "01a0...",
    "team_id": "01a0..."
  },
  "clients": ["claude"],
  "managed": {"AGENTS.md": "sha256:...", "CLAUDE.md": "sha256:...", "docs/START.md": "sha256:...", "docs/ROLES.md": "sha256:...",
              ".claude/settings.json": "sha256:...", ".mcp.json#mcpServers.aimem": "sha256:..."}
}
```

- `layout` is this layout's version. A home with another version is
  reported, never migrated.
- `aicrew` is the client's section (DEVELOPMENT, "Running aicrew-agent"). Its
  `agent_id` and `team_id` are written once the invitation is redeemed; a
  home that has them is linked, to one team. `aimem_hub` is the hub alias in
  the home's aimem installation (`aimem/`), whose `hub.json` holds the
  individual credential in aimem's own storage.
- `clients` are the clients the home is for (`claude`, `opencode`); the
  check wires and verifies each.
- `managed` holds each managed file's digest at its last managed write, and
  each client's managed MCP entry (`<file>#<parent>.<name>`) the same way.

Client wiring is project-level only: `.mcp.json` (Claude Code) and
`opencode.json` (OpenCode) in the home, each with one managed `aimem` MCP
entry, and Claude Code's `.claude/settings.json` with the home's aimem
variables (below). That file also carries the Stop hook that wakes the
member (except in turns mode) and the PreToolUse command guard before every
Bash and PowerShell call ("The command guard", below). Nothing else of the
onboarding's is written there, and no user-level client configuration.

## The member's aimem installation

An aimem installation is its state root: `hub.json` with each hub's URL,
checkpoint token, individual task credential and CA path, and the team
sessions, project credentials, journals, memories, spools and local socket.
The member's whole installation lives in the home, as `aimem/`. Everything
that defines the member is then in one portable home, and the user's own
installation (`~/.local/state/aimem` by default) stays the human's. The
survey, the options and the decision (D-STORE) are recorded in
[proposals/STORAGE-MODEL.md](proposals/STORAGE-MODEL.md).

- **Provisioning.** The first `join` provisions it from the member's token
  file (or a hidden prompt) and, for a hub on a private CA, the hub's CA
  bundle, which it copies to `creds/aimem.<hub>.ca.pem` so that nothing in
  the installation points outside the home (DEVELOPMENT, "Joining a
  team").
- **`aimem/` is owner-only and secret**, like `creds/`. `join` creates it
  and restricts it, and never reads or changes its contents: aimem owns
  them. It is never backed up or synced with the home, and it is never
  committed.
- **One home is one identity per hub**, and therefore one team membership.
- **Three carriers** name the installation, each with the same two
  absolute paths: `AIMEM_STATE_DIR=<home>/aimem` and
  `AIMEM_SOCKET=<home>/aimem/aimem.sock`.
  1. **`.claude/settings.json`** (managed). Its `env` reaches every Claude
     Code session started in the home, whether by `aicrew-agent run` or by
     hand, with its hooks, MCP servers and subprocesses.
  2. **The `.mcp.json` aimem entry's `env`** (managed).
  3. **The environment `join`, `check` and `run` give every process they
     start**: each aimem call, each client probe and the launched client.
     It replaces any inherited value, so the member sets nothing in its
     shell.
- **Deny rules.** The managed `.claude/settings.json` also carries a
  `permissions.deny` list (task 01a1171d-c51c). Claude Code refuses a call
  those rules match, whatever the model decides and whatever the permission
  mode:
  - the Read and Edit tools on `creds/**` and `aimem/hub.json` (which also
    covers Write and Claude Code's own file searches);
  - the Edit tool on `.claude/skills/**` and `~/.claude/skills/**`, whose
    verify-delivery and forge-gates scripts a coordinator's launcher runs
    (CREW-CONTRACT.md, "A coordinator's delivery check"; MERGE-RULE.md, "The
    merge step");
  - a Bash or PowerShell command with a redirect (`>`) before
    `.claude/skills/` (either slash), and PowerShell's `Set-Content`,
    `Out-File` or `Add-Content` with `.claude` and `skills` after it. These
    are the command guard's skills rule's second line, below, for when the
    guard is off or fails. Matching text anywhere in the command, they also
    refuse a line with a redirect early in it and a read of a skill's file
    after it, such as `git status > /tmp/s; cat .claude/skills/x/SKILL.md`:
    run the two separately;
  - any Bash or PowerShell command naming `creds/` or `aimem/hub.json`
    (with either slash);
  - `config --global` and `config --system`;
  - `sslVerify`, `sslverify` or `GIT_SSL_NO_VERIFY`.

  Nothing in a member's role needs these. `aicrew-agent clone`, `digest`,
  `join --cred` and aimem read the credentials, and `aicrew-agent` writes
  every git setting a clone needs into that clone. The list is part of the
  managed file: a `join` rerun refreshes it, a local edit gets
  `.aicrew-new`, and `check` notes a settings file that lacks a managed
  rule.

  **In a headless turn** (`wake.mode: "turns"`, run by `aicrew-agent
  serve`), the client runs in `dontAsk` mode, and a call that neither an
  allow rule nor the client's read-only class admits is denied. The allow
  list is the managed `.claude/turn-settings.json`, passed with each turn,
  or `.claude/turn-settings-coordinator.json` for a coordinator: reads,
  searches and listings in the home, edits in `worktrees/` and of
  `docs/HANDOFF.md`, git, `aicrew-agent`, aimem's read tools (and, for the
  coordinator, its comment, triage and `aimem process|project show`), and
  the narrow rules the home adds in `agent.json`'s `turns.allow`. A
  worker whose team has a toolchain selected for a project (`aicrew team
  toolchain`, for example `dev-go`) runs instead under
  `state/turn-settings-worker.json`, which the turn loop writes from
  `state/team.json`: the same rules and the toolchain's, run in the
  worktree as `cd worktrees/NAME && COMMAND`, the one compound form the
  managed `/crew-turn` command allows. The deny rules stay above it
  (DEVELOPMENT, "Wake modes").

  **Its limit:** the rules match command text. They stop an accidental
  violation through the tools they name, as the texts' own rule asks. They
  do not stop a determined bypass through a command they do not name, such
  as a script that opens the file. Isolating the credentials from each
  other stays an OS account per member (aimem's PILOT-HUB-RUNBOOK).
- **The command guard** (task 01a16922-d552). The managed
  `.claude/settings.json` runs `aicrew-agent guard --home <home>` as a
  PreToolUse hook before every Bash and PowerShell call, in both wake modes.
  The deny rules are its second line.

  It is a safety catch against a member's mistake, not a sandbox. It reads
  only the command line of the Bash and PowerShell tools, so a script file,
  a git alias, a program the member writes, or another tool still reaches
  what it refuses. Members work without a person, and a false refusal stops
  the turn, so the guard refuses only what reaches beyond the member's own
  work.

  Deny rules match a command's spelling. The guard instead judges what each
  command does:
  - It splits the command line on `;`, `&`, `&&`, `|`, `||`, newlines and
    parentheses, outside quotes.
  - It judges a command substitution as commands of its own: `$(…)`, also
    inside double quotes, backquotes in bash, and in PowerShell any
    `(…)` or `@(…)`, such as `(Resolve-Path x)`. The command it sits in
    keeps its words around it, so `rm $(pwd) -rf` and
    `Remove-Item (Resolve-Path ..) -Recurse` are still recursive deletes,
    of a path the guard cannot read.
  - In bash, a substitution and a `( … )` group are subshells: a `cd`
    inside one stays inside it, as in bash, so in
    `(cd build && pwd); rm -rf ../x` the delete is judged from the starting
    directory. PowerShell runs `(…)` in the same scope, so a
    `Set-Location` inside one holds after it.
  - It looks inside `bash`/`sh -c`, `eval`, `powershell`/`pwsh -Command` (or
    a bare command), `Invoke-Expression` and `cmd /c`.
  - It skips variable assignments and leaders (`sudo`, `env`, `xargs`,
    `timeout`, `nice` and similar) with their options and values, such as
    `sudo -u user` or `env -u NAME`. It reads `env -S` as a command line.
  - It follows `cd`, `Set-Location`, `env -C` and `sudo -D`, and a
    `git switch` or `git checkout` of a branch earlier in the call, in any
    directory of the same worktree: in `git switch main && git reset --hard`,
    the reset is judged on `main`.

  With git's global options (`-C`, `-c`, `--git-dir=…`) before the
  subcommand and flags in any order or cluster, it refuses on any branch:
  - `git push` with `--force`, `--force-with-lease`, `--delete`, `--prune`,
    `--mirror`, `--no-verify` or a `+` or `:` refspec;
  - `git commit --no-verify|-n`, `git filter-branch|filter-repo` and
    `git update-ref -d`;
  - `git branch -D` of `main`, `master` or the default branch;
  - a recursive delete (`rm -r` in any form, `Remove-Item` and its aliases
    with `-Recurse`, `rmdir|rd|del /s`, `find -delete`) of a path outside
    the directory the call starts in, of that directory itself, of `.git`,
    or of paths it cannot read: a variable, `~`, a command substitution
    (`$(…)` or backquotes), a glob over the directory's own entries, paths
    from a pipe or `xargs`, or no path at all. A `find -delete` may start
    at the directory itself when it is narrowed by name before its first
    `-delete`: a `-name`, `-iname` or `-path` test whose pattern holds more
    than wildcards, dots and slashes, with no `-o`, `-or`, `,`, `!` or
    `-not` anywhere before the last `-delete`. find's own leading options
    (GNU's `-H`, `-L`, `-P`, `-O<level>` and `-D` with its argument, BSD's
    `-E`, `-X`, `-d`, `-s`, `-x` and `-f` with its start) and `--` are
    skipped to find the start. Without a start word after those options
    (a start given with `-f` included), only a find that goes on with its
    name test gets the allowance, so an option the guard does not know
    cannot hide a start; a start attached to `-f`, as in `-f..`, is
    refused, and is written as a separate word instead. So `find . -name '*.tmp' -delete` and
    `find . -type f -name '*.o' -delete` pass, while `find . -delete`,
    `find . -type f -delete`, `find . -name '*' -delete` and
    `find . -name x -o -delete` are refused, with advice to narrow it by
    name, start in a subdirectory or use `-exec rm {} +`. The guard does
    not read what a pattern matches, so one like `*.*x` that matches nearly
    everything still passes;
  - formatting a disk (`format`, `Format-Volume`, `mkfs*`);
  - an encoded PowerShell command, which it cannot read;
  - a change of the skill directories (the skills rule, task
    01a25bcd-7f52, below).

  **The skills rule.** The coordinator's launcher runs the forge-gates and
  verify-delivery scripts from the skill directories Claude Code reads:
  the home's `.claude/skills` and the Claude user directory's `skills`
  (`$CLAUDE_CONFIG_DIR/skills`, or `~/.claude/skills`). The guard protects
  both, in every member's home. Rather than listing the programs that
  write, which no list closes, it refuses a whole command line when any
  command of it names a protected directory, a path in one or a parent of
  one (in any word, a redirect's target included), or runs with its
  working directory inside one, unless every command of the line has an
  allowed shape:
  - a read: `cat`, `head`, `tail`, `grep`, `ls`, `wc`, `stat`, `file` (not
    `-C`), `diff`; `Get-Content`, `Select-String`, `Get-ChildItem`,
    `Get-Item`, `Test-Path` and their usual aliases; also `cd`, `pwd`,
    `echo` and a variable assignment;
  - a run: `python`, `python3`, `py`, `bash`, `sh`, `pwsh`, `powershell`
    or `node` with a script file inside a protected directory, with its
    arguments, of which none may name a protected path, nor may its own
    assignments or a leader's `NAME=value` (a script may take an output
    path from either, and the guard does not know the scripts); a run
    after a leader whose directory the guard cannot tell (`env -C $X`) is
    refused, since its script would not be the file judged. Each interpreter's options before the script come from a
    closed table: plain flags (`bash -e`, `-x`, `python -B`, `py -3`,
    `node --no-warnings`, `pwsh -NoProfile`) and options with a value
    (`bash -o pipefail`, `python -X utf8`, `pwsh -ExecutionPolicy
    Bypass`) pass; a one-liner, a module, standard input, code loaded
    before the script or another working directory (`-c`, `-m`, `bash
    -s`, `--rcfile`, `node -e`, `-r`, `--import`, `pwsh -Command`,
    `-WorkingDirectory`) and any option outside the table are refused;

  and no redirect of the line writes to a protected path, a redirect being
  opened from the shell's directory even where a leader (`env -C`) moved
  the program. A copy is not
  among the shapes: `cp` and `Copy-Item` on such a line are refused like
  any other program, so a turn reads a skill's file instead of copying it.
  A redirect is then the only way an allowed command writes, and the guard
  reads one in every spelling of the three shells (one test per spelling
  and allowed shape): the text after a `>` is judged as its target
  wherever the `>` stands in a word, so `cat f>.claude/skills/x`, `2>`,
  `&>`, `>|`, `>&file`, `<>`, PowerShell's numbered and `*>` streams and
  cmd's forms are all seen; a quoted `>` is judged too, which only refuses
  more. What the guard cannot read on such a line is refused, not let
  through: a line with `>|` (the line splitter cuts it at its `|`, and
  its target opens the next command); a redirect cut at its `&` to a file
  (`>&file`), while a descriptor's duplication or close (`2>&1`, `>&2`,
  `2>&-`) passes; a redirect whose target does not resolve, in every
  value of its variables, to a literal path (`> ${!p}/f`, `> ${d#x}`,
  `> $UNSET/out`, `> $(mktemp)`), while `/dev/null`, `$null`, a relative
  name and an environment variable that is set (`$TEMP/out`) pass; and a
  `cd` whose directory the guard cannot tell (`cd ${!p}`, `cd $(pwd)/x`).
  The whole line is judged because a read can feed a writer: `ls -d
  .claude/skills/* | xargs rm`, `rm $(ls -d .claude/skills/*)` and
  `Get-ChildItem .claude\skills | Remove-Item` are refused. A word is
  read as the shell will hand it to
  the program (the closed list is in pull request 329's description, one
  test per row):
  - resolved: quotes; an escape character, in both readings when the shell
    keeps it before an ordinary character (bash's `\`, which the guard
    could also read as a separator, PowerShell's backquote, cmd's caret);
    `~`, `~+`, `~-` and `~user`; `$HOME` (in PowerShell the profile
    directory), `$PWD`, `${NAME}`, `$env:NAME`, `${env:NAME}`, `%NAME%`,
    `$CLAUDE_CONFIG_DIR`, the turn's environment, the variables assigned
    anywhere in the line (PowerShell's `$name = value` included): a
    variable may hold any value an assignment of the line gives it, in any
    scope and order, or its value in the turn's environment, and a word is
    judged in every combination; it names a protected path when any does,
    or when the combinations pass a fixed bound, and a script word or a
    `cd` whose answer differs between them is refused; and bash's
    `${NAME:-word}` and its kin; bash's `$'...'` and `$"..."` without
    escapes; `cd`, with `cd -` read as `$OLDPWD`, a bare `cd`
    as the home, and the directory before a `cd` (or `env -C`, `sudo -D`)
    it cannot follow kept for the words after it; a brace with a comma, expanded as bash
    expands it (a group of more than 64 alternatives, or nested more than
    four deep, counts as naming); a short option's value joined to it (`-o.claude/skills/x`),
    `--option=value`, `-Option:value`, `NAME=value`, a redirect joined to
    its target and PowerShell's `FileSystem::` prefix; either slash; on
    Windows a `\\?\` or `\\.\` prefix, trailing dots and spaces of a
    name, a short (8.3) name, a drive-relative path (`C:x`) and a local
    administrative share (`\\localhost\C$\x`); letter case ignored on
    Windows and macOS;
  - by prefix: a glob counts from the directory its literal part reaches,
    the call's own when it starts with the glob (`rm -r *` in the home
    names it); an unknown variable, a substitution or a brace without a
    comma counts from the directory before it when a separator stands
    before it (`.claude/$X`);
  - by text: any word that cannot be resolved counts when its text holds
    `.claude` with a separator and `skills`, or `CLAUDE_CONFIG_DIR`, and so
    does an option word as a whole. The bare word `skills` does not, so a
    worktree's own `skills` or `.claude/skills` directory stays workable.

  Because a parent counts, a command in the home that names the home
  itself, `.`, `~` or `.claude` must also have an allowed shape: `find .
  -name x` and `du -sh .` run in the home are refused, while `ls` and `grep
  -r x .` pass. In a worktree, `.` is the worktree and nothing is refused.
  Since order is not read, a line that assigns a protected path to a
  variable and another value to it is judged with both (`d=/tmp; echo x >
  $d/f; d=.claude/skills` is refused), and a run through a variable is
  refused, since the variable's environment value is possible too (`s=...;
  python $s`); write the script's path out. For the same reason a
  redirect through a variable the line assigns is refused (`d=out; cat
  .claude/skills/x/f > $d`), and so are a redirect to an unset variable
  or a substitution (`> $UNSET/out`, `> $(mktemp)`) and a `cd` to a
  substitution (`cd $(git rev-parse --show-toplevel)`) on such a line.
  A read through a PowerShell variable assigned on the same line (`$p =
  '.claude\skills\x\SKILL.md'; Get-Content $p`) is refused too, since the
  assignment is judged as a command; the read with its path written out
  passes.
  None of the commands the role texts give a member (`aicrew-agent step`,
  `inbox`, `escalate`, `escalations`, `check`, `digest`, `aimem process
  show`, `git -C worktrees/NAME …`) names one.

  The residue, which the rule does not stop: a path that a command
  substitution or an unknown variable gives whole (`rm -r $(cat list)`),
  bash's `$'...'` with escapes, a value a loop builds from its own
  variable past four levels, the search path `CDPATH` taken from the
  turn's environment (which can change where a relative `cd` lands; set on
  the same line, its value is judged), a path composed across several commands of
  a turn (a link made earlier included), an argument of a script run that a
  substitution or an unknown variable gives whole, a path fed to a script
  on standard input or exported by an earlier command, a program or script the
  turn wrote
  that writes there, and a client other than Claude Code (an OpenCode home
  runs no headless turn and has neither the guard nor the deny list).

  It refuses discarding work only on `main`, `master` or the default branch
  (the remote's `HEAD`): `git reset --hard`, `git clean -f` (not with `-n`),
  `git checkout` of `.`, `*` or `:/` or with `--force`, `git restore` of the
  whole tree (not `--staged` alone), `git stash drop|clear` and
  `git commit --amend`. On the member's own branch they pass, and so does a
  recursive delete inside its working directory, such as `.work/build`. When
  git cannot tell the current branch (a detached `HEAD`, no repository,
  `--git-dir`, a `cd` it cannot follow, or `git switch -` earlier in the
  call), the guard passes the command,
  since it never blocks on its own uncertainty. It records the command in
  `logs/guard.jsonl`, one line each with the time, the rule, the judged
  command (at most 200 characters) and the directory, to show how often it
  passes a command blind. It records the same way, with the rule
  `unjudged`, a wrapper (`sh -c`, `eval`, `powershell -Command`,
  `Invoke-Expression`, `cmd /c`) whose script runs a program it cannot
  read, such as `sh -c "$CMD"` or `powershell -Command "& $s"`; the
  command is the wrapper's words. Such a script still passes.

  A refused call gets Claude Code's deny decision with one line: what was
  refused, what to do instead (for example "Push without force: rebase or
  merge onto the remote branch, or push a new commit on top."), and, if the
  task truly needs it, to block the running attempt with the refusal as the
  reason, as ROLES.md asks of a refused member, so the coordinator decides.
  Any other call gets no answer. The guard never blocks on its own failure:
  a payload it cannot read, or a crash, answers nothing.

  The operator turns the guard off for one member with
  `"guard": {"off": true}` in the home's `agent.json` and reruns
  `aicrew-agent join --home <home>`, which rewrites the managed settings
  without the hook; `check` then notes that the guard is off. Removing the
  key and rerunning `join` turns it back on. Otherwise `check` notes a settings
  file whose hook is missing or names another `aicrew-agent`.
- **Mismatches.** `check` blocks when a carrier file disagrees with the
  home. It reports, without blocking:
  - `AIMEM_*` values in the environment or in `~/.config/aimem/env` that
    name another installation (that file must not set either variable);
  - an aimem MCP server in Claude Code's user file (`.claude.json`).
- **The socket.** The `AIMEM_SOCKET` path keeps a client in the home off
  the user's own aimem service. A home runs no service of its own, and a
  Unix socket's path is limited to about 104 bytes, so `check` reports a
  home whose socket path is longer.
- **A standalone client started in the home** is the member in personal
  mode. It has the same identity but no team session and no aicrew steps,
  and aimem refuses claims on the team's held tasks. Memory tools are
  unavailable there, because a home runs no local aimem service.
- **The place of launch sets the mode.** A client started from the home is
  the member; a session in an operator's checkout is standalone. A
  repository's own instruction files (AGENTS.md, CLAUDE.md) never set the
  mode, and where they differ from the home's docs and the process set, the
  home's `docs/START.md` says which come first.
- **Identity never lives in a project checkout.** A repository file that
  could name a state root would let a cloned repository redirect hooks and
  tokens, so the home and its launcher make the binding.
- **OpenCode** has no per-session environment carrier. An OpenCode client
  started by hand in the home does not get the home's installation; one
  started by `run` does.

## Credentials

`creds/` holds credential material and nothing else: no scripts, notes, logs,
backups, source or configuration. Everything that is not a secret lives
elsewhere. The directory is owner-only: mode `0700` with `0600` files on
POSIX, and on Windows an ACL granting only the owning user (and SYSTEM), with
inheritance disabled. An implementation may keep the secret in an OS
credential store instead and leave only a nonsecret pointer; which backend,
file format or encryption is used is deferred to the onboarding and context
implementation reviews.

Each credential has a stable readable reference:

```text
<service>.<account>.<purpose>
```

Each part uses lowercase letters, digits and `-`. `service` is the system
that accepts the credential (`aimem`, `aicrew`, or a forge's host with `.`
and `:` written `-`, such as `github-com`), `account` is the account or hub
alias at that service, encoded the same way, and `purpose` says what it is
for. Examples: `aimem.main-hub.agent` for the one individual aimem
credential this installation holds per hub, and
`github-com.example-bot.repo-write` for a member's forge token on github.com
(`docs/proposals/PILOT-1-FOLLOWUPS.md`, 3.2). A forge credential is found
through the home's `agent.json`, never by parsing its name. The name does
not change on rotation and never contains the model, client, secret or
expiry.

Rules:

- **No secret outside `creds/`**, the OS store, or the home's aimem
  installation (`aimem/`, aimem's own storage): not in `agent.json`,
  command arguments, environment files, repositories, worktrees, `state/`,
  `logs/` or chat. Logs and reports name the reference, never the value.
- **No implicit fallback.** A missing, expired or refused credential stops the
  operation and is reported with its reference name. An agent never retries
  with another credential, a personal credential for team work, or an
  administrative token.
- **Short-lived session secrets** issued under the context contract are still
  secrets and follow the same rules. How they are persisted and bound to a
  conversation is deferred to that contract's local-session slice.
- **Provider logins are exempt.** Model-provider authentication stays in each
  client's own supported storage. Onboarding does not read, copy, move or
  change it, and it never appears in `creds/`.
- **Rotation** replaces the material behind the same reference, then removes
  the old material once the new one is confirmed. Identity and links are
  unchanged; the rotation procedure itself belongs to the owning service.
- **Expiry** is tracked by the issuing service. A local expiry note, if kept,
  is nonsecret metadata outside `creds/`.
- **Backup** excludes `creds/` and `aimem/` from general backups and sync. Recovering a
  lost credential means reissue through the authorized flow, not restoring
  old material that may have been revoked.
- **Cleanup** of an agent home revokes its credentials at their services
  first, then deletes `creds/` and `aimem/`.

This layout does not isolate agents that run as the same OS user: any process
of that user can read the home, including another member's `aimem/` and its
credential. On Windows, owner-only means the one account's SID, so homes under
one account do not protect each other. Use separate OS users where isolation
is required. When a Claude Code home runs under an OS user whose own
configuration reaches its turns (skills other than the required set, a
`settings.json` with permissions or hooks, or a `CLAUDE.md` in that user's
Claude Code directory), `aicrew-agent check` names what it found in a notice
and `serve` logs the same warning at its start; neither fails on it, since on
a development station that shares the operator's account this is the
operator's responsibility.

## Repositories and worktrees

A repository key is the forge host, owner path and name as they appear in the
clone URL, and it maps directly to a directory. The host is written as the
credential reference spells it, `.` and `:` as `-` (`<service>` above):

```text
repos/<service>/<owner>/<name>/
repos/github-com/blackvs/aicrew/
repos/git-example-net/platform/aicrew/     # same short name, no collision
```

Each path segment may contain only letters, digits, `.`, `_` and `-`; any
other character rejects the key rather than being rewritten. Keys are compared
case-insensitively, so two keys that differ only by case are refused as a
collision on every platform. A clone under `repos/` is a clean source for
worktrees. Agents do not edit, build or check out branches in it. A team's
process repository is cloned there too, by `aicrew-agent digest`, to read
the pinned manifest an offer's instruction digest is computed from.

Work happens in a worktree:

```text
worktrees/<attempt>/
worktrees/01a16a05-90b2-7000-8c1e-3d4f5a6b7c8d/
```

The same layout on Windows, for an agent labelled `builder`:

```text
C:\Users\dev\aicrew\agents\builder\creds\
C:\Users\dev\aicrew\agents\builder\repos\github-com\blackvs\aicrew\
C:\Users\dev\aicrew\agents\builder\worktrees\01a16a05-90b2-7000-8c1e-3d4f5a6b7c8d\
```

Nested repository paths are long, so keep the home root short on Windows;
deep trees can exceed the 260-character path limit unless long paths are
enabled for the OS and Git.

`<attempt>` is the attempt's ID as the execution contract defines it
(`aicrew-agent clone`, DEVELOPMENT.md); one attempt has one worktree. Every worktree is
created from an explicitly named base commit, recorded with its branch in
`state/`, never from whatever the shared clone happens to have checked out.
A worktree is removed after its attempt is finalized and its branch pushed or
abandoned by decision. Unpushed work is never deleted silently.

## Initial guidance

Onboarding writes `docs/START.md` (managed). It tells the agent:

1. Which instructions win, as `docs/START.md` states it (that file is the
   authority): an explicit operator instruction first; then the home's docs
   and the project process selected in aimem; then the repository's own
   `AGENTS.md` or `CLAUDE.md`, for work in that repository. Where a
   repository's instruction files differ from the home's docs or the
   process, the home's docs and the process come first. Home guidance never
   copies repository rules.
2. That `creds/` is credential-only and secrets never leave it.
3. That every change happens in a worktree created from an explicitly chosen
   base commit, one per attempt.
4. Where the handoff lives: `docs/HANDOFF.md` belongs to the agent and is
   never managed. In a home the turn loop runs, the launcher owns two of a
   worker's sections: CURRENT ATTEMPT, which it opens for each attempt and
   the agent keeps current, and the Archive of closed attempts; the agent
   owns the rest.
5. How to verify readiness (versions, client, MCP and skills) and when to
   stop and ask instead of improvising.
6. That `docs/ROLES.md` (managed) teaches its role.
7. Where its team's projects are: `aicrew-agent session status` prints the
   member's role and the team's projects. A coordinator lists their tasks
   with aimem's task tools in team mode; a worker takes the project, the
   task and the repository from the offer.

The team's projects are recorded in `state/team.json` by the launcher at
each session start, from aicrewd's `GET /v1/crew/projects` (every project
the team's hub grants, including one with no repository bound). The record
holds the read's time, the home's hub alias and each project's hub ID,
project ID, repository (or `null`) and the toolchain the operator selected
for it on aicrewd, when one is, and no secret. A worker's turn takes its
toolchain rules from it (DEVELOPMENT, "Wake modes"). A grant the hub adds or removes shows at the next session start,
with no `join` rerun. aicrewd stays the authority; the record is only as
fresh as its read time.

`docs/ROLES.md` holds the guidance every member follows and the roles'
sections, one per turn kind (a coordinator; a worker on an offer, on a
running attempt and on a review result; an independent member), since a
member's role can change and a refresh does not ask aicrewd. A turn reads
only the sections its brief names. It teaches:
- each transition as an `aicrew-agent step` command with an example body;
- the inbox rule: read at session start and after each step, act only on
  what the inbox or one's own step answers show, and acknowledge what was
  handled;
- the exit codes, following a refusal's next action, and never another
  credential;
- the instruction digest's definition (`docs/CREW-CONTRACT.md`, "Process
  pins");
- an interim rule for human-readable persisted text, which aimem task
  01a0d996-616b's canonical rule will replace;
- the repetition rule (`docs/DESIGN-TURNS.md`, section 11): a procedure
  worked out again is proposed as an "automate X" task, never automated
  inside the turn.

Its operations are tested to be exactly the launcher's, and each example
body to decode into aicrewd's body for its route.

Under `aicrew-agent run`, a Claude Code member's first turn reads these two
files: `run` passes the client a first instruction to read `docs/START.md`
and `docs/ROLES.md`, then run `aicrew-agent inbox` and act on it within the
member's role. The instruction is generated with ROLES.md and names nothing
outside the home (`docs/DEVELOPMENT.md`, "Running aicrew-agent").

## Managed files and repeated setup

| Class | Files | Setup may |
| --- | --- | --- |
| Managed | `AGENTS.md`, `CLAUDE.md`, `docs/START.md`, `docs/ROLES.md`, `.claude/settings.json`, `.claude/turn-settings.json`, `.claude/turn-settings-coordinator.json`, `.claude/commands/crew-*.md` (unless one would shadow the member's own command or skill, then reported and not written), each client's `aimem` MCP entry, managed keys in `agent.json` | create; update only if unchanged since its last write |
| Agent-owned | `docs/HANDOFF.md`, other `docs/` notes | create once if missing; never change (the turn loop, not setup, keeps a worker's CURRENT ATTEMPT section and Archive in `docs/HANDOFF.md`) |
| Protected | `creds/`, `aimem/` (its contents), `repos/`, `worktrees/`, `state/`, `logs/`, provider logins, unknown files | never change, move or delete |

Reruns are non-destructive and repeatable:

- Setup shows its planned changes before applying them.
- A managed file is updated only when its content still matches the digest
  recorded at its last managed write. If someone edited it, setup reports a
  conflict and writes the proposed version beside it as `<file>.aicrew-new`
  instead of overwriting.
- Missing directories and files are created; nothing unknown is deleted.
- Credentials are only ever added through the credential flow, never replaced
  by a rerun.
- A layout-version change is reported with its migration steps; setup does
  not reorganize an existing home silently.
- The result is reported as ready, restart required, or blocked with
  instructions.

## Deferred to other contracts

| Question | Owner |
| --- | --- |
| Credential issuance, identity proof, session handles and verification | aimem context contract and its implementation slices |
| Credential file format, OS store backend, encryption | onboarding and context implementation reviews |
| Roles, grants and knowledge permissions | context contract and aimem knowledge access matrix |
| Session persistence and `state/` formats | context contract local-session slice; aicrew execution and onboarding tasks |
| Installing and upgrading dependencies (verified installers) | crew-onboarding (1a81-5b) |
| Attempt identifiers and reservation fencing | crew-contract and the aimem reservation contract |
