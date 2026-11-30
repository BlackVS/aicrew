#!/usr/bin/env bash
# brief-copies-probe.sh: does a headless Claude Code turn hold a slash
# command's arguments once or twice in the model's context?
# (docs/TURN-PROBE.md, "Not measured"; task 01a22ccd-43c4.)
#
# It makes six fresh one-call runs of the client in a scratch home of its
# own, with a HOME and a client configuration directory of its own, so no
# user instruction, skill, MCP server or setting of the machine is loaded:
#
#   P0, P1  a plain prompt: the base text; the base text and a filler
#   C0, C1  `/probe-turn <text>`, a command whose body holds $ARGUMENTS,
#           shaped as the turn command /crew-turn is
#   B0, B1  `/probe-bare <text>`, the same body without $ARGUMENTS
#
# and prints, for each run, only the usage figures of its first model call
# (input, cache creation, cache read, and their total), never a prompt or a
# reply. P1-P0 is K, the filler in the client's own count; C1-C0 near K
# means the context holds the arguments once, near 2K twice. B1-B0 says
# what the body without the placeholder does.
#
# With PROBE_TURN_COMMAND, the managed /crew-turn command file of the tree
# under test, it makes four more runs, before and after the launcher's
# change of 01a22ccd:
#
#   R0, R1  `/crew-turn <text>` with that file: what the launcher sent
#   A0, A1  the file's text after its frontmatter with the text in place of
#           $ARGUMENTS, as a plain prompt: what the launcher sends now
#
# A1-A0 near K means a turn's brief is in its first call once.
#
# Environment:
#   PROBE_CLIENT  the client's executable (default: claude on PATH); use
#                 the version the team runs
#   PROBE_MODEL   the model, as the team's turns name it (required)
#   CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY
#                 the login, passed to the client in its environment and
#                 never printed (one of the two is required)
#   PROBE_HOST_LOGIN=1
#                 use the client's own stored login instead of the two
#                 variables above, and the host's own HOME and client
#                 configuration: only for a clean host whose only user state
#                 is the client's login
#   PROBE_TURN_COMMAND
#                 a /crew-turn command file, for the R and A runs; write it
#                 from a checkout with
#                 AICREW_TURN_COMMAND_OUT=FILE go test ./internal/agent -run TestWriteTurnCommand
#   PROBE_DIR     the scratch directory, relative or absolute (default: a
#                 new one under ${TMPDIR:-/tmp}). The probe owns its home/,
#                 user/, config/ and out/ and empties them first; at the end
#                 it removes them, and the directory itself only when it made
#                 it, unless PROBE_KEEP=1
#
# Each run is one model call with no tools; six calls of a few thousand
# tokens each.
set -euo pipefail

client=${PROBE_CLIENT:-claude}
model=${PROBE_MODEL:?set PROBE_MODEL to the model of the team turns}
if [ "${PROBE_HOST_LOGIN:-}" != 1 ] && [ -z "${CLAUDE_CODE_OAUTH_TOKEN:-}" ] && [ -z "${ANTHROPIC_API_KEY:-}" ]; then
  echo "brief-copies-probe: set CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY for the client's login" >&2
  exit 2
fi
command -v "$client" >/dev/null || { echo "brief-copies-probe: no client at $client" >&2; exit 2; }
# Absolute, since each run changes into home/: a relative path, or a name
# found through a relative PATH entry, would not resolve there.
client=$(command -v "$client")
case $client in
  /*) ;;
  */*) client=$(cd "$(dirname "$client")" && pwd)/$(basename "$client") ;;
esac
command -v python3 >/dev/null || { echo "brief-copies-probe: python3 is required" >&2; exit 2; }

made=
if [ -n "${PROBE_DIR:-}" ]; then
  [ -d "$PROBE_DIR" ] || made=1
  mkdir -p "$PROBE_DIR"
  dir=$PROBE_DIR
else
  dir=$(mktemp -d "${TMPDIR:-/tmp}/brief-copies-probe.XXXXXX")
  made=1
fi
# Absolute, since each run changes into home/.
dir=$(cd "$dir" && pwd)
home=$dir/home
cleanup() {
  rm -rf "$home" "$dir/user" "$dir/config" "$dir/out"
  [ -z "$made" ] || rmdir "$dir"
}
[ "${PROBE_KEEP:-}" = 1 ] || trap cleanup EXIT
# Nothing of an earlier run stays to be reported as this one's.
rm -rf "$home" "$dir/user" "$dir/config" "$dir/out"
mkdir -p "$home/.claude/commands" "$dir/user" "$dir/config" "$dir/out"
echo "brief-copies-probe: client $("$client" --version 2>/dev/null | head -n 1), model $model"

# The command body: fixed text of the turn command's shape around the
# arguments, then an instruction that keeps the reply to one word.
body_head='The turn loop started this turn, a fresh conversation, with the brief below: the state of the attempt on its first line, who and where you are, the frozen task, what started the turn, and where to fetch more. Nobody answers a question during a turn.'
body_tail='Do not act on the brief. Reply with OK and nothing else.'
printf -- '---\ndescription: probe turn\nargument-hint: <brief>\n---\n\n%s\n\n$ARGUMENTS\n\n%s\n' \
  "$body_head" "$body_tail" > "$home/.claude/commands/probe-turn.md"
