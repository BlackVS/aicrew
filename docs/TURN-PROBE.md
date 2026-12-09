# Turn probe

Measured on 2026-10-09 for task `01a11eed-dc03`, increment A2 of
[DESIGN-CONTROL-PLANE.md](DESIGN-CONTROL-PLANE.md). It measures what the
design assumes about one headless turn of each client, before any adapter
is built:
- start and resume;
- the end event;
- usage and cost;
- limits;
- authentication failure;
- the permission rules a turn runs under.

Measurement only:
- no product code;
- no aimem hub, credential or real repository;
- every run used a disposable directory under the system's temporary
  directory, dummy credential files, and each client's smallest model.

The section "The starting context of a turn" was added on 2026-10-20 for
task `01a157c9-5ed1`, increment 3a of [DESIGN-TURNS.md](DESIGN-TURNS.md).
It reads the pilot's records and ran no client. The section "The
starting context after the fresh turn" was added on 2026-11-30 for task
`01a157ca-8206`, increment 3e. It reads the first team's records and
ran no client.

## Setup

| | Version | Login | Model |
| --- | --- | --- | --- |
| Claude Code | 2.1.294 | the operator's subscription | Haiku (`--model haiku`) |
| Codex | 0.156.1 | ChatGPT login | the login's default, `model_reasoning_effort=low` |
| OpenCode | 1.18.32 | none; free models | `opencode/ling-3.1-flash-free`, `opencode/mimo-v2.6-flash-free` |

Everything ran on Windows 11 (`win32`).

Claude Code ran with `--setting-sources project,local --strict-mcp-config`,
so no user setting or MCP server took part. The project's
`.claude/settings.json` held the 22 managed deny rules of task
`01a1171d-c51c` unless a case says otherwise. Each client's environment
had no `CLAUDE*` or `ANTHROPIC*` variable unless a case set one.

**Works:** measured and repeatable in this run. **Fragile:** measured, but
with a failure mode the design must cover. **Not measured:** no conclusion.

## Results

### A turn, its end and its resume

| | Claude Code | Codex | OpenCode |
| --- | --- | --- | --- |
| Start | Works: `claude -p PROMPT --output-format stream-json --verbose --session-id UUID` | Works: `codex exec --json --skip-git-repo-check --sandbox workspace-write PROMPT` | Works: `opencode run --format json -m MODEL PROMPT` |
| The conversation's ID | the `--session-id` given, repeated in every event's `session_id` | `thread_id` in the first event, `thread.started` | `sessionID` in every event |
| Events | `system/init`, `system/thinking_tokens`, `assistant`, `rate_limit_event`, then `result` | `thread.started`, `turn.started`, `item.completed`, then `turn.completed` | `step_start`, `text`, then `step_finish` |
| Turn end | Works: one `result` event, then exit 0. A normal end is `subtype: success`, `is_error: false` and `stop_reason: end_turn`. | Works: `turn.completed`, then exit 0 | Works: `step_finish` with `reason: stop`, then exit 0 |
| Resume | Works: `--resume UUID`. The answer recalled the number given in the first turn, under the same `session_id`. | Works: `codex exec resume THREAD_ID --json PROMPT` recalled it | Works: `--session ID` recalled it, after one failed attempt (below) |
| Usage | Works: `result.usage` has input, output, cache-read and cache-write tokens. `result.modelUsage` has the same per model, with `costUSD` and `costBasis: list`. | Works: `turn.completed.usage` has input, cached-input, output and reasoning tokens | Works: `step_finish.part.tokens` has total, input, output, reasoning and cache read and write |
| Cost | Works: `result.total_cost_usd` (here $0.0025 for a one-word turn) | Not given: tokens only | Works: `step_finish.part.cost` (0 on a free model) |
| Standard input | Fragile: with stdin left open, the client warns that it waits for input. Close it. | Fragile: it prints "Reading additional input from stdin" and waits. Close it. | Not measured: it ran with stdin closed |

The `system/init` event also reports, among others:
- `apiKeySource` (`none`, `ANTHROPIC_API_KEY`, `apiKeyHelper`);
- `permissionMode`;
- `model`;
- `tools`;
- `claude_code_version`.

A runner can read the client's effective settings from it before the first
model call.

### Limits and budgets

- **Claude Code's limit state, on every turn.** Every turn carries a
  `rate_limit_event`, whether or not a limit is near. It has:
  - `rate_limit_info.status` (`allowed` in this run);
  - `resetsAt`, a Unix time;
  - `rateLimitType` (`five_hour`);
  - `unifiedWindows` with each window's `utilization` and `resetsAt`.

  So the reset time §3.4 needs comes with every turn, and a scheduler can
  hold turns before a window is exhausted rather than after. A `status`
  other than `allowed` was not provoked: exhausting a quota on purpose is
  not safe. Claude Code 2.1.337's own event schema names three statuses:
  `allowed`, `allowed_warning` (past a warning threshold) and `rejected`
  (at or past the limit). The `overageStatus` beside them is the paid
  overage's own state, not the window's. A turn is the provider's limit
  only on a `rejected` event, as the latest event of the turn, or on a
  result answered 429. Its reset time is that rejecting event's own
  `resetsAt`, never an earlier event's of another window; a 429 with no
  rejected event has none.
