# shellcheck shell=bash
# The pilot cases P1 to P5, the escalation case E1, the message case M1,
# the lost-entry case L1, the lost-host case L2, the removal case R1 and
# the fault cases F1 to
# F7 (faults.sh) (docs/DESIGN-PILOT-SIMULATION.md, section 6;
# docs/E2E-PILOT-SIM.md for E1), sourced by
# scripts/pilot-sim.sh after its two cycles, or without them for chosen
# cases (select.sh): each case is one fault, or a
# sequence of them, on a cycle of its own, checked by e2e/pilotsim/cases.py
# at the points it names, and the cycle's own checks at its end. P3 leaves
# both members held past the run, so it comes last.
#
# A part of a case that the board tracks as a product gap is checked
# expected-to-fail: xfail waits for what the case asks for, records that it
# did not happen with the gap's task in OUT/expected-to-fail.txt, and fails
# the run when it does happen, since then the gap is closed and the case is
# to be updated.

# The cases' stub scenario: sim-hands reviews READY, each review longer
# than three of the launcher's turn gaps (seq 676).
CASE_SCENARIO="$SCENARIO_REPOS,\"hands\":{\"review_seconds\":50}"
XFAIL=$OUT/expected-to-fail.txt
rm -f "$XFAIL"

. "$SIM/mail.sh"

# fault CASE CMD...: the case's fault, left out when the run skips it.
fault() {
  local c=$1
  shift
  if [ "$SKIP" = "$c" ]; then
    step "case $c: its fault is left out ($*)"
    ev fault case="$c" fault="$*" state=left_out
    return 0
  fi
  ev fault case="$c" fault="$*" state=armed
  "$@"
}
# skipped CASE POINT: a run that left out the case's fault ends here,
# green: the case's absence showed at POINT.
skipped() {
  ev skip_verdict case="$1" verdict=failed_as_expected point="$2"
  ev scenario_end name="$SCENARIO" result=FAIL reason="without its fault, case $1 failed at $2, as expected"
  SCENARIO=
  collect
  step "pilot-sim: green: without its fault, case $1 failed at $2, where its absence should show (reports in $OUT)"
  exit 0
}
# reach CASE POINT SECONDS WHAT CMD...: waitfor, except that a run without
# the case's fault expects WHAT not to happen. SECONDS is elapsed time, the
# predicate's own runs included.
reach() {
  local c=$1 p=$2 limit=$3 what=$4 end=$((SECONDS + $3))
  shift 4
  while :; do
    if "$@" >/dev/null 2>&1; then
      [ "$SKIP" != "$c" ] || fail "AICREW_SIM_SKIP_FAULT=$c: $what happened without the case's fault"
      return 0
    fi
    [ "$SECONDS" -lt "$end" ] || break
    sleep 2
  done
  [ "$SKIP" != "$c" ] || skipped "$c" "$p"
  fail "$what did not happen within ${limit}s"
}
# check_case CASE POINT: the case's checks at POINT on its snapshot, named
# by the subcase where the case has them (F1-claim-request), else by the
# point; a run without the case's fault expects them to fail.
check_case() {
  local code=0
  case $1 in
  *-*) take "$1" ;;
  *) take "$2" ;;
  esac
  python3 "$SIM/cases.py" check "$1" "$2" "$D" || code=$?
  if [ "$code" = 0 ]; then
    ev check snapshot="${D#"$OUT"/}" result=passed
  else
    ev check snapshot="${D#"$OUT"/}" result=failed
  fi
  if [ "$SKIP" = "$1" ]; then
    [ "$code" = 1 ] || fail "AICREW_SIM_SKIP_FAULT=$1: the case's checks at $2 passed without its fault (snapshot $D)"
    skipped "$1" "$2"
  fi
  [ "$code" = 0 ] || fail "case $1: the checks at $2 (snapshot $D)"
}
# xfail TASK WHAT SECONDS CMD...: the gap TASK tracks: WHAT is expected not
# to happen within SECONDS, elapsed time as reach counts it.
xfail() {
  local task=$1 what=$2 end=$((SECONDS + $3))
  shift 3
  while :; do
    if "$@" >/dev/null 2>&1; then
      fail "case $CYCLE: expected to fail ($task), but $what happened: the gap is closed, so update the case"
    fi
    [ "$SECONDS" -lt "$end" ] || break
    sleep 2
  done
  printf '%s\t%s\texpected to fail, and failed: %s\n' "$CYCLE" "$task" "$what" >> "$XFAIL"
  ev observation task="$task" what="expected to fail, and failed: $what"
  step "case $CYCLE: expected to fail ($task), and failed: $what"
}

followup() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" followup "$CYC/peek" "$TASK" "$COORD_ID"; }
has_op() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" has_op "$CYC/peek" "$TASK" "$1"; }
blocked_report() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" blocked_report "$CYC/peek" "$TASK" "$COORD_ID"; }
pilot_reviewing() {
  forge GET "$PILOT/pulls/$PULL" |
    python3 -c 'import json,sys; sys.exit("hands-reviewing" not in [l["name"] for l in json.load(sys.stdin)["labels"]])'
}
# noted ROLE TEXT: the member's handoff has TEXT.
noted() { dc exec -T -u member "sim-$1" grep -qF "$2" "$(mhome "$1")/docs/HANDOFF.md"; }
# checked ROLE VERDICT PULL: the member's launcher logged a delivery check of
# PULL with VERDICT.
checked() {
  dc logs --no-color "sim-$1" 2>&1 | grep -F 'msg="delivery check"' | grep -F "pull=$3 " | grep -qF "verdict=$2"
}
# nudged_hold ROLE KIND: the operator nudges the member, and its hold in
# aicrewd is KIND ("none" for no hold) a few seconds later.
nudged_hold() {
  local id=$WORKER_ID
  [ "$1" = coordinator ] && id=$COORD_ID
  member nudge "$1" "pilot case $CYCLE" && sleep 6 && store_copy "$CYC/peek" &&
    python3 "$SIM/cases.py" hold "$CYC/peek" "$id" "$2"
}

# case_start CASE [SECONDS]: the case's own directory, with no task yet; SECONDS
# is its scenario's bound.
case_start() {
  begin "case-$1" "${2:-1200}"
  CYCLE=$1 CYC=$OUT/case-$1 TASK= PULL= MERGE= FIRST=
  rm -rf "$CYC"
  mkdir -p "$CYC"
  step "case $1"
}
# offered: the case's task filed and offered, the worker held at the offer.
offered() {
  hold worker "case $CYCLE: the offer"
  file_task
  waitfor "the coordinator's triage and offer of task $TASK" 300 at 'offered/* 0'
}
# case_done CASE: the coordinator's review, the operator's merge, the
# delivery record, and the cycle's checks at the step done.
case_done() {
  member resume worker
  member resume coordinator
  waitfor "the coordinator's review" 600 at 'running/accepted 1'
  PULL=$(python3 "$SIM/cycle.py" pull "$CYC/peek" "$TASK")
  hold coordinator "case $1: the operator's merge"
  [ "$1" != E1 ] || architect_merges
  merge
  waitfor "sim-ci's status on the merge commit of #$PULL" 120 pilot_ci_is "$MERGE" success
  member resume coordinator
  delivered
  snapshot done "$1"
}

# architect_merges: the seat's merges list, as /arch-merges reads it,
# names the case's attempt that waits for the operator's merge.
architect_merges() {
  local merges
  merges=$(docline architect-merges) || fail "docs/BRING-UP.md: no line for step architect-merges"
  arch sh -c "$merges" > "$CYC/merges-waiting.json" || fail "case E1: aicrew merges from the seat"
  python3 "$SIM/bringup.py" merges "$CYC/merges-waiting.json" "$TASK" "https://sim-gitea:3000/operator/pilot/pulls/$PULL" ||
    fail "case E1: the seat's merges list does not name the attempt that waits ($CYC/merges-waiting.json)"
  asserted architect-session-start
}

# P1: the worker never acks; the coordinator's follow-up has no bound yet.
case_p1() {
  case_start P1
  scenario "{$CASE_SCENARIO}"
  hold worker "case P1: its scenario"
  fault P1 member_scenario worker '{"never_ack":true}'
  offered
  member resume worker
  waitfor "the worker's accept" 300 at 'running/* *'
  hold worker "case P1: the unacked offer"
  check_case P1 unacked
  xfail 01a18ce5-334e-7000-abc8-b07f40704f12 "the coordinator's follow-up on the worker's unacked offer within 120s" 120 followup
  member_scenario worker '{}'
  case_done P1
}

# forge_by_proxy: the worker's sim-gitea is sim-px-forge; forge_direct ends it.
forge_by_proxy() {
  local ip
  ip=$(dc exec -T sim-worker getent hosts sim-px-forge) || return 1
  dc exec -T -u root sim-worker sh -c 'cp /etc/hosts /tmp/hosts.direct && echo "$1 sim-gitea" >> /etc/hosts' sh "${ip%% *}"
}
forge_direct() { dc exec -T -u root sim-worker sh -c 'cat /tmp/hosts.direct > /etc/hosts'; }