printf -- '---\ndescription: probe bare\nargument-hint: <brief>\n---\n\n%s\n\n%s\n' \
  "$body_head" "$body_tail" > "$home/.claude/commands/probe-bare.md"

# The base text, about 1 KB, and the filler, about 16 KB: numbered lines
# that no cache or deduplication can fold.
base=$(for i in $(seq 1 12); do
  printf 'Brief line %02d: the attempt is running; the task is frozen; the pull request waits for its review.\n' "$i"
done)
filler=$(for i in $(seq 1 200); do
  printf 'Filler line %03d: a known block that only makes the brief longer, with nothing to act on in it.\n' "$i"
done)

# The client's environment: its own HOME and configuration directory, or
# the host's own with PROBE_HOST_LOGIN=1.
iso=(HOME="$dir/user" CLAUDE_CONFIG_DIR="$dir/config")
[ "${PROBE_HOST_LOGIN:-}" != 1 ] || iso=(PROBE_HOST_LOGIN=1)

# run NAME PROMPT: one fresh conversation, its stream to out/NAME.jsonl.
run() {
  local id
  id=$(python3 -c 'import uuid; print(uuid.uuid4())')
  (cd "$home" && printf '%s' "$2" | env "${iso[@]}" \
    "$client" -p --output-format stream-json --verbose --model "$model" --max-turns 1 --tools "" \
    --strict-mcp-config --permission-mode dontAsk --session-id "$id" > "$dir/out/$1.jsonl" 2> "$dir/out/$1.err") ||
    { echo "brief-copies-probe: run $1 failed (exit $?); its stderr is in $dir/out/$1.err" >&2; PROBE_KEEP=1; trap - EXIT; exit 1; }
}

nl=$'\n'
run P0 "$body_head$nl$nl$base$nl$nl$body_tail"
run P1 "$body_head$nl$nl$base$nl$filler$nl$nl$body_tail"
run C0 "/probe-turn $base"
run C1 "/probe-turn $base$nl$filler"
run B0 "/probe-bare $base"
run B1 "/probe-bare $base$nl$filler"

if [ -n "${PROBE_TURN_COMMAND:-}" ]; then
  cp "$PROBE_TURN_COMMAND" "$home/.claude/commands/crew-turn.md"
  # The launcher's prompt: the file's text after its frontmatter, with the
  # text in place of $ARGUMENTS (internal/agent, TurnPrompt).
  turn_prompt() {
    python3 - "$PROBE_TURN_COMMAND" "$1" <<'PY'
import sys
text = open(sys.argv[1], encoding="utf-8").read()
if not text.startswith("---\n") or "\n---\n\n" not in text[4:]:
    sys.exit("PROBE_TURN_COMMAND has no frontmatter")
body = text[4:].split("\n---\n\n", 1)[1]
if body.count("$ARGUMENTS") != 1:
    sys.exit("PROBE_TURN_COMMAND does not hold $ARGUMENTS once")
sys.stdout.write(body.replace("$ARGUMENTS", sys.argv[2], 1))
PY
  }
  run R0 "/crew-turn $base"
  run R1 "/crew-turn $base$nl$filler"
  a0=$(turn_prompt "$base")
  a1=$(turn_prompt "$base$nl$filler")
  run A0 "$a0"
  run A1 "$a1"
fi

# The first model call's usage of each run, and the comparison. Only
# numbers are printed.
python3 - "$dir/out" "${PROBE_TURN_COMMAND:+turn}" <<'PY'
import json, sys, os
out = sys.argv[1]
def first_usage(name):
    with open(os.path.join(out, name + ".jsonl"), encoding="utf-8") as f:
        for line in f:
            try:
                ev = json.loads(line)
            except ValueError:
                continue
            if ev.get("type") == "assistant":
                u = (ev.get("message") or {}).get("usage") or {}
                parts = [u.get("input_tokens", 0), u.get("cache_creation_input_tokens", 0),
                         u.get("cache_read_input_tokens", 0)]
                return parts + [sum(parts)]
    sys.exit("run %s: no assistant event with usage" % name)
names = ["P0", "P1", "C0", "C1", "B0", "B1"]
if sys.argv[2] == "turn":
    names += ["R0", "R1", "A0", "A1"]
runs = {n: first_usage(n) for n in names}
print("run  input  cache_creation  cache_read  total")
for n, (i, cc, cr, t) in runs.items():
    print("%-3s  %6d  %14d  %10d  %6d" % (n, i, cc, cr, t))
k = runs["P1"][3] - runs["P0"][3]
dc = runs["C1"][3] - runs["C0"][3]
db = runs["B1"][3] - runs["B0"][3]
print("K (P1-P0) = %d" % k)
print("C1-C0 = %d (%.2f K)" % (dc, dc / k if k else float("nan")))
print("B1-B0 = %d (%.2f K)" % (db, db / k if k else float("nan")))
for a, b in (("R1", "R0"), ("A1", "A0")):
    if a in runs:
        d = runs[a][3] - runs[b][3]
        print("%s-%s = %d (%.2f K)" % (a, b, d, d / k if k else float("nan")))
PY