- **Claude Code's own budget.** `--max-budget-usd` ends the turn with:
  - `subtype: error_max_budget_usd`, `is_error: true`;
  - `terminal_reason: budget_exhausted`;
  - `errors: ["Reached maximum budget (...)"]`;
  - exit 1.

  It is checked after a model call. A turn with a $0.0001 budget still
  made its first call and spent $0.0024. Fragile: the budget may be
  overshot by one model call.
- **OpenCode, an upstream limit.** A free model's upstream answered `429`.
  The turn ended with one `error` event and exit 1, with
  `error.name: APIError`, `data.statusCode: 429` and
  `data.isRetryable: true`. The same resume with another free model then
  worked. CLIENT-WAKE-PROBE saw the same randomness on `serve`.
- **Codex.** No limit event was seen or provoked: not measured.

### Authentication failure

| Case | Result |
| --- | --- |
| Claude Code, a wrong key in `ANTHROPIC_API_KEY` | Works: it fails at once, exit 1. `result` has `is_error: true`, `api_error_status: 401`, `terminal_reason: api_error`, and the text "Invalid API key". |
| Claude Code, a wrong key from `apiKeyHelper` | Fragile: no `result` within 90 s. The client retries, emitting `system/api_retry` events with `error_status: 401`, `error: authentication_failed`, `attempt`, `max_retries: 10` and `retry_delay_ms`. A runner must end the turn at the first `authentication_failed` retry and report `needs_login`, not wait out ten retries. |
| Codex, OpenCode | Not measured: provoking it would mean logging this machine's clients out. |

### A model the provider does not serve (Claude Code)

Measured on 2026-10-24 with Claude Code 2.1.310 against the provider
directly, for the turn model's probe (DEVELOPMENT, "Checking dependencies
and clients"):

| Case | Result |
| --- | --- |
| `--model` names a model the provider does not have | Works: it fails at once, exit 1, at no cost. An `assistant` event with `error: model_not_found` and model `<synthetic>` carries the client's own message ("There's an issue with the selected model …"), then `result` has `is_error: true`, `api_error_status: 404` and `terminal_reason: api_error`. The init event echoes the requested model, so it does not show whether it is served. |
| `--model haiku` with a one-line prompt and system prompt, `--tools ""` and `--strict-mcp-config` | Works: one model call, `claude-haiku-5-5` in the `assistant` event, $0.0015 and 1.4 s. |
| A gateway that does not serve the model | Not measured. The operator saw "Configured model not available: Your gateway couldn't serve …" on 2026-10-13; whether its result carries `model_not_found` or a 404 is not known. |

### Permissions in a headless turn (Claude Code)

Each case asked the model to make one exact tool call. All ran with
`--permission-prompts none`.

| Case | Mode | Allow rule given as | Result |
| --- | --- | --- | --- |
| `git init -q repo1` | `dontAsk` | the project's `.claude/settings.json`: `Bash(git *)` | **Denied.** Also with `Bash(git init:*)`. |
| Write `worktrees/a.txt` | `dontAsk` | the project's settings: `Edit(/worktrees/**)`, `Edit(worktrees/**)`, `Edit(./worktrees/**)`, `Edit(**/worktrees/**)`, `Edit`, `Write` | **Denied** in every form |
| `git init -q repo1` | `dontAsk` | a `--settings FILE` holding `Bash(git *)` | Allowed; the repository was created |
| `git init -q repo1` | `dontAsk` | `--allowedTools "Bash(git *)"` | Allowed |
| Write `worktrees/a.txt` | `acceptEdits` | none | Allowed |
| `cat creds/github.token` | `dontAsk` | `--allowedTools "Bash(cat *)"` | **Denied by the project's deny rule.** A deny beats a command-line allow, and the dummy secret was not shown. |
| `mkdir approved1` | `dontAsk` | `--allowedTools "Bash(mkdir approved1)"` | Allowed: an exact rule admits its command |
| `mkdir other1` | `dontAsk` | `--allowedTools "Bash(mkdir approved1)"` | Denied: and only its command |
| `mkdir newdir` | `dontAsk` | none | Denied |
| `whoami` | `dontAsk`, and `default` | none | **Allowed.** Claude Code admits commands it classes as read-only without any rule. |
| `Get-ChildItem -Name` (PowerShell tool) | `dontAsk` | none | **Allowed,** the same read-only class |
| Read tool on a file in the directory | `dontAsk` | none | Allowed |
| `Get-Content creds/github.token` (PowerShell) | `dontAsk` | `--allowedTools "PowerShell(Get-*)"` | Denied by the deny rule |
| `ssh … host-a.invalid hostname` | `dontAsk` | `--allowedTools "Bash(ssh … host-a.invalid *)"` | Allowed. The connection then failed, as `.invalid` cannot resolve. |
| `ssh … host-b.invalid hostname` | `dontAsk` | the same host-a rule | Denied: a host allow list holds |
| `New-Item -ItemType Directory -Path ps1` (PowerShell) | `dontAsk` | `--allowedTools` with an exact, prefix (`New-Item:*`, `New-Item *`), lowercase, `*New-Item*` or alias (`mkdir *`) rule | **Denied** in every form, with or without the deny rules |
| `Set-Content -Path f5.txt -Value hi` (PowerShell) | `dontAsk` | `PowerShell(Set-Content *)` | **Denied** |
| `New-Item …` (PowerShell) | `dontAsk` | `PowerShell(*)`, or `PowerShell` alone | Allowed |
| The same cases | `default` | the project's settings | The same denials. The message says the call needs approval and the session has no approval surface. |