# P2: the worker pushes while hands-reviewing is on; the stale review does
# not count and the request is renewed for the new head. Before that, the
# answer to its open comes too late (part P2-open).
case_p2() {
  case_start P2
  scenario "{$CASE_SCENARIO}"
  hold worker "case P2: its scenario"
  fault P2 member_scenario worker '{"push_during_review":true}'
  offered
  hold coordinator "case P2: the submit checks"
  # P2-open: the forge makes the pull request, and its answer comes after
  # the 20 seconds the worker's command waits for it.
  forge_by_proxy || fail "case P2: the worker's forge through sim-px-forge"
  arm forge P2-open delay_reply POST '^/api/v1/repos/operator/pilot/pulls$' -delay 25s
  member resume worker
  waitfor "the worker's pull request" 300 at 'running/* 1'
  forge_direct || fail "case P2: the worker's forge without the proxy"
  PULL=$(python3 "$SIM/cycle.py" pull "$CYC/peek" "$TASK")
  # A worker waiting on its gates gets no turn until the review lands: the
  # operator's nudge gives it one while sim-hands reviews.
  waitfor "sim-hands taking #$PULL" 120 pilot_reviewing
  member nudge worker "case P2: a turn during the review"
  waitfor "the worker's submit" 600 at 'running/submitted 1'
  hold worker "case P2: the submit checks"
  PULL=$(python3 "$SIM/cycle.py" pull "$CYC/peek" "$TASK")
  check_case P2-open open
  check_case P2 submit
  member_scenario worker '{}'
  case_done P2
}

# P3: a daily-budget hold on the coordinator and a login hold (401) on the
# worker reach aicrewd, `aicrew status` and, for the worker's, the
# coordinator; the launcher backs off. A hold's end once its cause is
# cleared waits for the operator's re-check, and an unserved model (404)
# reports no hold: both are gaps the board tracks.
case_p3() {
  case_start P3
  hold coordinator "case P3: its scenario"
  fault P3 member_scenario coordinator '{"cost_usd":60}'
  member resume coordinator
  reach P3 budget 300 "the coordinator's daily-budget hold" nudged_hold coordinator daily_budget
  hold worker "case P3: its scenario"
  fault P3 member_scenario worker '{"result":"login"}'
  member resume worker
  reach P3 login 300 "the worker's login hold" nudged_hold worker needs_login
  check_case P3 held
  hold worker "case P3: the login is back"
  member_scenario worker '{}'
  member resume worker
  xfail 01a18ce5-335f-7000-9cd6-f522f638f66a "the worker's login hold ends once the login is back, within 120s" 120 \
    nudged_hold worker none
  # A member's backoff leaves it one held outcome per run, and the login
  # hold took the worker's: the model variant ({"result":"model"}) is not
  # run here.
  printf '%s\t%s\t%s\n' P3 01a176ba-db7d-7000-ae0c-9b465d5b859b \
    'expected to fail, not run: an unserved model (404) reports no hold; reproducer: the member scenario {"result":"model"}' \
    >> "$XFAIL"
}

# P4: the worker stalls; the launcher's stall rule blocks the attempt, the
# coordinator sees the block and answers, and the worker resumes.
case_p4() {
  case_start P4
  scenario "{$CASE_SCENARIO}"
  hold worker "case P4: its scenario"
  fault P4 member_scenario worker '{"stall":true}'
  offered
  hold coordinator "case P4: the block's checks"
  member resume worker
  reach P4 blocked 300 "the launcher's block of the stalled attempt" at 'running/blocked *'
  hold worker "case P4: the block's checks"
  member_scenario worker '{}'
  # The blocked-wake subscription delivers the report on a later tick.
  waitfor "the coordinator's blocked report" 120 blocked_report
  check_case P4 blocked
  member resume coordinator
  waitfor "the coordinator's answer" 300 has_op attempt.answer
  waitfor "sim-coordinator's turn to end" 120 idle coordinator
  check_case P4 answered
  case_done P4
}

# E1: the escalation case (docs/E2E-PILOT-SIM.md, "The escalation case").
# The worker stalls and the launcher blocks the attempt, as in P4; the
# coordinator raises an escalation on it instead of answering. The runner is
# the architect session: in sim-architect, the directory `aicrew architect
# init` wrote holds the architect credential the operator issued in
# sim-aicrewd, and `aicrew escalations wait` there tells it of the raise. It
# answers under that credential and mirrors the answer on the task, and the
# coordinator and the worker act on the answer's message.
#
# Between the raise and the answer the runner makes no operator call: it
# neither pauses, nudges nor snapshots, and reads only the wait's output.
# aicrewd's audit records commands, not reads, so that no list or show ran
# between the raise and the wait's return rests on the runner's own log of
# the architect's commands (CYC/architect.log), not on a record of aicrewd.
# The architect's machine is sim-architect, its user sessiond (the image's
# user; no aicrewd runs there), and its directory the document's
# ~/aicrew/architect. The operator's commands run in sim-aicrewd, as the
# service user (op) or as the operator's SSH login `ops` (the
# image's Debian already has a group named operator).
ARCH_DIR=/home/sessiond/aicrew/architect
ARCH_ENV=()
# arch CMD...: the architect session's command, in its directory, with the
# environment the directory's .claude/settings.json gives the session; each
# is logged with its start time.
arch() {
  printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" "$*" >> "$CYC/architect.log"
  dc exec -T -u sessiond -w "$ARCH_DIR" -e PATH=/opt/aicrew-prebuilt:/usr/bin:/bin "${ARCH_ENV[@]}" sim-architect "$@"
}
# On the architect's machine, as its user, in its home, with aicrew on PATH
# as the one-liner leaves it; and as the operator's login on aicrewd's host.
archhost() {
  dc exec -T -u sessiond -w /home/sessiond -e HOME=/home/sessiond -e PATH=/opt/aicrew-prebuilt:/usr/bin:/bin sim-architect "$@"
}
oplogin() { dc exec -T -u ops -w /home/ops -e HOME=/home/ops -e USER=ops sim-aicrewd "$@"; }
# archdoc RUNNER ID [docstep options]: step ID's line run by RUNNER in its
# home, its output on stdout; the step is recorded as run.
archdoc() {
  local runner=$1 id=$2 line
  shift 2
  line=$(docline "$id" "$@") || fail "docs/BRING-UP.md: no line for step $id"
  "$runner" sh -c "$line" || return
  echo "$id" >> "$OUT/docsteps.ran"
}
# expect_out WHAT WANT GOT: a step's printed line is the document's.
expect_out() { [ "$3" = "$2" ] || fail "case E1: $1 printed '$3', not '$2'"; }
# known_secret RUNNER FILE: a credential carried without the runner is
# added to the run's known secrets, for the redaction check, by a pipe.
known_secret() { { "$1" cat "$2"; echo; } >> "$KNOWN_DIR/secrets"; }
# architect_ssh: the architect's machine logs in to aicrewd's host as
# `ops` with a key made for this run in sim-architect, which trusts
# sim-aicrewd's own host key, read from it rather than scanned. Both stay in
# the containers' filesystems, which the run's `down -v` removes.
architect_ssh() {
  archhost sh -c 'install -d -m 700 ~/.ssh && rm -f ~/.ssh/id_ed25519* && ssh-keygen -q -t ed25519 -N "" -f ~/.ssh/id_ed25519' ||
    fail "case E1: the architect machine's SSH key"
  archhost cat .ssh/id_ed25519.pub |
    oplogin sh -c 'install -d -m 700 ~/.ssh && cat > ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys' ||
    fail "case E1: the operator login's authorized key"
  dc exec -T sim-aicrewd cat /etc/ssh/ssh_host_ed25519_key.pub | awk '{print "sim-aicrewd", $1, $2}' |
    archhost sh -c 'cat > ~/.ssh/known_hosts' || fail "case E1: aicrewd host's key on the architect machine"
}
# architect_init: docs/BRING-UP.md step 8, both arrangements, by the
# document's lines: the directory on the architect's machine; on aicrewd's
# host the one-machine line into a directory there (the throwaway
# credential that the revoke then ends), and the two-machine carrying:
# issued to a file as the service user, handed to the login user, carried
# by scp, and gone from the host. The seat then answers with the carried
# credential.
architect_init() {
  local env
  local conn=(-set PROJECT="$PROJECT" -set AICREWD=sim-aicrewd -set PORT=9443 -alt -set "PIN=${PIN_SIM_AICREWD#sha256-}")
  archdoc archhost architect-init "${conn[@]}" > /dev/null 2> "$CYC/init-archhost.err" ||
    fail "case E1: aicrew architect init on the architect's machine ($CYC/init-archhost.err)"
  # One machine: the directory and its credential where the operator's are.
  archdoc op architect-init "${conn[@]}" > /dev/null 2> "$CYC/init-op.err" ||
    fail "case E1: aicrew architect init on aicrewd's host ($CYC/init-op.err)"
  # Its last lines, and creds/ owner-only, on both machines (Linux).
  # sessiond's directory on both machines: ARCH_DIR.
  python3 "$SIM/bringup.py" archinit "$CYC/init-archhost.err" "$ARCH_DIR" || fail "case E1: architect init's lines ($CYC/init-archhost.err)"
  python3 "$SIM/bringup.py" archinit "$CYC/init-op.err" "$ARCH_DIR" || fail "case E1: architect init's lines ($CYC/init-op.err)"
  expect_out "the architect directory's creds/" 700 "$(archhost sh -c 'stat -c %a ~/aicrew/architect/creds')"
  expect_out "the one-machine architect directory's creds/" 700 "$(op stat -c %a "$ARCH_DIR/creds")"
  asserted architect-init-lines
  archdoc op architect-credential-here > "$CYC/credential-here.json" || fail "case E1: the one-machine credential"
  known_secret op /home/sessiond/aicrew/architect/creds/aicrew.architect
  # Two machines, in the document's order.
  archdoc op architect-credential-file > "$CYC/credential-file.json" || fail "case E1: the credential issued to a file"
  known_secret op /home/sessiond/aicrew/etc/architect-planning.token
  expect_out "the issued file's rights" "600 sessiond" "$(archdoc op architect-file-rights)"
  archdoc op architect-credential-list > "$CYC/credential-list.json" || fail "case E1: aicrew architect credential list"
  grep -q '"planning"' "$CYC/credential-list.json" || fail "case E1: the credential list has no label planning ($CYC/credential-list.json)"
  expect_out "the issued credential's JSON" /home/sessiond/aicrew/etc/architect-planning.token \
    "$(json_field output < "$CYC/credential-file.json")"
  asserted architect-credential-issued
  archdoc oplogin architect-handover || fail "case E1: the handover to the operator's login"
  architect_ssh
  archdoc archhost architect-carry -set AICREWD_HOST=ops@sim-aicrewd || fail "case E1: the carrying by scp"
  expect_out "the carried file's rights" 600 "$(archdoc archhost architect-carried-rights)"
  asserted architect-carried-rights
  expect_out "the host's copies" gone "$(archdoc oplogin architect-carry-gone)"
  oplogin sh -c 'test ! -e ~/architect-planning.token && sudo test ! -e ~sessiond/aicrew/etc/architect-planning.token' ||
    fail "case E1: a copy of the carried credential is left on aicrewd's host"
  expect_out "the operator credential's path" absent "$(archdoc archhost architect-no-operator-token)"
  # The whole filesystem, but the kernel's pseudo-filesystems: the search
  # must complete, and then find nothing.
  local found
  found=$(dc exec -T sim-architect find / \( -path /proc -o -path /sys -o -path /dev \) -prune -o \
    -name operator.token -print -quit) || fail "case E1: the search for an operator.token on the architect's machine"
  [ -z "$found" ] || fail "case E1: an operator.token is on the architect's machine: $found"
  # The throwaway one-machine credential is withdrawn; the carried one stays.
  ARCH_THROWAWAY=$(json_field id < "$CYC/credential-here.json") ||
    fail "case E1: the one-machine credential's id ($CYC/credential-here.json)"
  ARCH_CRED_ID=$(json_field id < "$CYC/credential-file.json") || fail "case E1: the carried credential's id ($CYC/credential-file.json)"
  archdoc op architect-credential-revoke -set ID="$ARCH_THROWAWAY" > /dev/null || fail "case E1: aicrew architect credential revoke"
  archdoc archhost architect-status "${conn[@]}" > "$CYC/architect-status.json" || fail "case E1: aicrew status from the seat"
  python3 "$SIM/smoke.py" status "$CYC/architect-status.json" coordinator worker independent ||
    fail "case E1: the seat's aicrew status ($CYC/architect-status.json)"
  asserted architect-status-members
  env=$(dc exec -T -u sessiond sim-architect cat "$ARCH_DIR/.claude/settings.json" |
    python3 -c 'import json,sys
for k, v in json.load(sys.stdin)["env"].items():
    print("-e"); print("%s=%s" % (k, v))') || fail "case E1: the architect directory's settings ($ARCH_DIR/.claude/settings.json)"
  [ -n "$env" ] || fail "case E1: the architect directory's settings name no environment"
  mapfile -t ARCH_ENV <<<"$env"
  [ "${#ARCH_ENV[@]}" -gt 0 ] || fail "case E1: the architect directory's settings name no environment"
  # The seat's merges list, as /arch-merges reads it.
  local merges
  merges=$(docline architect-merges) || fail "docs/BRING-UP.md: no line for step architect-merges"
  arch sh -c "$merges" > "$CYC/architect-merges.out" || fail "case E1: aicrew merges from the seat"
  echo architect-merges >> "$OUT/docsteps.ran"
}
# architect_wait: the session's background wait. Its output, exit code and
# the time it returned go to CYC/wait.*.
architect_wait() {
  rm -f "$CYC"/wait.*
  (
    code=0
    arch aicrew escalations wait --interval 15 > "$CYC/wait.out" 2> "$CYC/wait.err" || code=$?
    date -u +%Y-%m-%dT%H:%M:%S.%NZ > "$CYC/wait.returned.new"
    echo "$code" > "$CYC/wait.code"
    mv "$CYC/wait.returned.new" "$CYC/wait.returned"
  ) &
}
claimed() { dc exec -T -u sessiond sim-architect test -s "$ARCH_DIR/state/escalations-seen.json"; }
wait_returned() { [ -s "$CYC/wait.returned" ]; }
answer_acked() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" answer_acked "$CYC/peek" "$TASK" "$COORD_ID" "$WORKER_ID"; }
not_blocked() { ! at 'running/blocked *'; }

case_e1() {
  local creds
  case_start E1
  scenario "{$CASE_SCENARIO}"
  architect_init
  hold coordinator "case E1: its scenario"
  member_scenario coordinator '{"escalate_blocked":true}'
  member resume coordinator
  hold worker "case E1: its scenario"
  fault E1 member_scenario worker '{"stall":true}'
  offered
  hold coordinator "case E1: the block's checks"
  member resume worker
  reach E1 blocked 300 "the launcher's block of the stalled attempt" at 'running/blocked *'
  hold worker "case E1: the block's checks"
  member_scenario worker '{}'
  waitfor "the coordinator's blocked report" 120 blocked_report
  check_case E1 blocked
  # The architect session's wait runs before the raise; the members are
  # resumed before it too, so no operator call falls between the raise
  # and the answer.
  architect_wait
  waitfor "the architect's wait to claim its seen set" 60 claimed
  member resume worker
  member resume coordinator
  waitfor "the architect's wait to return" 120 wait_returned
  local esc
  esc=$(sed -n 's/^escalation \([0-9a-f-]*\) .*/\1/p' "$CYC/wait.out" | head -n 1)
  [ -n "$esc" ] || fail "case E1: the wait returned no escalation (exit $(cat "$CYC/wait.code"); $CYC/wait.out, $CYC/wait.err)"
  # The session's start hook, as the directory's settings name it, lists
  # the open escalation.
  local hook
  hook=$(dc exec -T -u sessiond sim-architect cat "$ARCH_DIR/.claude/settings.json" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["hooks"]["SessionStart"][0]["hooks"][0]["command"])') ||
    fail "case E1: the start hook in the architect directory's settings"
  arch sh -c "$hook" > "$CYC/start-hook.json" || fail "case E1: the start hook ($hook)"
  python3 "$SIM/bringup.py" escalations "$CYC/start-hook.json" "$esc" ||
    fail "case E1: the start hook does not list the open escalation ($CYC/start-hook.json)"
  arch aicrew escalations show --id "$esc" > "$CYC/show.out" || fail "case E1: aicrew escalations show"
  arch aicrew escalations answer --id "$esc" --decision "go on" \
    --rationale "The stall was the case's fault; nothing else blocks the task." > "$CYC/answer.out" ||
    fail "case E1: aicrew escalations answer"
  # The mirror of the answer on the task, as the architect session posts it
  # with the operator's aimem user (here the hub's admin, who files the task).
  store_copy "$CYC/peek"
  local full
  full=$(python3 "$SIM/cases.py" escalation_of "$CYC/peek" "$TASK") || fail "case E1: no escalation on task $TASK"
  hubapi POST "/v1/tasks/$TASK/comments" "{\"body\":\"[escalation.answer $full]\\n\\ngo on: the stall was the case's fault; nothing else blocks the task.\"}" > /dev/null
  waitfor "the members' acks of the answer" 300 answer_acked
  waitfor "the coordinator's answer to the worker" 300 has_op attempt.answer
  waitfor "the attempt to leave blocked" 300 not_blocked
  waitfor "sim-coordinator's turn to end" 120 idle coordinator
  fact_of wait python3 "$SIM/cases.py" wait_fact "$CYC"
  fact architect_credential "$ARCH_CRED_ID"
  fact architect_throwaway "$ARCH_THROWAWAY"
  creds=$(dc exec -T -u sessiond sim-architect ls -A "$ARCH_DIR/creds" |
    python3 -c 'import json,sys; print(json.dumps(sys.stdin.read().split()))') || fail "case E1: the architect's creds/ ($ARCH_DIR/creds)"
  fact architect_creds "$creds"
  check_case E1 answered
  case_done E1
  # The cases after E1 have the plain coordinator.
  hold coordinator "case E1: its scenario's end"
  member_scenario coordinator '{}'
  member resume coordinator
}

# O1: the operator during a cycle (docs/BRING-UP.md, "The operator during a
# cycle"), by the document's own lines in sim-aicrewd, where the operator's
# commands run (arrangement 1). The worker stalls and the coordinator raises
# an escalation on the blocked attempt, as in E1; the operator reads the
# team's state, finds the escalation, reads and answers it, and pauses and
# resumes the team; the cycle then ends with its pull request merged and
# delivered. No mirror is posted on the task: the document asks none of the
# operator.
# opjson ID FILE [docstep options]: step ID by op, its JSON into CYC/FILE.
opjson() {
  local id=$1 file=$2
  shift 2
  doc op /home/sessiond "$id" "$@" > "$CYC/$file" || fail "case $CYCLE: docs/BRING-UP.md's step $id"
}
# open_escalation: aicrew escalations list --open lists one for the task;
# its id goes to CYC/escalation.
open_escalation() {
  opjson escalations-list list.json
  python3 -c 'import json,sys
ids = [e["id"] for e in json.load(open(sys.argv[1])) or [] if e["task"]["task_id"] == sys.argv[2]]
assert len(ids) == 1
print(ids[0])' "$CYC/list.json" "$TASK" > "$CYC/escalation" 2>/dev/null
}
# team_state WHAT PY: aicrew team state; PY, a Python expression over the
# state `s` and the members by label `m`, holds.
team_state() {
  opjson team-state "state-$1.json"
  python3 -c 'import json,sys
s = json.load(open(sys.argv[1]))
m = {x["label"]: x for x in s["members"]}
sys.exit(0 if eval(sys.argv[2]) else 1)' "$CYC/state-$1.json" "$2"
}
attempt_unblocked() {
  team_state unblocked '(m["worker"].get("open_attempt") or {}).get("phase") not in (None, "blocked")'
}
case_o1() {
  case_start O1
  scenario "{$CASE_SCENARIO}"
  hold coordinator "case O1: its scenario"
  member_scenario coordinator '{"escalate_blocked":true}'
  member resume coordinator
  hold worker "case O1: its scenario"
  member_scenario worker '{"stall":true}'
  offered
  member resume worker
  waitfor "the launcher's block of the stalled attempt" 300 at 'running/blocked *'
  hold worker "case O1: the block"
  member_scenario worker '{}'
  member resume worker
  # The team's state shows the blocked attempt with its reason.
  team_state blocked 'm["worker"]["open_attempt"]["phase"] == "blocked" and m["worker"]["open_attempt"].get("block") and "coordinator" in m' ||
    fail "case O1: aicrew team state does not show the worker's attempt blocked ($CYC/state-blocked.json)"
  waitfor "the coordinator's escalation in aicrew escalations list --open" 300 open_escalation
  local esc
  esc=$(cat "$CYC/escalation")
  opjson escalations-show show.json -set "ESCALATION=$esc"
  python3 -c 'import json,sys; e = json.load(open(sys.argv[1])); assert e["id"] == sys.argv[2] and e["question"] and not e.get("answer")' \
    "$CYC/show.json" "$esc" || fail "case O1: aicrew escalations show ($CYC/show.json)"
  opjson escalations-answer answer.json -set "ESCALATION=$esc" -set "DECISION=go on" \
    -set "RATIONALE=The stall was the case's fault; nothing else blocks the task."
  python3 -c 'import json,sys; e = json.load(open(sys.argv[1])); assert e["id"] == sys.argv[2] and e["answer"]' \
    "$CYC/answer.json" "$esc" || fail "case O1: the answer printed no answer ($CYC/answer.json)"
  opjson escalations-list list-after.json
  python3 -c 'import json,sys; assert sys.argv[2] not in [e["id"] for e in json.load(open(sys.argv[1])) or []]' \
    "$CYC/list-after.json" "$esc" || fail "case O1: the answered escalation is still open ($CYC/list-after.json)"
  asserted escalation-answered
  waitfor "the attempt to leave blocked in aicrew team state" 300 attempt_unblocked
  waitfor "sim-coordinator's turn to end" 120 idle coordinator
  # The pause holds the members' turns and shows in the team's state; the
  # resume lifts it.
  opjson team-pause pause.json -set "REASON=case O1: the operator looks"
  team_state paused 's.get("paused") and s["paused"].get("reason") == "case O1: the operator looks" and "coordinator" in m and "worker" in m' ||
    fail "case O1: aicrew team state does not show the pause and the members ($CYC/state-paused.json)"
  asserted team-state-shown
  opjson team-resume resume.json
  team_state resumed 'not s.get("paused")' || fail "case O1: the team is still paused ($CYC/state-resumed.json)"
  asserted pause-resume
  case_done O1
  hold coordinator "case O1: its scenario's end"
  member_scenario coordinator '{}'
  member resume coordinator
}

# E2: the operator answers from the operator's own command line
# (docs/DESIGN-OPERATOR-SEAT.md, section 6; docs/E2E-PILOT-SIM.md, "The
# operator's own command line"). It runs before E1, so aicrewd's container,
# which holds the operator credential, holds no architect directory yet;
# the case checks that at the answer. The worker stalls and the coordinator
# raises an escalation on the blocked attempt, as in O1, and mirrors it on
# the task while the worker still holds it (step 2). The operator's login
# runs the three lines of docs/DEVELOPMENT.md ("The operator's own command
# line"); the runner pastes the mirror that `answer` printed with an
# ordinary aimem user's token, the operator's own aimem user, not the hub
# admin's.
E2_USER=sim-operator
# e2_user: the operator's own aimem user on the hub, with a grant on the
# project and a token for this case; the token stays in the hub's
# container, which the run's `down -v` removes.
e2_user() {
  hub sh -c 'rm -rf ~/e2 && install -d -m 700 ~/e2' || fail "case E2: the operator user's directory on the hub"
  hub aimem access user-add --user-name "$E2_USER" > "$CYC/user-add.json" || fail "case E2: aimem access user-add"
  hub aimem access grant add --project "$PROJECT" --user-name "$E2_USER" > /dev/null ||
    fail "case E2: aimem access grant add"
  hub aimem access token-issue-user --user-name "$E2_USER" --label "$E2_USER" --expires +1d \
    --output /home/aimem/e2/op.token > /dev/null || fail "case E2: aimem access token-issue-user"
  known_secret hub /home/aimem/e2/op.token
}
# e2_paste FILE: the mirror's comment (FILE's lines after the introducing
# one) posted on the task with the operator's own aimem token.
e2_paste() {
  python3 -c 'import json,sys
lines = open(sys.argv[1]).read().split("\n")
assert lines[0].startswith("Paste this as a comment on task ") and lines[1] == ""
print(json.dumps({"body": "\n".join(lines[2:]).strip()}))' "$1" > "$CYC/mirror.json" || fail "case E2: the printed mirror ($1)"
  hub sh -c 'curl -fsS --cacert /sim/tls/ca.pem -X POST -H "Authorization: Bearer $(cat ~/e2/op.token)" \
    -H "Content-Type: application/json" -H "Idempotency-Key: sim-e2-mirror" --data-binary @- \
    "https://sim-aimem:8440/v1/tasks/$1/comments"' sh "$TASK" < "$CYC/mirror.json" > "$CYC/mirror-posted.json" ||
    fail "case E2: the mirror's comment with the operator's own aimem token"
}
# request_mirrored ID: the task's comments have the request's mirror.
request_mirrored() {
  hubapi GET "/v1/tasks/$TASK/comments" |
    python3 -c 'import json,sys
d = json.load(sys.stdin)
cs = d.get("comments", []) if isinstance(d, dict) else d
sys.exit(0 if any((c.get("body") or "").startswith("[escalation.request %s]" % sys.argv[1]) for c in cs) else 1)' "$1"
}
case_e2() {
  local esc
  case_start E2
  scenario "{$CASE_SCENARIO}"
  e2_user
  hold coordinator "case E2: its scenario"
  member_scenario coordinator '{"escalate_blocked":true}'
  member resume coordinator
  hold worker "case E2: its scenario"
  member_scenario worker '{"stall":true}'
  offered
  member resume worker
  waitfor "the launcher's block of the stalled attempt" 300 at 'running/blocked *'
  hold worker "case E2: the block"
  member_scenario worker '{}'
  member resume worker
  waitfor "the coordinator's escalation in aicrew escalations list --open" 300 open_escalation
  esc=$(cat "$CYC/escalation")
  # Step 2: the request's mirror on the board while the worker holds the
  # task, both in one snapshot.
  waitfor "the coordinator's [escalation.request] comment on the held task" 300 request_mirrored "$esc"
  check_case E2 held
  # Step 3: the operator's login, which holds the operator credential and
  # no architect directory, runs docs/DEVELOPMENT.md's three lines.
  op sh -c 'test ! -e "$1"' sh "$ARCH_DIR" || fail "case E2: aicrewd's container holds an architect directory ($ARCH_DIR)"
  fact arch_dir_absent true
  op aicrew escalations list --open > "$CYC/list-op.json" || fail "case E2: aicrew escalations list --open"
  op aicrew escalations show --id "${esc:0:13}" > "$CYC/show.json" || fail "case E2: aicrew escalations show"
  op aicrew escalations answer --id "${esc:0:13}" --decision "go on" \
    --rationale "The stall was the case's fault; nothing else blocks the task." \
    > "$CYC/answer.json" 2> "$CYC/mirror.txt" || fail "case E2: aicrew escalations answer ($CYC/mirror.txt)"
  # Step 4: the mirror, as printed, pasted with the operator's own token.
  e2_paste "$CYC/mirror.txt"
  fact_of mirror_posted cat "$CYC/mirror-posted.json"
  fact_of mirror_printed cat "$CYC/mirror.txt"
  # Step 5: the return.
  waitfor "the members' acks of the answer" 300 answer_acked
  waitfor "the coordinator's answer to the worker" 300 has_op attempt.answer
  waitfor "the attempt to leave blocked" 300 not_blocked
  waitfor "sim-coordinator's turn to end" 120 idle coordinator
  check_case E2 answered
  case_done E2
  hold coordinator "case E2: its scenario's end"
  member_scenario coordinator '{}'
  member resume coordinator
}

# U1: a member whose turns leave one message unacknowledged (task
# 01a1fa19). The independent member never acknowledges; the operator's
# note is its one message. Its turns wait 10 seconds, then 40 (member.sh's
# turns.unacked_wait), and after the third it is held: the team's state
# shows the hold with the message and the count, and the coordinator is
# told once. A second note gives exactly one more turn, no sooner than 40
# seconds after the last, with the hold still shown and not told again.
# The team's pause, as docs/BRING-UP.md writes it, clears the hold, and
# the resume lets the member, acknowledging again, go on.
U1_WAIT=10
# member_turns ROLE FROM: the member's turn records after its first FROM.
member_turns() {
  dc exec -T -u member "sim-$1" sh -c 'tail -n +"$(($2 + 1))" "$1/logs/turns.jsonl"' sh "$(mhome "$1")" "$2"
}
# u1_turns N: the member's turns since the case began are N.
u1_turns() {
  local mark
  mark=$(turn_mark indep) && [ "${mark#* }" -ge "$((U1_FROM + $1))" ] && [ "${mark%% *}" = idle ]
}
# u1_check N: the U1 checks with N turns on the messages (cases.py unacked).
u1_check() {
  member_turns indep "$U1_FROM" > "$CYC/turns-$1.jsonl" && store_copy "$CYC/peek" &&
    python3 "$SIM/cases.py" unacked "$CYC/turns-$1.jsonl" "$CYC/peek" "$COORD_ID" "$INDEP_ID" "$1" "$U1_WAIT" \
      > "$CYC/u1-$1.json"
}
case_u1() {
  local facts
  case_start U1
  # The case counts the messages the member leaves unacknowledged, and every
  # attempt of a case before it sends the member some.
  waitfor "the team's acknowledgement of the messages of the cases before" 300 team_state before \
    'all(v["unacknowledged"] == 0 for v in m.values())'
  hold indep "case U1: its scenario"
  fault U1 member_scenario indep '{"never_ack":true}'
  U1_FROM=$(turn_mark indep)
  U1_FROM=${U1_FROM#* }
  member resume indep
  member nudge indep "case U1: a message the member leaves unacknowledged"
  reach U1 held 300 "the member's unacknowledged hold in aicrew team state" team_state held \
    '(m["independent"].get("hold") or {}).get("kind") == "unacknowledged" and m["independent"]["hold"]["turns"] == 3'
  # No fourth turn on the old message: the hold's next turn is a day on.
  sleep $((5 * U1_WAIT))
  u1_check 3 || fail "case U1: three turns, then the hold ($CYC/u1-3.json)"
  facts=$(cat "$CYC/u1-3.json") || fail "case U1: no record of the check after 3 turns"
  ev u1 turns=3 facts="$facts"
  member nudge indep "case U1: a second message to the held member"
  waitfor "the held member's one turn on the new message" 300 u1_turns 4
  sleep $((5 * U1_WAIT))
  u1_check 4 || fail "case U1: one more turn on the new message, the hold not told again ($CYC/u1-4.json)"
  facts=$(cat "$CYC/u1-4.json") || fail "case U1: no record of the check after 4 turns"
  ev u1 turns=4 facts="$facts"
  team_state held-new '(m["independent"].get("hold") or {}).get("kind") == "unacknowledged" and len(m["independent"]["hold"]["messages"]) == 2 and m["independent"]["unacknowledged"] == 2' ||
    fail "case U1: the team state does not show the held member with both messages ($CYC/state-held-new.json)"
  opjson team-pause pause.json -set "REASON=case U1: the operator looks at the held member"
  waitfor "the pause to clear the member's hold in aicrew team state" 120 team_state cleared \
    'not m["independent"].get("hold")'
  hold indep "case U1: its scenario's end"
  member_scenario indep '{}'
  opjson team-resume resume.json
  member resume indep
  waitfor "the member's acknowledgement after the resume" 120 team_state acked 'm["independent"]["unacknowledged"] == 0'
}

# P5: the CI fails on the first head and the rework's second head carries
# the gates; then the merge commit's CI stays pending, and the coordinator's
# launcher's delivery check answers pending, which is never recorded as
# delivered and gives no turn. Once the CI succeeds, the launcher's next read
# confirms the delivery with no wake (task 01a1fa19-19a4).
case_p5() {
  case_start P5
  scenario "{$CASE_SCENARIO}"
  fault P5 scenario "{$CASE_SCENARIO,\"ci\":{\"state\":\"failure\"}}"
  offered
  hold coordinator "case P5: the submit checks"
  member resume worker
  waitfor "the worker's pull request" 300 at 'running/* 1'
  hold worker "case P5: the first head's CI"
  PULL=$(python3 "$SIM/cycle.py" pull "$CYC/peek" "$TASK")
  FIRST=$(pilot_field head.sha)
  reach P5 first-head 120 "sim-ci's failure on the first head" pilot_ci_is "$FIRST" failure
  scenario "{$CASE_SCENARIO}"
  member resume worker
  waitfor "the worker's submit at a second head" 600 at 'running/submitted 1'
  hold worker "case P5: the submit checks"
  check_case P5 submit
  # The worker submits once more after its launcher's submit, as a worker
  # that ignores its guidance would (01a206f8-24d0): the step answers that
  # the attempt is submitted already with that result, and aicrewd holds
  # one result.
  member_scenario worker '{"submit_anyway":true}'
  member resume worker
  member nudge worker "case P5: a submit after the launcher's"
  waitfor "the worker's submit after the launcher's" 300 noted worker "Submitted anyway #"
  hold worker "case P5: the second submit's checks"
  check_case P5 anyway
  member_scenario worker '{}'
  member resume worker
  member resume coordinator
  waitfor "the coordinator's review" 300 at 'running/accepted 1'
  hold coordinator "case P5: the operator's merge"
  scenario "{$SCENARIO_REPOS,\"ci\":{\"state\":\"pending\"}}"
  merge
  waitfor "sim-ci's pending status on the merge commit of #$PULL" 120 pilot_ci_is "$MERGE" pending
  member resume coordinator
  waitfor "the coordinator's launcher's delivery check of the pending merge" 300 \
    checked coordinator pending "https://sim-gitea:3000/operator/pilot/pulls/$PULL"
  hold coordinator "case P5: the pending delivery's checks"
  check_case P5 pending
  # The merge commit's CI completes. Nothing wakes the coordinator for it:
  # its launcher reads again on the check's schedule, at most two minutes
  # after the pending read, and the paused member's reads wait for the
  # resume.
  scenario "{$SCENARIO_REPOS}"
  waitfor "sim-ci's success on the merge commit of #$PULL" 120 pilot_ci_is "$MERGE" success
  member resume coordinator
  delivered
  snapshot done P5
}

# M1: messages between the members' hub names, and the home's local aimem
# service under them (docs/E2E-PILOT-SIM.md, "The message case"; aicrew
# tasks R5b, criterion 6, and R6). The members are different hub users, so
# one may write first to another only by a right, which aicrewd gives by the
# team's table (CREW-CONTRACT.md, "Who may write to whom"). The coordinator
# sends a message from its turn by the default direction, the worker's next
# turn has it at SessionStart and replies, and the reply is in the
# coordinator's next turn. The worker's own message is refused until the
# operator turns its direction on; after off a new one is refused again,
# and one more in the conversation the worker opened, while a reply in the
# coordinator's is sent. The fault kills the
# worker's service: its launcher starts it again, and a second message goes
# the same way.
# mail_refused FROM KEY NAME: the hub refused FROM's message KEY with its
# answer for a name the sender has no right to write to.
mail_refused() { mail_of "$1" && python3 "$SIM/mailcheck.py" refused "$CYC/mail-$1.jsonl" "$2" "$3"; }
# service_pid ROLE: the service the member's launcher said last that it
# started and that answers.
service_pid() {
  dc logs --no-color "sim-$1" 2>&1 | sed -n "s/.*msg=\"the home's aimem service answers\".* pid=\([0-9][0-9]*\).*/\1/p" | tail -n 1
}
new_service() { local pid; pid=$(service_pid "$1") && [ -n "$pid" ] && [ "$pid" != "$2" ]; }
service_answers() {
  mcheck "$1" > "$CYC/check-$1.json" && python3 -c 'import json,sys; sys.exit(json.load(open(sys.argv[1]))["hub_name"]["service"]["state"] != "answering")' "$CYC/check-$1.json"
}
kill_service() { dc exec -T -u member "sim-$1" sh -c 'kill -9 "$1"' sh "$2"; }
case_m1() {
  local pid at way lead
  case_start M1
  waitfor "check's answering service in sim-worker" 60 service_answers worker
  lead=$(hubname coordinator) || fail "case M1: the coordinator's hub name"
  way="member:$WORKER_ID (worker) -> coordinator"
  waitfor "the default direction on the hub" 120 directions mail-default.txt \
    "coordinator -> all: on (default), applied: 2 rights on the hub"
  round_trip coordinator worker m1-first "The first message of case M1."
  send_turn worker "hub:$lead" m1-no-right "The worker's message before its direction is on."
  waitfor "the hub's refusal of the worker's message" 120 mail_refused worker m1-no-right "$lead"
  directions mail-on.txt "$way: on, applied: 1 right on the hub" mail-on -set "MEMBER=worker" ||
    fail "case M1: aicrew team mail on did not say that the hub took the right ($CYC/mail-on.txt)"
  round_trip worker coordinator m1-worker "The worker's own message of case M1."
  directions mail-off.txt "$way: off" mail-off -set "MEMBER=worker" ||
    fail "case M1: aicrew team mail off did not say that the direction is off ($CYC/mail-off.txt)"
  asserted mail-applied
  send_turn worker "hub:$lead" m1-off "The worker's message after its direction went off."
  waitfor "the hub's refusal of the worker's message after off" 120 mail_refused worker m1-off "$lead"
  at=$(python3 "$SIM/mailcheck.py" address "$CYC/mail-worker.jsonl" m1-worker) || fail "case M1: m1-worker has no address"
  at=$(python3 "$SIM/mailcheck.py" address "$CYC/mail-coordinator.jsonl" "reply-$at") || fail "case M1: the coordinator's reply to m1-worker has no address"
  send_turn worker "$at" m1-own "The worker's message in the conversation it opened."
  waitfor "the hub's refusal of the worker's message in its own conversation" 120 mail_refused worker m1-own "$lead"
  at=$(python3 "$SIM/mailcheck.py" address "$CYC/mail-coordinator.jsonl" m1-first) || fail "case M1: m1-first has no address"
  send_turn worker "$at" m1-open "The worker's reply in the coordinator's conversation."
  waitfor "the worker's reply in the coordinator's conversation" 120 mail_sent worker m1-open
  hold worker "case M1: its scenario's end"
  member_scenario worker '{}'
  member resume worker
  pid=$(service_pid worker)
  [ -n "$pid" ] || fail "case M1: sim-worker's launcher logged no service of its own"
  fault M1 kill_service worker "$pid"
  reach M1 restart 60 "a new local aimem service in sim-worker" new_service worker "$pid"
  waitfor "check's answering service in sim-worker after the restart" 60 service_answers worker
  round_trip coordinator worker m1-second "The second message of case M1."
  hold coordinator "case M1: its scenario's end"
  member_scenario coordinator '{}'
  member resume coordinator
  ev observation task= what="the coordinator's message reached the worker's turn and its reply the coordinator's by the default direction, with no right given by hand, before and after the worker's local aimem service was killed; the worker's own message passed only while the operator had its direction on, and its reply in the coordinator's conversation passed after"
}

# R1: the operator removes the independent member (BRING-UP.md, "Removing a
# member"; aicrew task R7). The coordinator and the member exchange a message
# before; after the removal the hub shows the name disabled, and refuses the
# coordinator's next message to it, a new one and one in the conversation the
# coordinator opened. The removal's printed command, run as it stands,
# disables the name again. Then the operator brings the member back
# (restored_indep, below), and it is in the team for the rest of the run.
# name_shown NAME STATE: the document's line for the hub's administrator
# prints the state of the name.
name_shown() {
  doc hub /home/aimem hub-name-show -set "NAME=$1" -set HUB_URL=https://sim-aimem:8440 \
    -set ADMIN_TOKEN_FILE=/home/aimem/admin.token > "$CYC/name.txt" && grep -qx " *state: *$2" "$CYC/name.txt"
}
# indep_session FILE: the ID of the independent member's active session, ""
# for none.
indep_session() {
  op aicrew team state --team "$TEAM_ID" > "$1" && python3 -c 'import json,sys
d = json.load(open(sys.argv[1]))
print([(m.get("session") or {}).get("id", "") for m in d["members"] if m["agent_id"] == sys.argv[2]][0])' "$1" "$INDEP_ID"
}
other_session() { local now; now=$(indep_session "$CYC/state-again.json") && [ -n "$now" ] && [ "$now" != "$1" ]; }
# end_session_indep: the operator ends the independent member's session
# (BRING-UP.md, "A member that stays out"), here one its launcher holds; the
# launcher's service is restarted, and the member enters anew.
end_session_indep() {
  local held
  held=$(indep_session "$CYC/state-held.json") && [ -n "$held" ] || fail "case R1: the independent member has no session"
  doc op $OPS_HOME member-end-session -set MEMBER=independent > "$CYC/end.json" 2> "$CYC/end.txt" ||
    fail "case R1: aicrew member end-session ($CYC/end.txt)"
  python3 -c 'import json,sys
d = json.load(open(sys.argv[1]))
sys.exit(d["ended"] is not True or d["session_id"] != sys.argv[2])' "$CYC/end.json" "$held" ||
    fail "case R1: the command did not end the member's session $held ($CYC/end.json)"
  dc restart sim-indep >/dev/null
  waitfor "the independent member's next session" 180 other_session "$held"
  asserted session-ended
}
remove_indep() {
  doc op $OPS_HOME member-remove -set MEMBER=independent > "$CYC/remove.json" 2> "$CYC/remove.txt"
}
# right_withdrawn NAME: the directions count one right, and the hub has taken
# the withdrawal of every right to NAME. The count alone is there at once:
# until aicrewd's call it stands beside "the hub may still let", and the hub
# then answers a message with another refusal. aicrewd looks for such a call at
# least once a minute after the first minute of its start, which own_direction
# has waited out, so 120 s hold.
right_withdrawn() {
  directions mail-after.txt "coordinator -> all: on (default), applied: 1 right on the hub" &&
    ! grep -qE "^the hub may still let .* write to ${1//./\\.}([:;]|\$)" "$CYC/mail-after.txt"
}
# stop_service_indep, start_service_indep: `aicrew-agent service stop` and
# `start` on the member's host, which has no service manager here (member.sh).
stop_service_indep() {
  dc exec -T -u member sim-indep sh -c 'touch "$HOME/service.stopped"
    for p in /proc/[0-9]*; do
      set -- $(tr "\0" " " < "$p/cmdline" 2>/dev/null)
      [ "${1##*/} ${2:-}" != "aicrew-agent serve" ] || kill -TERM "${p#/proc/}"
    done' || fail "case R1: the stop of sim-indep's service"
  waitfor "the end of sim-indep's serve" 120 service_ended
}
service_ended() { [ "$(serve_runs sim-indep)" = no ]; }
start_service_indep() {
  dc exec -T -u member sim-indep sh -c 'rm "$HOME/service.stopped"' && dc restart sim-indep >/dev/null ||
    fail "case R1: the start of sim-indep's service"
}
# indep_contact FILE EXIT STATUS OUTCOME [CODE]: the member's check, into
# CYC/FILE, exits with EXIT and says STATUS, and its last contact with
# aicrewd is OUTCOME with CODE; that contact's time on stdout. A member that
# is out is told since when, and a refused one is not told to start.
indep_contact() {
  local rc=0
  mcheck indep > "$CYC/$1" || rc=$?
  [ "$rc" = "$2" ] || return 1
  python3 -c 'import json,sys
d = json.load(open(sys.argv[1]))
e = d["entry"]
if [d["status"], e["status"], e["outcome"], e.get("code", "")] != [sys.argv[2], sys.argv[2], sys.argv[3], sys.argv[4]]:
    sys.exit("the last contact is not the expected one: %s %r" % (d["status"], e))
if d["status"] == "not_in_session" and ", no entry recorded since; " not in e["line"]:
    sys.exit("the line does not say since when: %r" % e)
if d["status"] == "entry_refused" and d["service"].get("to_do"):
    sys.exit("a refused member is told to start: %r" % d["service"])
print(e["at"])' "$CYC/$1" "$3" "$4" "${5:-}"
}
# rejoin_removed: join's rerun on the removed member's home says the refusal
# in place of ready, and exits 1; it names no command that starts the member.
rejoin_removed() {
  local line rc=0
  line=$(docline join-rerun -set "HOME=$(mhome indep)") || fail "docs/BRING-UP.md: no line for step join-rerun"
  dc exec -T -u member -e AICREW_NO_SERVICE=1 sim-indep sh -c "$line" > "$CYC/rejoin.txt" 2>&1 || rc=$?
  [ "$rc" = 1 ] && grep -qx 'status: entry_refused.*' "$CYC/rejoin.txt" &&
    grep -q '^entry: aicrewd refused the entry at .*: role_forbidden; ' "$CYC/rejoin.txt" &&
    ! grep -qE 'aicrew-agent (service (install|start|restart)|serve|run) --' "$CYC/rejoin.txt"
}
# refused_since TIME: the launcher itself was refused, after TIME.
refused_since() {
  local at
  at=$(indep_contact check-started.json 1 entry_refused refused role_forbidden) && [ "$at" != "$1" ]
}
# asks_again SINCE: since SINCE the refused launcher has asked three times and
# waits for the fourth, in one process and with the model probe of its start
# alone (BRING-UP.md, "A service whose member is not let in keeps running").
asks_again() {
  local log="$CYC/serve-refused.log"
  dc logs --no-color --no-log-prefix --since "$1" sim-indep > "$log" 2>&1 &&
    [ "$(grep -F 'the launcher asks again' "$log" | sed -n 's/.* wait=\([0-9a-z]*\)$/\1/p' | head -n 3 | tr '\n' ' ')" = "10s 20s 40s " ]
}
one_probe() {
  [ "$(grep -c 'msg="the turn model ' "$CYC/serve-refused.log")" = 1 ] &&
    ! grep -q 'member.sh: serve exited' "$CYC/serve-refused.log"
}
# The way back (BRING-UP.md, "Bringing a removed member back").
# What the return must keep, made while the member is in
# the team: its own direction to the coordinator, applied, and, once its
# service has stopped, a note it has not read.
OWN_WAY= OWN_NOTE="case R1: a note from before the removal"
# L2 ends with a start of aicrewd, which gives the hub no right in its first
# minute: the command then answers `applying`, and the right follows within
# 120 s of that start.
own_direction() {
  OWN_WAY="member:$INDEP_ID (independent) -> coordinator"
  doc op /home/sessiond mail-on -set MEMBER=independent > "$CYC/mail-on.txt" ||
    fail "case R1: aicrew team mail on for the independent member ($CYC/mail-on.txt)"
  waitfor "the independent member's own direction, applied ($CYC/mail-own.txt)" 120 \
    directions mail-own.txt "$OWN_WAY: on, applied: 1 right on the hub"
}
# state_indep FILE PY: aicrew team state; PY holds over the independent
# member `m`, found by its agent ID, since another agent can have its label.
state_indep() {
  op aicrew team state --team "$TEAM_ID" > "$CYC/$1" && python3 -c 'import json,sys
m = [x for x in json.load(open(sys.argv[1]))["members"] if x["agent_id"] == sys.argv[2]]
sys.exit(0 if len(m) == 1 and eval(sys.argv[3], {"m": m[0]}) else 1)' "$CYC/$1" "$INDEP_ID" "$2"
}
# same_label_joins: another agent, of another aimem user, joins under the
# removed member's label, in a directory of its own on the same host. It has
# no service. The hub refuses it the member's name. Its agent ID is OTHER_ID.
OTHER_HOME=/home/member/aicrew/agents/other OTHER_ID=
same_label_joins() {
  local uid d=/home/aimem/members/other in=/home/member/other
  hub mkdir -p "$d"
  uid=$(doc hub "$d" user-add -per other | json_field id) || fail "case R1: aimem access user-add for the other agent"
  doc hub "$d" member-token -per other >/dev/null || fail "case R1: the other agent's aimem token"
  dc exec -T -u member sim-indep mkdir -p "$in"
  hub cat "$d/member.token" | into sim-indep member "$in/member.token"
  hub cat /sim/tls/ca.pem | into sim-indep member "$in/hub-ca.pem"
  hub rm -rf "$d"
  invite_independent "$uid" other > "$CYC/invite-other.json" || fail "case R1: the other agent's invitation"
  op cat $OPS_HOME/invite-other/invite.code | into sim-indep member "$in/invite.code"
  op rm -rf $OPS_HOME/invite-other
  dc exec -T -u member -e AICREW_NO_SERVICE=1 sim-indep sh -c '. /sim/tls/pins.env && cd "$1" && aicrew-agent join --json \
    --home "$2" --label independent --url https://sim-px-crew:9443 --tls-trust-mode spki_sha256 \
    --tls-trust-value "$PIN_SIM_AICREWD" --aimem-hub main --client claude --wake turns --code-file invite.code \
    --aimem-command /usr/local/bin/aimem --aimem-url https://sim-px-aimem:8440 --aimem-token-file member.token \
    --aimem-ca-file hub-ca.pem' sh "$in" "$OTHER_HOME" > "$CYC/join-other.json" 2> "$CYC/join-other.txt" || true
  dc exec -T -u member sim-indep rm -rf "$in"
  python3 -c 'import json,sys
n = json.load(open(sys.argv[1]))["hub_name"]
sys.exit(n.get("name", "") != "" or n.get("code") != "name_taken")' "$CYC/join-other.json" ||
    fail "case R1: the hub did not refuse the other agent the removed member's name ($CYC/join-other.json)"
  OTHER_ID=$(dc exec -T -u member sim-indep cat "$OTHER_HOME/agent.json" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["aicrew"]["agent_id"])') && [ -n "$OTHER_ID" ] &&
    [ "$OTHER_ID" != "$INDEP_ID" ] || fail "case R1: the other agent's ID"
}
# invite_independent USER_ID NAME: an invitation under the label independent
# for that aimem user, its code in the operator's invite-NAME/invite.code.
invite_independent() {
  op mkdir -p "$OPS_HOME/invite-$2" &&
    op aicrew invitation issue --team "$TEAM_ID" --role independent --hub "$HUB_ID" --label independent \
      --expect-user "$1" --output "$OPS_HOME/invite-$2/invite.code"
}
# homes_of_indep: the directories on the member's host whose agent is the
# independent member.
homes_of_indep() {
  dc exec -T -u member sim-indep sh -c 'grep -rl --include=agent.json -- "$1" "$HOME" 2>/dev/null | sort' sh "$INDEP_ID"
}
restore_indep() {
  doc op $OPS_HOME member-restore -set "MEMBER=$1" > "$CYC/$2.json" 2> "$CYC/$2.txt"
}
# restored_indep NAME: the operator restores the member, whose own home then
# enters with nothing done on its host: its service runs, refused.
restored_indep() {
  local name=$1 since uid open
  same_label_joins
  ! restore_indep independent restore-label && grep -qF "$INDEP_ID" "$CYC/restore-label.txt" && grep -qF "$OTHER_ID" "$CYC/restore-label.txt" ||
    fail "case R1: a restore by the label of two agents was not refused with both IDs ($CYC/restore-label.txt)"
  # An invitation of the removed member that nobody redeemed.
  uid=$(python3 -c 'import json,sys
print(next(i["expected_user_id"] for i in json.load(open(sys.argv[1])) if i["label"] == "independent"))' "$OUT/invitation-list.json") &&
    open=$(invite_independent "$uid" open | json_field id) || fail "case R1: an invitation of the removed member"
  op rm -rf $OPS_HOME/invite-open
  name_shown "$name" disabled || fail "case R1: the hub does not show $name disabled before the restore ($CYC/name.txt)"
  since=$SECONDS
  restore_indep "$INDEP_ID" restore || fail "case R1: aicrew member restore ($CYC/restore.txt)"
  grep -qF "aicrew: agent $INDEP_ID (independent) is a member again, as independent" "$CYC/restore.txt" &&
    grep -qF "  agent $OTHER_ID has the label independent too" "$CYC/restore.txt" ||
    fail "case R1: what the restore says ($CYC/restore.txt)"
  # The launcher waits at most 5 minutes between two tries.
  waitfor "the restored member in session, from its own home" 420 state_indep state-restored.json \
    'm["state"] in ("working", "waiting") and not m.get("open_attempt")'
  since=$((SECONDS - since))
  waitfor "the hub showing $name active again" 60 name_shown "$name" active
  mcheck indep > "$CYC/check-restored.json" || fail "case R1: check of the restored member ($CYC/check-restored.json)"
  asserted member-restored
  doc op $OPS_HOME invitation-revoke -set "ID=$open" > "$CYC/revoke.json" || fail "case R1: aicrew invitation revoke"
  # The other agent goes, and its directory with it.
  op aicrew member remove --team "$TEAM_ID" --agent "$OTHER_ID" > "$CYC/remove-other.json" 2> "$CYC/remove-other.txt" ||
    fail "case R1: the removal of the other agent ($CYC/remove-other.txt)"
  dc exec -T -u member sim-indep rm -rf "$OTHER_HOME"
  name_shown "$name" active || fail "case R1: the other agent's removal changed $name ($CYC/name.txt)"
  waitfor "the note from before the removal, acknowledged" 180 state_indep state-note.json 'm["unacknowledged"] == 0'
  waitfor "the default direction's rights to both members again" 180 directions mail-back.txt \
    "coordinator -> all: on (default), applied: 2 rights on the hub"
  grep -qxF "$OWN_WAY: on, applied: 1 right on the hub" "$CYC/mail-back.txt" ||
    fail "case R1: the member's own direction does not apply again ($CYC/mail-back.txt)"
  round_trip coordinator indep r1-back "The coordinator's message after the return."
  round_trip indep coordinator r1-own "The returned member's own message."
  restore_indep "$INDEP_ID" restore-again && grep -q '"already_member": true' "$CYC/restore-again.json" ||
    fail "case R1: the restore again ($CYC/restore-again.json)"
  homes_of_indep > "$CYC/homes.txt"
  [ "$(cat "$CYC/homes.txt")" = "$(mhome indep)/agent.json" ] || fail "case R1: the member's homes ($CYC/homes.txt)"
  hold indep "case R1: its scenario's end"
  member_scenario indep '{}'
  member resume indep
  ev observation task= what="the removed member was in session again from its own home ${since} s after aicrew member restore, with nothing done on its host; its hub name $name was active again, the default direction and its own were applied as before the removal, the note from before the removal was acknowledged, it had no open attempt, and one directory of its host is its home; an agent that had joined under its label before the restore was refused the name (name_taken) at its join"
}
case_r1() {
  local name at again left refused since
  case_start R1
  end_session_indep
  name=$(hubname indep) || fail "case R1: the member's hub name"
  waitfor "the rights to both members" 120 directions mail-before.txt \
    "coordinator -> all: on (default), applied: 2 rights on the hub"
  name_shown "$name" active || fail "case R1: the hub does not show $name active ($CYC/name.txt)"
  round_trip coordinator indep r1-before "The coordinator's message before the removal."
  at=$(python3 "$SIM/mailcheck.py" address "$CYC/mail-coordinator.jsonl" r1-before) || fail "case R1: r1-before has no address"
  at=$(python3 "$SIM/mailcheck.py" address "$CYC/mail-indep.jsonl" "reply-$at") || fail "case R1: the member's reply to r1-before has no address"
  own_direction
  # The documented order: the member's service stops, then the removal.
  stop_service_indep
  member nudge indep "$OWN_NOTE"
  state_indep state-note-before.json 'm["unacknowledged"] > 0' || fail "case R1: the note is not waiting ($CYC/state-note-before.json)"
  left=$(indep_contact check-stopped.json 0 not_in_session left) ||
    fail "case R1: check after the service's stop ($CYC/check-stopped.json)"
  fault R1 remove_indep
  reach R1 disabled 60 "the hub showing $name disabled" name_shown "$name" disabled
  grep -qxF "  the hub answered that the name $name is disabled" "$CYC/remove.txt" ||
    fail "case R1: the removal does not say that the hub disabled $name ($CYC/remove.txt)"
  op aicrew team state --team "$TEAM_ID" > "$CYC/state.json"
  python3 -c 'import json,sys
d, a = json.load(open(sys.argv[1])), sys.argv[2]
sys.exit(a in [m["agent_id"] for m in d["members"]] or a not in [m["agent_id"] for m in d["removed"]])' "$CYC/state.json" "$INDEP_ID" ||
    fail "case R1: the team's state still lists the removed member ($CYC/state.json)"
  asserted member-removed
  # check asks aicrewd nothing, so it says since when the member is out, and
  # not that it can enter; join's rerun asks, and so does the service's start.
  [ "$(indep_contact check-removed.json 0 not_in_session left)" = "$left" ] ||
    fail "case R1: check of the removed member ($CYC/check-removed.json, before the removal $CYC/check-stopped.json)"
  rejoin_removed || fail "case R1: join's rerun of the removed member does not say role_forbidden with exit 1 ($CYC/rejoin.txt)"
  refused=$(indep_contact check-refused.json 1 entry_refused refused role_forbidden) ||
    fail "case R1: check after join's rerun ($CYC/check-refused.json)"
  since=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  start_service_indep
  waitfor "the refusal of the removed member's own start in its check" 180 refused_since "$refused"
  waitfor "the refused launcher's waits of 10, 20 and 40 seconds ($CYC/serve-refused.log)" 180 asks_again "$since"
  one_probe || fail "case R1: the refused launcher ended or probed the model again ($CYC/serve-refused.log)"
  waitfor "aicrew team mail show without its line 'the hub may still let ... write to $name' ($CYC/mail-after.txt)" 120 \
    right_withdrawn "$name"
  send_turn coordinator "hub:$name" r1-after "The coordinator's message after the removal."
  waitfor "the hub's refusal of a message to $name" 120 mail_refused coordinator r1-after "$name"
  send_turn coordinator "$at" r1-open "The coordinator's reply in its open conversation."
  waitfor "the hub's refusal of a message to $name in the open conversation" 120 mail_refused coordinator r1-open "$name"
  again=$(sed -n 's/^    \(aicrew member remove .*\)$/\1/p' "$CYC/remove.txt")
  [ -n "$again" ] || fail "case R1: the removal printed no command for a repeat ($CYC/remove.txt)"
  op sh -c "$again" > "$CYC/again.json" 2> "$CYC/again.txt" || fail "case R1: the printed command failed: $again ($CYC/again.txt)"
  grep -q '"already_removed": true' "$CYC/again.json" || fail "case R1: the repeat removed something ($CYC/again.json)"
  name_shown "$name" disabled || fail "case R1: the hub does not show $name disabled after the repeat ($CYC/name.txt)"
  restored_indep "$name"
  hold coordinator "case R1: its scenario's end"
  member_scenario coordinator '{}'
  member resume coordinator
  ev observation task= what="the removed member's hub name $name was disabled on the hub, the coordinator's messages to it were refused, a new one and one in its open conversation, and the printed command of the removal disabled it again"
}

# L1: the answers to a member's entry are lost for longer than the challenge
# lives, twice: with aicrewd reachable (part a), and with aicrewd gone after
# the first of them (part b). aicrewd then holds a session nobody has. The
# member is back by itself, in another session (CREW-CONTRACT.md, "A session
# is confirmed by its token"), and the time it took is recorded.
LOST_FOR=330 # seconds from the first lost answer; the challenge lives 300
lost_entry() { team_state lost 'm["independent"]["state"] == "unconfirmed" and m["independent"]["session"]["unconfirmed"] is True'; }
back_in_session() {
  local now
  team_state back 'm["independent"]["state"] in ("working", "waiting")' &&
    now=$(indep_session "$CYC/state-again.json") && [ -n "$now" ] && [ "$now" != "$1" ]
}
# lose_entry PART: sim-indep starts anew and the answers to its entry are
# lost; LOST is the session they leave, LOST_AT when it showed.
LOST= LOST_AT=
lose_entry() {
  local ip
  ip=$(member_ip indep) || fail "case L1: sim-indep's address"
  arm crew L1 drop_reply POST '^/v1/crew/token$' -persist -from "$ip"
  dc restart -t 30 sim-indep >/dev/null
  [ "$(member_ip indep)" = "$ip" ] || fail "case L1: sim-indep has another address"
  reach L1 unconfirmed 180 "part $1: a session of the member that nobody confirmed" lost_entry
  fired || fail "case L1: part $1: no answer was dropped"
  LOST=$(indep_session "$CYC/state-lost-$1.json") && [ -n "$LOST" ] || fail "case L1: part $1: the lost session"
  LOST_AT=$SECONDS
}
# regained PART: from here the link is whole; the member is back by itself.
regained() {
  local since=$SECONDS
  waitfor "part $1: the member in another session, by itself" 180 back_in_session "$LOST"
  ev observation task= what="part $1: the answers to the member's entry were lost for $((since - LOST_AT)) s, and the member was in session again $((SECONDS - since)) s after the link was whole, with nobody acting"
}
case_l1() {
  case_start L1 1500
  lose_entry a
  while [ $((SECONDS - LOST_AT)) -lt "$LOST_FOR" ]; do sleep 2; done
  lost_entry || fail "case L1: part a: the member is not shown as unconfirmed at the end of the outage"
  disarm
  regained a
  lose_entry b
  dc stop sim-aicrewd >/dev/null
  while [ $((SECONDS - LOST_AT)) -lt "$LOST_FOR" ]; do sleep 2; done
  disarm
  dc start sim-aicrewd >/dev/null
  waitfor "aicrewd healthy" 120 healthy sim-aicrewd
  regained b
}

# L2: the member's host is lost with the record of its session: its launcher
# is killed, and starts again in a home without the record. aicrewd holds the
# session for as long as its token lives, so the launcher is refused, and
# asks again. The case does not wait 8 hours: it moves the end of that
# session's tokens into the past, in the store of the stopped aicrewd. The
# member is then back by itself (CREW-CONTRACT.md, "A session that no
# launcher renewed").
lose_record() { dc exec -T -u member sim-indep rm "$(mhome indep)/state/aicrew-session.json"; }
at_work() { team_state held 'm["independent"]["state"] in ("working", "waiting")'; }
# end_tokens SESSION: the end of each of its tokens is a second ago. aicrewd's
# container is stopped and has no sqlite3, so its store is changed in a copy
# and put back, with a log file that the change made stale left empty.
end_tokens() {
  local id lib=$OPS_HOME/aicrew/lib d=$CYC/moved
  id=$(dc ps -aq sim-aicrewd) || return 1
  [ -n "$id" ] || return 1
  rm -rf "$d" && mkdir -p "$d" || return 1
  docker cp "$id:$lib" - | tar -C "$d" -xpf - || return 1
  python3 "$SIM/cases.py" end_tokens "$d/lib" "$1" || return 1
  tar -C "$d/lib" --numeric-owner --owner=2002 --group=2002 -cf - . | docker cp - "$id:$lib"
}
succeeded_by_itself() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" replaced_session "$CYC/peek" "$INDEP_ID" "$1"; }
case_l2() {
  local held now since
  case_start L2
  waitfor "the independent member at work" 180 at_work
  held=$(indep_session "$CYC/state-before.json") || fail "case L2: the member's session"
  [ -n "$held" ] || fail "case L2: the independent member has no session"
  fault L2 lose_record
  dc kill sim-indep >/dev/null
  dc start sim-indep >/dev/null
  reach L2 refused 180 "the refusal session_active in the check of the member whose home lost the record" \
    indep_contact check-refused.json 1 entry_refused refused session_active
  now=$(indep_session "$CYC/state-refused.json") || fail "case L2: the member's session after the refusal"
  [ "$now" = "$held" ] || fail "case L2: the refused member's session is $now, not $held"
  dc stop sim-aicrewd >/dev/null
  end_tokens "$held" || fail "case L2: the end of the tokens of session $held could not be moved ($CYC/moved)"
  dc start sim-aicrewd >/dev/null
  waitfor "aicrewd healthy" 120 healthy sim-aicrewd
  since=$SECONDS
  # The launcher waits at most 5 minutes between two tries.
  waitfor "the member in another session, by itself" 420 back_in_session "$held"
  succeeded_by_itself "$held" > "$CYC/sessions.txt" || fail "case L2: the store's sessions of the member ($CYC/sessions.txt)"
  ev observation task= what="the member whose home lost the record of its session was refused session_active while the session's token lived, and was in session again $((SECONDS - since)) s after aicrewd started with the token's end past, with no operator command"
}

. "$SIM/faults.sh"

for c in ${CHOSEN:-$CASES}; do
  [ -z "$LIST" ] || [ "$c" != F7 ] ||
    step "case F7 scans what the setup, the smoke check, the fixtures and these cases left: ${CHOSEN%% F7*}; the full scan for secrets is the whole run's"
  "case_${c,,}"
done
[ -z "$SKIP" ] || fail "AICREW_SIM_SKIP_FAULT=$SKIP: the case passed without its fault"
scenario "{$SCENARIO_REPOS}"
ev scenario_end name="$SCENARIO" result=PASS
SCENARIO=

hub_names

if [ -n "$LIST" ]; then
  collect
  step "pilot-sim: green: the chosen cases alone, not the whole run: $CHOSEN; the three members checked, listed and serving, and the stubs' fixtures (reports in $OUT)"
  exit 0
fi
docsteps_verify pilot-sim
collect
step "pilot-sim: green: the three members checked, listed and serving; the stubs' fixtures confirmed, refused and released; two cycles from a filed task to DONE with the delivery record; the pilot cases P1 to P5, the operator's own command line E2, the escalation case E1, the operator cases O1 and O2, the unacknowledged case U1, the message case M1, the fault cases F1 to F8, the lost-entry case L1, the lost-host case L2 and the removal case R1, expected-to-fail parts in $XFAIL (reports in $OUT)"