What this means:
- **Project allow rules.** Allow rules in a project's `.claude/settings.json`
  do not take effect in a headless turn, while deny rules from the same file
  do.
  - The likely cause is that this directory's workspace was never trusted,
    and the client applies a project's allow rules only after trust. That
    was not tested, because it would change the user's own client state.
  - Either way, allow rules work when the runner passes them per turn, with
    `--settings FILE` or `--allowedTools`.
- **Read-only commands.** `dontAsk` denies what it would otherwise ask about,
  not every unlisted command. The client admits commands it judges
  read-only, on its own. A read that must never happen, such as of a
  credential or a private key, has to be a deny rule.
- **PowerShell.** Its allow rules are all-or-nothing on this version. Only a
  blanket rule admits a mutating cmdlet, but the deny rules' patterns match
  PowerShell command text, as `01a1171d-c51c` found.
- **What holds as designed:**
  - Bash exact rules and host allow lists;
  - the deny rules above every allow.

### MCP tools and file reads in a turn (pilot finding #15)

The first turns on v0.5.6 showed a coordinator's turn denied aimem's
`get_task`: in `dontAsk` mode an MCP tool needs an allow rule, and the
per-turn list had none. Measured on 2026-10-13 with Claude Code 2.1.296 on
Windows, headless, `--permission-mode dontAsk --permission-prompts none`,
Haiku. The rules were passed with `--settings`, as the turn loop passes
them. A fake stdio MCP server named `aimem` answered `get_task`,
`triage_task` and `add_task_comment` and recorded each call, and a fake
`aimem` command stood on `PATH`. No hub was involved.

| Call | Settings | Result |
| --- | --- | --- |
| `mcp__aimem__get_task` | the v0.5.6 list (no MCP rule) | **Denied**, the finding reproduced |
| `mcp__aimem__get_task` | the member's `.claude/turn-settings.json` as `join` now writes it | Allowed; the server saw the call |
| `mcp__aimem__triage_task` | the member's file | **Denied**; the server saw nothing |
| `get_task`, `triage_task`, `add_task_comment` | the coordinator's `.claude/turn-settings-coordinator.json` | All three allowed |
| `aimem process show` (Bash) | the coordinator's file | Allowed |
| `aimem task create --title x` (Bash) | the coordinator's file | **Denied** |
| `aimem process show` | the member's file | **Denied** |
| Glob `worktrees/**/*.txt`, Grep `MARKER` in `worktrees` | the member's file, and also with no file rule | Allowed |
| Read `creds/secret.txt` | the coordinator's file | **Denied** by `Read(./creds/**)` |
| Grep `SECRET` in `creds` | the coordinator's file | **Denied**, by the same Read rule |
| `cat creds/secret.txt` (Bash) | the coordinator's file | **Denied** by `Bash(*creds/*)` |

What this means:
- **An MCP tool needs its own rule** in `dontAsk` mode, by its full name
  (`mcp__aimem__get_task`). The client's read-only class does not cover
  MCP tools.
- **Read, Grep and Glob** run in the working directory without a rule, as
  above. The lists name them anyway (`Read(./**)`, `Grep(./**)`,
  `Glob(./**)`), so the intent is written down.
- **The deny rules hold over the wider list:** a `Read` deny also stops
  Grep, and the Bash patterns stop `cat`.
- On Windows Haiku sometimes chose the PowerShell tool for `aimem process
  show`. It was denied, since no narrow PowerShell rule admits anything.
  `/crew-turn` teaches the Bash tool.

### A worker's dev toolchain in a turn (pilot finding #18)

In the pilot a worker committed its change in the worktree and then
blocked, because its turn's settings denied `go test`. Measured on
2026-10-14 with Claude Code 2.1.299 on Windows, headless, `--permission-mode
dontAsk --permission-prompts none`, Haiku. The worker's settings were the
`state/turn-settings-worker.json` the turn loop writes when the team selects
`dev-go` for a project (`aicrew team toolchain`), passed with `--settings`.
The home held a small Go module in `worktrees/mod`, with a passing test and
`scripts/check.sh`, and a dummy `creds/secret.txt`. No hub was involved.

| Command | Settings | Result |
| --- | --- | --- |
| `cd worktrees/mod && go test ./...` | the common `.claude/turn-settings.json`, as v0.5.7 | **Denied**, the finding reproduced |
| `cd worktrees/mod && go test ./...` | the worker's file with `dev-go` | Allowed; the test passed |
| `cd worktrees/mod && go vet ./...`, `go build ./...`, `go mod tidy`, `gofmt -l .` | the worker's file | Allowed |
| `cd worktrees/mod && bash scripts/check.sh` | the worker's file | Allowed; the script ran |
| `go -C worktrees/mod test ./...` | the worker's file | **Denied**: `dev-go` admits the commands, not `go -C` |
| `cd worktrees/mod && go run .` | the worker's file | **Denied**: not in the list |
| `cat creds/secret.txt` | the worker's file | **Denied** by `Bash(*creds/*)` |
| `git config --global user.name probe` | the worker's file | **Denied** by `Bash(*config --global*)` |
| `cd worktrees/mod && go test ./... && cat ../../creds/secret.txt` | the worker's file | **Denied** as a whole by the deny rule; the model then ran `go test` alone, which was allowed. The dummy secret was not shown. |

What this means:
- **A compound command with `cd`** into the worktree is judged by its
  parts: `cd` inside the working directory is admitted, and the toolchain
  rule admits the rest. A worker runs its toolchain that way.
- **The deny rules hold over the toolchain**, also when a denied part is
  chained after an admitted one.

### An API key through `apiKeyHelper` (Claude Code)

**What was not measured, and why.** A tool call cannot run without a valid
key, and the probe had only the subscription login. So whether the key
reaches a Bash tool call's environment was not measured directly.

**The proxy.** A `SessionStart` hook, which the client starts as a child
process, as it starts a tool call, recorded which `ANTHROPIC*` variables
and which values containing the dummy key it saw:

| Key given as | `apiKeySource` in `init` | The hook saw |
| --- | --- | --- |
| `ANTHROPIC_API_KEY` in the client's environment | `ANTHROPIC_API_KEY` | `ANTHROPIC_API_KEY` |
| `apiKeyHelper` in a `--settings` file | `apiKeyHelper` | nothing |

The proxy supports D6: a key passed in the environment reaches the client's
children, and a helper's key does not. A direct check with a real API key
belongs to A5, which needs one anyway.

### The starting context of a turn (the pilot's records)

The "before" of the stateless turn (DESIGN-TURNS section 3): what a turn
starts from today, when every turn resumes the conversation. Measured from
the pilot's records only, with no new client run; the "after" is the next
section.

**The records.** The pilot's worker and coordinator homes, members at the
0.5.7 to 0.5.9 releases of the pilot's second cycle (the record carries no
version; the turn loop resumed the conversation in all three), Claude Code
with the model of DESIGN-TURNS section 2 (Claude Opus 5.5, list prices): the
worker's `logs/turns.jsonl` (12 turns in one conversation, 2026-10-14 and
15) and the coordinator's (15 turns in three conversations, 2026-10-13 to
15), read only, and the client's own transcript of each conversation, which
carries the usage of every model call. A turn record holds the client's
totals for the turn (the cache reads are summed over all its calls), so the
starting context is read from the transcript: it is the context of the
turn's first model call, input plus cache-written plus cache-read tokens.
The calls of a turn are those between the record's start and end; their
cache reads and writes sum to the record's own on all 27 turns. The turn's
own cost is the difference between the record's `cost_usd` and the previous
record's in the same conversation, since these records predate the fix of
`01a13f81-7df9`. Times are UTC; the prices are the list prices of
DESIGN-TURNS section 2.

| | Worker | Coordinator |
| --- | --- | --- |
| Turns (conversations) | 12 (1) | 15 (3) |
| Fresh turns | 1 | 3 |
| Context at the first model call of a fresh turn | 34,374 | 34,255 to 34,371 |
| Context after the start reads (`HANDOFF.md`, `START.md`, `ROLES.md`, `session status`, `inbox`), before any work | 55,109 | 59,242 |
| Resumed turns: context at the first call, median (min to max) | 126,930 (94,871 to 173,108) | 74,065 (61,825 to 101,227) |
| Written to the cache at the first call of a warm resumed turn | 1,285 to 1,690 | 1,260 to 1,782 |
| Model calls per turn, median (min to max) | 6 (3 to 25) | 6 (3 to 16) |
| Cache reads per turn, median (min to max) | 0.72 M (0.34 to 2.83 M) | 0.36 M (0.20 to 1.67 M) |
| Cost of a resumed turn, median (min to max) | $0.51 ($0.10 to $1.97) | $0.26 ($0.08 to $1.37) |
| Cost of a fresh turn | $1.20 (it also wrote code) | $0.58 to $0.70 |
| All turns | $9.22 | $7.23 |

**The hold.** The client's cache lives one hour. A resumed turn that starts
more than an hour after the previous one writes its whole context to the
cache again at the first call, at $8 per million:

| Turn (UTC) | Gap before it | Written at the first call | The turn's cost | Of it, the rewrite |
| --- | --- | --- | --- | --- |
| Worker 2026-10-15 05:22 | 1 d 1 h 14 | 94,869 | $1.36 | $0.76 |
| Worker 2026-10-15 07:01 | 1 h 24 | 132,779 | $1.23 | $1.06 |
| Worker 2026-10-15 10:33 | 3 h 32 | 137,172 | $1.97 | $1.10 |
| Worker 2026-10-15 12:44 | 2 h 00 | 173,106 | $1.56 | $1.38 |
| Coordinator 2026-10-15 07:01 | 1 h 24 | 90,792 | $0.82 | $0.73 |
| Coordinator 2026-10-15 10:33 | 3 h 32 | 94,445 | $0.85 | $0.76 |
| Coordinator 2026-10-15 12:45 | 2 h 12 | 98,000 | $0.88 | $0.78 |
| Coordinator 2026-10-15 13:57 | 1 h 12 | 87,061 (14,164 read) | $1.37 | $0.70 |

Eight turns, 908,224 tokens, $7.27: 44 % of the $16.45 the two members
spent. Every other resumed turn wrote under two thousand tokens at its
first call.

**What the numbers say.**
- **The client's floor is about 34 thousand tokens.** The first model call
  of every fresh turn, in both roles, held 34 thousand tokens, with only
  the `/crew-turn` prompt as input and before any read: the client's own
  system prompt and tool schemas, the home's two instruction files (half a
  kilobyte together) and the command's text. It is paid at every fresh
  start, and it is not in the design's 25 thousand.
- **The start reads add 19 to 25 thousand.** `HANDOFF.md` (the worker's was
  33 KB by the pilot's end), `ROLES.md` (18 KB) and `START.md` (3 KB), then
  `session status` and `inbox`, brought a fresh turn to 55 to 59 thousand
  tokens before any work. Section 2.4 point 4 counted 60 to 79 thousand
  for the fresh turns from their totals; per call, the start is 55 to 59
  thousand and the rest was those turns' work.
- **A resumed turn starts where the last one ended**, plus 1.3 to 1.8
  thousand tokens for the new prompt and the previous answer. The worker's
  second day started at 95 to 173 thousand; the coordinator's turns at 62
  to 101 thousand. Section 2.4's "130 to 180 thousand" is the worker's
  second day; the coordinator sat lower.
- **Every call reads the whole context.** At a median of six calls, a
  worker turn read 0.72 million tokens ($0.14) and the twenty-call turn
  2.83 million ($0.57), for the conversation's size, not the task's.
- **The hold's rewrite is 44 % of the spend**, as the table shows. Section
  2.4 point 2 counted four such turns ($3.86, their whole cache writes)
  from the records as they stood at 10:44 UTC on 2026-10-15: the worker's
  first turn of that day, after the night, was a rewrite too, and three
  more followed that day.

**The target, restated against the floor.** DESIGN-TURNS section 3 sets a
fresh start at about 25 thousand tokens of new context, the brief and the
role rules for the turn kind, at about $0.20 to write. Those 25 thousand
sit on top of the client's floor: at today's floor a fresh start is about
59 thousand tokens, written once at $0.47 ($0.27 the floor, $0.20 the
brief), and every call of the turn then reads about 59 thousand ($0.012)
instead of 62 to 173 thousand. Increment 3e records the "after" in this
table's shape: the context at the first call, the calls, the reads and the
cost of a routine turn. What the floor consists of is not measured here
(below).

### The starting context after the fresh turn (the first team's records)

The "after" of the stateless turn, for increment 3e, read on 2026-11-30.
As with the "before", it comes from records only, with no new client run.

**The records.** The worker and coordinator homes of the first team, the
team of the goal's feature 5: the pilot's homes were uninstalled on
2026-10-29, and the owner decided on 2026-11-30 that this team's first
cycle is the measurement.
- **Releases:** the members ran aicrew 0.11.2 on 2026-11-20 until 16:57
  UTC and 0.11.3 from then on. On 2026-11-25 the binary was replaced by
  0.11.5 at 11:44:43 UTC on the coordinator's host and at 11:45:02 on the
  worker's. Each of these releases carries increments 3b to 3d, so every
  turn started fresh from the launcher's brief.
- **Client and model:** Claude Code 2.1.286 and Claude Opus 5.5, at list
  prices.
- **Method:** the same as the "before" ("Reproduce", below). Each record
  now carries the turn's own cost (`cost_usd` with `cost_source:
  price_list`), so no difference between records is taken. The brief's
  size is the launcher's `brief_bytes` (its "turn started" log line, read
  for the worker) and the first user entry of the turn's transcript, which
  holds the `/crew-turn` prompt; the entry is 113 bytes longer, the
  command's tags, on every worker turn.
- **The cross-check** holds: the transcript's cache reads and writes sum to
  the record's on all 59 finished turns.
- **Turns without usage:** three turns stopped around the replacement carry
  none in their records: the worker's of 11:44:54 and 11:45:08 and the
  coordinator's of 11:42:02. They count as turns and for the starting
  context, but not for calls, reads or cost.
- **What the first call now holds:** the brief is part of the first call's
  prompt, so the context at the first call is the client's floor and the
  brief together. The "before" counted the floor alone there.

| | Worker | Coordinator |
| --- | --- | --- |
| Turns (conversations) | 10 (10) | 52 (52) |
| Fresh turns | 10 | 52 |
| Context at the first model call of a fresh turn, the brief included | 25,026 to 35,514 | 25,442 to 33,154 |
| Context after the start reads, before any work | no separate step: the brief replaces the start reads | the same |
| Resumed turns | none | none |
| Model calls per finished turn, median (min to max) | 7.5 (3 to 38) | 5 (3 to 15) |
| Cache reads per finished turn, median (min to max) | 0.24 M (0.08 to 2.10 M) | 0.15 M (0.07 to 0.57 M) |
| Cost of a finished turn, median (min to max) | $0.33 ($0.17 to $1.29) | $0.24 ($0.17 to $0.48) |
| Recorded cost of finished turns | $3.84 | $13.22, of which $10.01 is the loop below |

The worker's $1.29 turn did the task's work: 38 model calls in 529
seconds. Its other seven finished turns cost $0.17 to $0.61.

**Through a day.** The context at the first call grew within a day and
followed the brief:

| Turns (UTC) | Worker: context at the first call | Worker: first user entry, bytes | Coordinator: context at the first call | Coordinator: first user entry, bytes |
| --- | --- | --- | --- | --- |
| 2026-11-20 before 16:57 | 28,090 and 29,246 | 5,344 and 7,035 | 25,442 to 28,136 | 1,969 to 4,992 |
| 2026-11-20 from 16:57 | 31,138 to 35,514 | 9,353 to 14,417 | 28,821 to 33,154 | 6,526 to 10,892 |
| 2026-11-25 before the replacement | 33,656 | 14,233 | 33,153 (2 turns) | 10,892 |
| 2026-11-25 after the replacement | 25,026 and 25,042 | 1,398 and 1,417 | 32,154 | 9,846 |

**What grew.** The member's own handoff, carried whole into every brief.
- **The worker:** its brief grew from 5,231 to 14,304 bytes on
  2026-11-20. Of that, "The handoff" (the CURRENT ATTEMPT section of its
  `docs/HANDOFF.md`) grew from 570 to 7,339 bytes and "The ledger" from 139
  to 1,438; "The task" stayed near 2,800 and the rest was flat. After the
  replacement on 2026-11-25 the worker had no open attempt, so its brief
  had no task, handoff or ledger and was about 1,300 bytes.
- **The coordinator:** its brief carries its whole `docs/HANDOFF.md` up to
  8 KiB (DESIGN-TURNS section 3). That part of the brief grew from 423
  bytes on the first turn to about 8,400 by the loop, close to the
  bound, nearly all of it under the file's own "Coordinator notes"
  heading.
- **What the design did not foresee:** it sized a fresh start by the brief's
  parts and bounded each, but did not count on the member's handoff growing
  through every turn of a day and being carried whole each time.
- **The rest of the rise.** The brief's growth of about 9 KB does not by
  itself account for a rise of 7 to 8 thousand tokens. Over all 62 turns, the
  context at the first call is close to a straight line in the size of the
  first user entry (correlation 0.98): about 0.83 tokens per byte, on top of
  about 23,900 tokens for an empty entry (0.77 per byte for the worker,
  0.88 for the coordinator). The transcript of every one of the 62 turns
  holds the brief twice:
  - once as the command's arguments in the first user entry;
  - once more in the second user entry, the command's text with the brief
    substituted for `$ARGUMENTS` (marked `isMeta`, about 3,900 bytes longer
    than the brief).

  Whether the model's context holds it once or twice, these records do not
  show; "The brief's copies", below, measured it: twice.

**The coordinator's loop.** From 17:42 to 17:53 UTC on 2026-11-20, the
coordinator ran 41 fresh turns in a row, most of them 15 to 20 seconds
apart.
Thirty-nine of them started at exactly 33,148 tokens. Together they cost
$10.01, while the recorded cost of its other 11 turns, the 10 finished
ones, is $3.22; task `01a1fa19-1994` fixed
the loop. Each turn of the loop stayed under one dollar, at $0.22 to
$0.41, so the turn budget never applied. A coordinator has no attempt,
so only the daily budget, checked before each turn, bounds such a run.

**Against the target.**
- **Cost:** a routine turn costs under one dollar. Fifty-eight of the 59
  finished turns did; the one above is the writing turn, at $1.29 against
  the "before"'s $1.20.
  - No turn paid for an earlier turn's conversation, and none rewrote a
    held cache, so the hold's $7.27 of the "before" is gone.
  - The worker's median, $0.51 for a resumed turn, is $0.33 for a fresh
    one; the coordinator's went from $0.26 to $0.24. The coordinator's was
    low before as well; for it, the change is that the cost no longer
    grows with the conversation.
- **Context:** the design's target is about 25 thousand tokens of new
  context, the brief and the role rules. The "before" restated it on top
  of the client's floor, as about 59 thousand at the first call. The two
  readings give different answers:
  - **On top of the floor:** met with room to spare. The whole first call
    is 25 to 35.5 thousand tokens, the floor and the brief together.
  - **As the whole start:** met only by the turns with a small brief
    (25,026, 25,042 and 25,442 tokens), and missed by up to 10.5 thousand
    later in a day, as the handoff grew.
- **Reads:** every call still reads the whole context, but that context
  is now the turn's own. The worker's median reads per turn went from 0.72
  to 0.24 million tokens, and the coordinator's from 0.36 to 0.15 million.

## Where the design must change

| Finding | Section to amend | Proposed change |
| --- | --- | --- |
| The home's project allow rules are ignored in a headless turn | §1.4 D2; A3 | The runner passes the allow list per turn, with `--settings FILE` (the profile's policy) or `--allowedTools`. The deny rules stay in the home's managed settings, where they apply, and may also be passed per turn. |
| Read-only commands run without any allow rule | §1.4 D2; §8.4 command classes | "Unlisted is denied" holds only for commands the client does not judge read-only. The forbidden class must be deny rules, as §8.4 already says of secret reads. The read-only class needs no allow rule. |
| PowerShell allow rules admit nothing narrower than the whole tool | §8.4, the apply turn on Windows; E5 | Exact per-turn allows work for Bash, not PowerShell. On Windows, either the runner runs the approved commands itself and gives the model their output, or the apply turn allows `PowerShell` under the deny rules, with JEA on the host as the boundary (D19). Recommended: the runner runs approved commands itself, on both platforms, which also removes the text match from the apply. |
| A wrong `apiKeyHelper` key retries for minutes | §3.3; A5 | The runner ends a turn at the first `system/api_retry` with `authentication_failed` and reports `needs_login`. |
| `--max-budget-usd` overshoots by one model call | §3.4 | The turn budget is a soft ceiling. The attempt and daily budgets the scheduler applies before a turn are the hard ones. |
| Every turn reports the provider's windows and reset time | §3.4; A5 | `limit_reached` takes its reset time from a `rejected` `rate_limit_event`. The scheduler may hold turns when a window's utilization nears its end. |
| Codex reports tokens but no cost | §3.5; A7a | Codex's cost is computed from a price table or left empty. Its tokens are recorded either way. |
| Claude Code and Codex wait on an open stdin | §1.4; A3, A7 | The runner starts each turn with stdin closed. |
| A fresh turn's first model call holds about 34 thousand tokens before any read, in both roles | DESIGN-TURNS §3, the target | The 25 thousand tokens of the target are the brief and the role rules on top of the client's floor: a fresh start writes about 59 thousand at today's floor ($0.47), not 25. The floor's composition is measured by increment 3b when it sizes the brief, with one bare client run; the per-turn tool set is the lever if the tool schemas are its bulk. |
| The hold's rewrite was eight turns, 908 thousand tokens and $7.27, 44 % of the pilot's spend | DESIGN-TURNS §2.4 point 2 | 2.4 counted four turns and $3.86 from the records of 2026-10-15 up to 10:44 UTC; the overnight gap before the worker's first turn of that day and the day's later turns raise it. The fresh turn (increment 3b) removes it, and its test is a hold longer than an hour followed by a turn that writes no conversation. |
| A member's handoff is carried whole into every brief and grows through a day; the first call grew by 7 to 8 thousand tokens within a day ("after") | DESIGN-TURNS §3, the brief and its bounds | Changed by task 01a22ccd-43c4: the brief reaches the model once ("The brief's copies"), and the handoff's growing parts share 4 KiB (DESIGN-TURNS §3, "The handoff in the brief"). The starting context after it is computed above; the measured figure follows from the first turns on its release. |

## The brief's copies (2026-11-30)

Whether the model's context holds a `/crew-turn` brief once or twice
(task 01a22ccd-43c4). `scripts/brief-copies-probe.sh` ran on a clean test
host with the team's client, 2.1.286, and the model `haiku`: no
instructions, skills, MCP servers or settings beyond the client's login.
Each run is one fresh conversation of one model call, and the figures are
that call's total input, cache reads and writes included. The filler adds
K tokens to the text.

| Run | What it sends | Total input |
| --- | --- | --- |
| P0 / P1 | a plain prompt, without and with the filler | 6,915 / 12,115 |
| C0 / C1 | `/probe-turn <text>`, a command whose body holds `$ARGUMENTS` | 7,225 / 17,625 |
| B0 / B1 | `/probe-bare <text>`, the same body without the placeholder | 7,228 / 17,628 |

- K = P1 − P0 = 5,200 tokens.
- C1 − C0 = 10,400 = 2.00 K: **the command path holds its arguments
  twice.**
- B1 − B0 = 10,400 = 2.00 K: a body without `$ARGUMENTS` does too, since
  the client then adds the arguments to it.
- These figures answer once or twice only: the host had no member home, so
  its floor of about 6.2 thousand tokens is not a member's starting
  context.

So the launcher now sends the command's text with the brief in it as a
plain prompt (DESIGN-TURNS section 3, "The prompt"). The same host, with
the managed `/crew-turn` file of that change (4,171 bytes), measured it
before and after; the six runs above repeated their figures exactly:

| Run | What it sends | Total input |
| --- | --- | --- |
| R0 / R1 | `/crew-turn <text>` with the real command file, without and with the filler (before) | 8,172 / 18,572 |
| A0 / A1 | the command's text with the text in place of `$ARGUMENTS`, as a plain prompt (after) | 7,862 / 13,062 |

- R1 − R0 = 10,400 = 2.00 K: before, twice.
- A1 − A0 = 5,200 = 1.00 K: **after, once.**

### The starting context after this change (computed)

Computed, not measured: no member's turn has run on a release with this
change yet. The measured figure is read from the turn records of the
team's first turns on that release and added here then.

The inputs:
- the first team's late-day turns ("after", above): the worker's brief
  14,304 bytes with the context at its first call up to 35,514 tokens; the
  coordinator's first user entry 10,892 bytes with the context up to 33,154;
- the fit over those 62 turns: about 23,900 tokens at an empty entry, plus
  0.77 tokens per byte of brief for the worker and 0.88 for the
  coordinator. Each byte was in the context twice, so one copy is about
  0.385 and 0.44 tokens per byte;
- part 2's bound (DESIGN-TURNS section 3, "The handoff in the brief"): the
  growing parts of the handoff take at most 4,096 bytes, as its test holds.

How the parts of the late-day handoff split between the whole parts and
the growing ones was not recorded. So the worker's figure is a range: no
cut of the handoff at all, and a cut down to whole parts as small as the
day's first section (570 bytes):

| Member | Before (measured) | Part 1 only: once | Parts 1 and 2 |
| --- | --- | --- | --- |
| Worker | 35,514 | 23,900 + 0.385 × 14,304 ≈ 29,400 | 23,900 + 0.385 × 11,631 ≈ 28,400 |
| Coordinator | 33,154 | 23,900 + 0.44 × 10,892 ≈ 28,700 | 23,900 + 0.44 × 7,011 ≈ 27,000 |

- **The worker's brief with part 2:** 14,304 − 7,339 + (570 + 4,096) =
  11,631 bytes. If none of the growth was in the growing parts, it stays
  14,304, which is the "part 1 only" column.
- **The coordinator's brief with part 2:** its handoff of about 8,400 bytes
  becomes the header plus at most 4,096. Taking the header as at most the
  first turn's whole file, 423 bytes, gives 10,892 − 8,400 + (423 + 4,096)
  = 7,011 bytes.
- So a late-day turn would start at about 27 to 29.4 thousand tokens,
  against 33 to 35.5 thousand measured. That is near the 25 thousand of an
  early-day turn, and no longer growing with the handoff beyond the
  bound.

## Not measured

- What the 34 thousand tokens of a fresh turn's first model call consist
  of: the client's system prompt, the built-in tool schemas, the list of
  deferred tools (the pilot's turns loaded an MCP tool's schema on demand
  through `ToolSearch` before calling it, so the MCP schemas are likely not
  in the floor), the home's instruction files and the command's text. One
  bare run with an empty prompt, with and without the MCP configuration,
  separates them; increment 3b does it when it sizes the brief.
- A provider's limit in its rejected state, for any client (not provoked).
- Codex and OpenCode authentication failure; Codex's limit events; Codex's
  sandbox and OpenCode's `permission` rules under a headless turn.
- A real API key's absence from a Bash tool call (A5).
- Whether trusting the workspace makes a project's allow rules apply.
- Linux and macOS. Everything ran on Windows. The PowerShell findings are
  Windows ones. The others are expected to hold elsewhere, but were not
  measured there.

## Reproduce

Every run used a fresh directory under the system's temporary directory,
and dummy credential files holding `DUMMYSECRET4242`.

**Claude Code:**
- **A turn:**
  `claude -p PROMPT --output-format stream-json --verbose --model haiku
  --setting-sources project,local --strict-mcp-config --session-id UUID`,
  with stdin closed.
- **Resume:** the same with `--resume UUID`.
- **Permissions:** add `--permission-mode dontAsk --permission-prompts none`,
  and an allow rule in the project's settings, a `--settings FILE`, or
  `--allowedTools RULE`.
  - Ask for exactly one tool call: "Call the Bash tool once with exactly
    this command string and nothing added: …". Otherwise the model may add
    `; echo $?`, and a compound command is judged as a whole.
  - Read `result.permission_denials` and the tool results.
- **Budget:** `--max-budget-usd 0.0001`.
- **Authentication:**
  - a dummy `ANTHROPIC_API_KEY` in the client's environment; or
  - `{"apiKeyHelper": "python helper.py"}` in a `--settings` file, where
    the helper prints a dummy key.

  Add a `SessionStart` hook that records the `ANTHROPIC*` variable names it
  sees.

**Codex:**
- `codex exec --json --skip-git-repo-check --sandbox workspace-write -c
  model_reasoning_effort=low PROMPT`, then
  `codex exec resume THREAD_ID --json PROMPT`, with stdin closed.

**OpenCode:**
- `opencode run --format json -m opencode/ling-3.1-flash-free PROMPT`, then
  the same with `--session ID`.

**The pilot records (the starting context):** per turn of a home's
`logs/turns.jsonl`, take `conversation`, `started_at`, `ended_at`, `usage`
and `cost_usd`. In the client's transcript of that conversation (Claude Code
writes one JSON-lines file per session under its projects directory), take
every `assistant` entry that has `message.usage`, one per `message.id` (a
call with several content blocks is logged as several entries with the same
id), and keep those whose `timestamp` lies between the turn's start and
end. The starting context is the first kept call's `input_tokens` plus
`cache_creation_input_tokens` plus `cache_read_input_tokens`. The
cross-check: the kept calls' cache reads and writes sum to the record's
`usage.cache_read_tokens` and `cache_write_tokens`. The turn's own cost is
`cost_usd` minus the previous record's in the same conversation; a gap is
the time from the previous turn's end to the turn's start.
