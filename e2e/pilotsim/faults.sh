# shellcheck shell=bash
# The fault cases F1 to F8 (docs/DESIGN-PILOT-SIMULATION.md,
# section 6.1; docs/E2E-PILOT-SIM.md, "The fault cases"), sourced by
# cases.sh, whose helpers they use. They adapt the b4 harness's cases
# (e2e/realaimem) to the compose stack: a fault is a rule armed on one of
# the fault proxies (sim-px-aimem, sim-px-crew, sim-px-peer, sim-px-hub, sim-px-forge) or a container
# killed and started, and each case's part is a skip-the-fault case of its
# own, AICREW_SIM_SKIP_FAULT=PART.

# arm PROXY CASE ACTION METHOD PATH [FLAG...]: arms a rule on sim-px-PROXY;
# RULE is its id, or empty when the run leaves CASE's fault out.
RULE= RULE_PX=
arm() {
  local p=$1 c=$2
  shift 2
  RULE= RULE_PX=$p
  if [ "$SKIP" = "$c" ]; then
    step "case $c: its fault is left out (sim-px-$p: $*)"
    ev fault case="$c" fault="sim-px-$p $*" state=left_out
    return 0
  fi
  RULE=$(px "$p" arm -case "$c" -action "$1" -method "$2" -path "$3" "${@:4}") || fail "case $c: arming sim-px-$p"
  ev fault case="$c" fault="sim-px-$p $*" state=armed
}
disarm() {
  [ -z "$RULE" ] || px "$RULE_PX" disarm "$RULE" >/dev/null || fail "disarming rule $RULE on sim-px-$RULE_PX"
  RULE=
}
fired() { [ -n "$RULE" ] && px "$RULE_PX" fired "$RULE" >/dev/null; }
# px_logged PROXY CASE OUTCOME: sim-px-PROXY logged a request of CASE with OUTCOME.
px_logged() { px "$1" log | python3 "$SIM/cases.py" logged "$2" "$3"; }
reservation_path() { printf '^/v1/projects/[^/]+/tasks/[^/]+/reservation/%s$' "$1"; }

# fact KEY VALUE: one fact of the case for its checks (CYC/facts.json; JSON
# values are kept as JSON).
fact() {
  python3 - "$CYC/facts.json" "$1" "$2" <<'PY'
import json, os, sys
path, key, value = sys.argv[1:]
facts = json.load(open(path)) if os.path.exists(path) else {}
try:
    facts[key] = json.loads(value)
except ValueError:
    facts[key] = value
json.dump(facts, open(path, "w"), indent=1)
PY
}
# fact_of KEY CMD...: the fact KEY is CMD's output. No case observes CMD
# failing or answering nothing, so either stops the run: errexit does not see
# a failure inside $( ) (docs/E2E-PILOT-SIM.md, "Failed commands").
fact_of() {
  local key=$1 v
  shift
  v=$("$@") || fail "case $CYCLE: the fact $key ($*)"
  [ -n "$v" ] || fail "case $CYCLE: the fact $key ($*) is empty"
  fact "$key" "$v"
}
# observe KEY CMD...: the fact KEY is CMD's output and KEY_status its exit,
# for a command whose failure or empty answer is what a fault case
# observes: the record tells a failed command from an empty answer.
observe() {
  local key=$1 v rc=0
  shift
  v=$("$@") || rc=$?
  fact "$key" "$v"
  fact "${key}_status" "$rc"
}
started() { docker inspect -f '{{.State.StartedAt}}' "$(dc ps -q "$1")"; }
healthy() { [ "$(docker inspect -f '{{.State.Health.Status}}' "$(dc ps -q "$1")")" = healthy ]; }
# restart SERVICE: killed outright, started again, and healthy.
. "$SIM/restart.sh"
hold_status() {
  hub aimem reservation recover status --task "$TASK" --hub https://sim-aimem:8440 \
    --admin-token-file /home/aimem/admin.token --hub-ca-file /sim/tls/ca.pem
}

# ---- direct steps and aimem's gates ------------------------------------------------
# The cases F2-grant, F2-settle, F3-launcher, F4 and F5 drive the members' steps
# themselves, as b4's harness does, with both scripted members held so that
# no turn of theirs takes a step on the cases' tasks.

# mstep_run ROLE OP NAME BODY [FLAG...]: `aicrew-agent step OP` in
# sim-ROLE, BODY (JSON, or empty for none) on its standard input; its
# answer in CYC/NAME.json and its exit in CYC/NAME.exit. Two can run at
# once (F4-race): record makes the facts afterwards.
mstep_run() {
  local role=$1 op=$2 name=$3 body=$4 code=0
  shift 4
  if [ -n "$body" ]; then
    printf '%s\n' "$body" | dc exec -T -u member "sim-$role" aicrew-agent step "$op" --home "$(mhome "$role")" --body - "$@" \
      > "$CYC/$name.json" 2> "$CYC/$name.err" || code=$?
  else
    dc exec -T -u member "sim-$role" aicrew-agent step "$op" --home "$(mhome "$role")" "$@" < /dev/null \
      > "$CYC/$name.json" 2> "$CYC/$name.err" || code=$?
  fi
  echo "$code" > "$CYC/$name.exit"
}
# record NAME: the fact NAME, {"exit": N, "answer": the step's answer or null}.
record() {
  local code
  code=$(cat "$CYC/$1.exit") || fail "case $CYCLE: no exit recorded for the step $1"
  fact_of "$1" python3 "$SIM/cases.py" answer "$CYC/$1.json" "$code"
}
# mstep ROLE OP NAME BODY [FLAG...]: mstep_run, then record.
mstep() {
  mstep_run "$@"
  record "$3"
}
# must ROLE OP NAME BODY [FLAG...]: mstep, and the step must succeed (a
# reservation step must commit).
must() {
  mstep "$@"
  python3 "$SIM/cases.py" succeeded "$CYC/facts.json" "$3" ||
    fail "case $CYCLE: sim-$1's $2 ($3) did not succeed: $(cat "$CYC/$3.json" "$CYC/$3.err" 2>/dev/null | head -c 600)"
}
# attempt_id NAME: the attempt the fact NAME's answer names.
attempt_id() { python3 "$SIM/cases.py" attempt_id "$CYC/facts.json" "$1"; }
# attempt_of_task: the ID of TASK's latest attempt, from aicrewd's store.
attempt_of_task() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" attempt_of "$CYC/peek" "$TASK"; }
# settled_as STATE: TASK's latest attempt is STATE with no step pending.
settled_as() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" settled "$CYC/peek" "$TASK" "$1"; }
# channel_up ROLE: sim-ROLE's launcher answers a step.
channel_up() { dc exec -T -u member "sim-$1" aicrew-agent step pending --home "$(mhome "$1")" < /dev/null > /dev/null; }
# step_body offer|claim: the body of an offer to the worker, or of a claim,
# of TASK at its current revision; the process pin is the one the cycles'
# offers carried, from aicrewd's store, and --repository fills the rest.
step_body() {
  hubapi GET "/v1/tasks/$TASK" > "$CYC/task-now.json" || return
  store_copy "$CYC/peek" &&
    python3 "$SIM/cases.py" step_body "$1" "$CYC/peek" "$CYC/task-now.json" "$HUB_ID" "$WORKER_ID"
}
# pinned: aicrewd's store has an offer with the process pin step_body
# copies. A run of chosen cases and a skip run leave the cycles out, so
# there the coordinator's turn first offers a task of its own, which is then closed.
pinned() {
  store_copy "$CYC/peek" && python3 "$SIM/cases.py" pinned "$CYC/peek" && return 0
  local main=$TASK
  hold worker "case $CYCLE: an offer for the process pin"
  new_task "$CYCLE-pin"
  member resume coordinator
  waitfor "the coordinator's triage and offer of task $TASK" 300 at 'offered/* 0'
  hold coordinator "case $CYCLE: an offer for the process pin"
  close_task pin
  TASK=$main
}
# new_task NAME: TASK, a READY task of its own on the board, filed under NAME.
new_task() {
  CYCLE=$1 file_task
  step "case $CYCLE: task $TASK ($1)"
}
# close_task NAME: TASK's open attempts ended as b4 ends them (the
# coordinator withdraws an offer; it stops a running attempt, whose holder
# confirms and releases the task to READY), then the operator cancels the
# task on the board, so that no later turn takes it.
close_task() {
  local id state holder n=0 open
  store_copy "$CYC/peek" || fail "no stable copy of aicrewd's store"
  open=$(python3 "$SIM/cases.py" open_attempts "$CYC/peek" "$TASK" "$WORKER_ID" "$INDEP_ID") ||
    fail "case $CYCLE: the open attempts of task $TASK"
  while read -r id state holder; do
    n=$((n + 1))
    case $state in
    offered) must coordinator withdraw "$1-$n-withdraw" '{}' --attempt "$id" --task "$TASK" ;;
    running)
      must coordinator stop "$1-$n-stop" '{"reason":"case done"}' --attempt "$id"
      must "$holder" confirm-stop "$1-$n-confirm" '{}' --attempt "$id"
      must "$holder" release "$1-$n-release" '{"target":"READY"}' --attempt "$id" --task "$TASK"
      ;;
    esac
  done <<<"$open"
  cancel_task
}
# gate ROLE FILE: a file in sim-ROLE's aimem-timed gate directory
# (e2e/pilotsim/member/aimem-timed); gated ROLE FILE: it is there.
gate() { dc exec -T -u member "sim-$1" sh -c 'mkdir -p /home/member/gate && : > "/home/member/gate/$1"' sh "$2"; }
gated() { dc exec -T -u member "sim-$1" test -e "/home/member/gate/$2"; }
# calls_mark ROLE: the lines of sim-ROLE's aimem timing log so far;
# calls_since ROLE MARK: the commands it logged since, as "CMD OP EXIT".
# A log not there yet holds no calls; a log that cannot be read fails, so a
# mark of zero never lets an earlier step's call satisfy a later check.
calls_mark() {
  dc exec -T -u member "sim-$1" sh -c '
f=/home/member/gate/timing.jsonl
if [ -e "$f" ]; then wc -l < "$f"; else echo 0; fi'
}
calls_since() {
  dc exec -T -u member "sim-$1" sh -c '
f=/home/member/gate/timing.jsonl
if [ -e "$f" ]; then tail -n +"$(($1 + 1))" "$f"; fi' sh "$2" |
    python3 "$SIM/cases.py" calls
}
# replay_claim ROLE KEY: the body aimem-timed captured from sim-ROLE's last
# reservation claim, sent again as the member's own `aimem reservation
# claim` under KEY (a new one when empty) at TASK's current revision: a
# replay of a proof, not a step. The proof stays in the container, and is
# removed there; the answer is {"exit": N, "code": aimem's refusal code}.
# A failed removal or encoding ends the script non-zero, which observe
# records; a failed session lookup or body rewrite makes the claim itself
# fail, so its exit and code differ from what the case expects.
replay_claim() {
  local rev
  rev=$(hubapi GET "/v1/tasks/$TASK" | json_field revision) || return
  dc exec -T -u member "sim-$1" sh -c '
cd "$4" || exit 2
f=/home/member/gate/captured-reservation-claim
sf=$(python3 -c "import json; print(json.load(open(\"state/aicrew-session.json\"))[\"aimem_session_file\"])")
key=$3
[ -n "$key" ] || key=sim-replay-$(date +%s%N)
python3 -c "import json, sys; b = json.load(open(sys.argv[1])); b[\"expected_revision\"] = int(sys.argv[2]); print(json.dumps(b))" \
  "$f" "$2" > "$f.replay"
code=0
AIMEM_STATE_DIR=$4/aimem AIMEM_SOCKET=$4/aimem/aimem.sock AIMEM_TEAM_SESSION=$sf \
  /home/member/.local/bin/aimem reservation claim --task "$1" --key "$key" < "$f.replay" > "$f.out" 2>/dev/null || code=$?
rm -f "$f" "$f.replay" || exit 2
python3 - "$code" "$f.out" <<"PY"
import json, sys
try:
    code = json.load(open(sys.argv[2])).get("code", "")
except (OSError, ValueError, AttributeError):
    code = ""
print(json.dumps({"exit": int(sys.argv[1]), "code": code}))
PY
s=$?
rm -f "$f.out" && exit $s' sh "$TASK" "$rev" "$2" "$(mhome "$1")"
}
# pending_key ROLE: the request key of sim-ROLE's recorded step on TASK.
pending_key() {
  dc exec -T -u member "sim-$1" sh -c 'cat "$1"/state/steps/step-*.json 2>/dev/null' sh "$(mhome "$1")" |
    python3 "$SIM/cases.py" pending_key "$TASK"
}

# ---- F1: lost aimem requests and replies ------------------------------------------

lost() { store_copy "$CYC/peek" && python3 "$SIM/cases.py" lost "$CYC/peek" "$TASK" "$1"; }
# lost_effect OP: what a lost OP request leaves; an undecided update is the
# one the worker recorded with its request key.
lost_effect() {
  lost "$1" || return 1
  [ "$1" != update ] || noted worker "is pending, undecided: request key"
}
# lose_request CASE ROLE OP SECONDS WHAT: sim-px-aimem drops OP's request
# before the hub sees it; the member is paused as soon as it does, so it does
# not begin the step again under the rule, and aicrewd settles the step not
# committed.
lose_request() {
  local c=$1 role=$2 op=$3 limit=$4 what=$5
  arm aimem "$c" drop_request POST "$(reservation_path "$op")" -persist
  member resume "$role"
  if [ -n "$RULE" ]; then
    waitfor "$what reaching sim-px-aimem" "$limit" fired
    member pause "$role" "case $c: the lost $op"
  fi
  reach "$c" request 180 "the lost $op settled not committed" lost_effect "$op"
  waitfor "sim-$role's turn to end" 120 idle "$role"
  disarm
  check_case "$c" request
}
# lose_reply CASE ROLE OP SECONDS WHAT CMD...: sim-px-aimem drops OP's reply
# after the hub committed it; the nudged member begins the step again, and
# its step driver reconciles the lost reply by aimem's receipt. CMD is the
# state the step leads to.
lose_reply() {
  local c=$1 role=$2 op=$3 limit=$4 what=$5
  shift 5
  arm aimem "$c" drop_reply POST "$(reservation_path "$op")" -persist
  member resume "$role"
  member nudge "$role" "case $c: the $op again"
  waitfor "$what" "$limit" "$@"
  hold "$role" "case $c: the lost $op reply's checks"
  disarm
  check_case "$c" reply
}

case_f1() {
  case_start F1
  scenario "{$CASE_SCENARIO}"
  hold worker "case F1: the offer"
  # F1's faults are on the worker's own submit: its stand-in submits
  # before its review, as where gates-green is out of the set. The run's
  # process cannot take gates-green out for one case (01a206f8-24d0).
  member_scenario worker '{"submit_itself":true}'
  hold coordinator "case F1: the lost claim"
  file_task
  lose_request F1-claim-request coordinator claim 300 "the coordinator's claim"
  lose_reply F1-claim-reply coordinator claim 300 "the coordinator's offer again" at 'offered/* 0'
  lose_request F1-transfer-request worker transfer 300 "the worker's accept"
  lose_reply F1-transfer-reply worker transfer 300 "the worker's accept again" at 'running/* *'
  # The worker opens its pull request and waits for its gates first.
  lose_request F1-update-request worker update 900 "the worker's submit"
  lose_reply F1-update-reply worker update 300 "the worker's superseding submit" at 'running/submitted 1'
  PULL=$(python3 "$SIM/cycle.py" pull "$CYC/peek" "$TASK")
  member resume worker
  member resume coordinator
  waitfor "the coordinator's review" 300 at 'running/accepted 1'
  hold coordinator "case F1: the operator's merge"
  merge
  waitfor "sim-ci's status on the merge commit of #$PULL" 120 pilot_ci_is "$MERGE" success
  # The coordinator's launcher confirms the delivery, and the worker
  # finalizes on aicrewd's message of it (task 01a1fa19-19a4): the
  # finalize's faults are the worker's.
  hold worker "case F1: the finalize"
  member resume coordinator
  lose_request F1-finalize-request worker finalize 300 "the worker's finalize"
  arm aimem F1-finalize-reply drop_reply POST "$(reservation_path finalize)" -persist
  member resume worker
  member nudge worker "case F1-finalize-reply: the finalize again"
  delivered
  disarm
  check_case F1-finalize-reply reply
  snapshot done F1
  hold worker "case F1: its scenario back"
  member_scenario worker '{}'
  member resume worker
}

# ---- F2: a lost aicrewd reply ------------------------------------------------------

# grant_back: the hub's admin grants the project to the team again, by the
# document's line, and the operator's `aicrew team setup` reads the hub and
# says that every project is granted.
grant_back() {
  doc hub /home/aimem hub-grant -set "SERVICE=$peer" -set "PROJECT=$PROJECT" -set HUB_URL=https://sim-aimem:8440 \
    -set ADMIN_TOKEN_FILE=/home/aimem/admin.token -add "--hub-ca-file FILE" -set FILE=/sim/tls/ca.pem >/dev/null ||
    fail "case $CYCLE: aimem identity team grant"
  doc op $OPS_HOME team-setup -set "PROJECT=$PROJECT" > "$CYC/grant-back.txt" || fail "case $CYCLE: aicrew team setup"
  python3 "$SIM/bringup.py" granted "$CYC/grant-back.txt" "$TEAM" ||
    fail "case $CYCLE: the project's grant is not back ($CYC/grant-back.txt)"
}
# step_end: what sim-px-crew saw of the question about a lost begin (route
# /v1/crew/steps/end) since F2-grant's fault: {"calls": N, "answer": STATE}.
step_end() { px crew log | python3 "$SIM/cases.py" step_end "$CYC/facts.json" F2-grant grant-recover; }

# F2-grant: sim-px-crew drops the reply to the coordinator's offer, and the
# hub's admin ends the project's grant before the recovery. aicrewd refuses
# the begin's replay for good, so `step recover` asks it what became of the
# step, and settles the one attempt that the lost reply began; it was never
# sent to aimem, so it closes as not committed and the record is gone. The
# grant is then back, which F2's other parts need. The part comes before
# F2's own task is filed: a grant that ends blocks every open attempt.
# F2-begin: sim-px-crew drops the reply to the offer's begin; the step fails
# for the coordinator, whose `step recover` replays the begin under its key
# and reaches the one attempt the lost reply began.
case_f2() {
  local said
  case_start F2
  scenario "{$CASE_SCENARIO}"
  pinned
  hold worker "case F2: the offer"
  hold coordinator "case F2: the ended grant"
  new_task F2-grant
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  arm crew F2-grant drop_reply POST '^/v1/crew/attempts$'
  mstep coordinator offer grant-offer "$BODY" --repository "$REPO_URL" --process
  disarm
  identity team revoke --peer "$peer" --team-id "$TEAM_ID" --project "$PROJECT" > "$CYC/grant-revoke.txt" ||
    fail "case $CYCLE: aimem identity team revoke"
  mstep coordinator recover grant-recover ""
  if [ "$SKIP" != F2-grant ]; then
    waitfor "aicrewd settling the never-sent offer not committed" 60 settled_as closed
  fi
  mstep coordinator recover grant-recover-again ""
  mstep coordinator pending grant-pending ""
  fact_of grant_end step_end
  grant_back
  said=$(json_field grant_end < "$CYC/facts.json") || fail "case $CYCLE: the fact grant_end"
  ev observation task="$TASK" what="the question about the lost begin: $said"
  if [ "$SKIP" = F2-grant ]; then
    python3 "$SIM/cases.py" not_asked "$CYC/facts.json" || fail "case F2-grant: without its fault, aicrewd was asked for the end of a step"
  fi
  check_case F2-grant grant
  close_task grant

  hold coordinator "case F2: the lost begin"
  file_task
  arm crew F2-begin drop_reply POST '^/v1/crew/attempts$'
  member resume coordinator
  waitfor "the coordinator's offer" 300 at 'offered/* 0'
  hold coordinator "case F2: the begin's checks"
  disarm
  check_case F2-begin begin

  # F2-settle: sim-px-crew drops the reply to the settle of the
  # independent member's claim; its `step recover` settles it, once.
  local main=$TASK
  new_task F2-settle
  arm crew F2-settle drop_reply POST '^/v1/crew/attempts/[^/]+/settle$'
  BODY=$(step_body claim) || fail "case $CYCLE: the body of the claim step on task $TASK"
  mstep indep claim settle-claim "$BODY" --repository "$REPO_URL"
  mstep indep recover settle-recover ""
  mstep indep pending settle-pending ""
  disarm
  check_case F2-settle settle
  close_task settle
  TASK=$main
  case_done F2
}

# ---- F3: restarts --------------------------------------------------------------------

# F3-aicrewd: the hub committed the claim, and its answer is held at
# sim-px-aimem while aicrewd is killed and started; the step settles
# against the restarted aicrewd. F3-hub: the hub is killed and started
# between steps; its hold is intact, and the cycle's next steps work.
case_f3() {
  case_start F3
  scenario "{$CASE_SCENARIO}"
  pinned
  hold worker "case F3: the offer"
  hold coordinator "case F3: aicrewd's restart"

  # F3-launcher: aimem committed the independent member's claim, and its
  # launcher is killed (its container, before the settle): aicrewd's
  # reconciler settles the claim alone, within 45 s. The restarted
  # launcher's `step recover` leaves no recorded step.
  local pid
  new_task F3-launcher
  fault F3-launcher gate indep hold-after-reservation-claim
  BODY=$(step_body claim) || fail "case $CYCLE: the body of the claim step on task $TASK"
  mstep_run indep claim launcher-claim "$BODY" --repository "$REPO_URL" &
  pid=$!
  if [ "$SKIP" != F3-launcher ]; then
    waitfor "sim-indep's claim, committed and held before its settle" 300 gated indep paused-after-reservation-claim
    fact_of launcher_before started sim-indep
    step "killing sim-indep, and its launcher with it, before the settle"
    dc kill sim-indep >/dev/null
  fi
  wait "$pid" || true
  record launcher-claim
  waitfor "the claim settled, the attempt running" 45 settled_as running
  if [ "$SKIP" != F3-launcher ]; then
    dc start sim-indep >/dev/null
    fact_of launcher_after started sim-indep
    waitfor "sim-indep's step channel after its restart" 120 channel_up indep
    dc exec -T -u member sim-indep sh -c 'rm -f /home/member/gate/paused-after-*'
  fi
  mstep indep recover launcher-recover ""
  mstep indep pending launcher-pending ""
  check_case F3-launcher launcher
  close_task launcher

  file_task
  fact_of aicrewd_before started sim-aicrewd
  arm aimem F3-aicrewd delay_reply POST "$(reservation_path claim)" -delay 20s
  member resume coordinator
  if [ -n "$RULE" ]; then
    waitfor "the hub's answer to the claim, held at sim-px-aimem" 300 px_logged aimem F3-aicrewd delayed_reply
    restart sim-aicrewd
  fi
  fact_of aicrewd_after started sim-aicrewd
  waitfor "the coordinator's offer" 300 at 'offered/* 0'
  hold coordinator "case F3: the offer's checks"
  disarm
  check_case F3-aicrewd restart

  observe hold_before hold_status
  fact_of hub_before started sim-aimem
  fault F3-hub restart sim-aimem
  fact_of hub_after started sim-aimem
  check_case F3-hub restart
  case_done F3
}

# ---- F4: competing steps --------------------------------------------------------------

# faulted CASE WHAT: the event of CASE's fault, WHAT; false when the run
# leaves it out.
faulted() {
  if [ "$SKIP" = "$1" ]; then
    step "case $1: its fault is left out ($2)"
    ev fault case="$1" fault="$2" state=left_out
    return 1
  fi
  ev fault case="$1" fault="$2" state=armed
}

# F4-second: a claim of a task with an open attempt is refused task_busy at
# its begin. F4-busy: an offer to a busy worker is refused agent_busy at its
# begin. F4-race: of an offer and a claim racing for one task, exactly one
# commits, the other is refused, and one attempt is open. F4-lost: the
# race's check takes a step lost before its commit (not_committed) for no
# conflict refusal; without its fault the loser's answer is made a lost
# step's, and the check must fail on it.
case_f4() {
  case_start F4
  pinned
  hold worker "case F4: competing steps"
  hold coordinator "case F4: competing steps"
  local first offered race other pa pb

  new_task F4-second
  first=$TASK
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  must coordinator offer second-offer "$BODY" --repository "$REPO_URL" --process
  offered=$(attempt_id second-offer)
  faulted F4-second "the independent member claims the offered task" || new_task F4-second-control
  BODY=$(step_body claim) || fail "case $CYCLE: the body of the claim step on task $TASK"
  mstep indep claim second-claim "$BODY" --repository "$REPO_URL"
  TASK=$first
  check_case F4-second second

  new_task F4-busy
  faulted F4-busy "the coordinator offers a second task to the worker, whose offer is open" ||
    must coordinator withdraw busy-free '{}' --attempt "$offered" --task "$first"
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  mstep coordinator offer busy-offer "$BODY" --repository "$REPO_URL" --process
  check_case F4-busy busy
  close_task busy
  TASK=$first
  close_task second

  new_task F4-race
  race=$TASK other=$TASK
  if ! faulted F4-race "an offer and a claim of one task, at once"; then
    new_task F4-race-control
    other=$TASK
  fi
  TASK=$race
  pa=$(step_body offer)
  TASK=$other
  pb=$(step_body claim)
  mstep_run coordinator offer race-offer "$pa" --repository "$REPO_URL" --process &
  pa=$!
  mstep_run indep claim race-claim "$pb" --repository "$REPO_URL" &
  pb=$!
  wait "$pa" "$pb" || true
  record race-offer
  record race-claim
  TASK=$race
  if [ "$SKIP" = F4-lost ]; then
    step "case F4-lost: the race's loser answers as a step lost before its commit"
    ev fault case=F4-lost fault="the loser's answer made a lost step's" state=left_out
    python3 "$SIM/cases.py" lose "$CYC/facts.json"
    check_case F4-lost race
  fi
  check_case F4-race race
  close_task race
  if [ "$other" != "$race" ]; then
    TASK=$other
    close_task race-control
  fi
  member resume worker
  member resume coordinator
}

# ---- O2: an offer to a paused worker ----------------------------------------------------

# as_printed NAME COMMAND: COMMAND, a command line an answer printed, run
# as it stands in sim-coordinator with its home named as a turn's client
# has it; its answer and exit are the fact NAME.
as_printed() {
  local code=0
  dc exec -T -u member sim-coordinator env "AICREW_AGENT_HOME=$(mhome coordinator)" sh -c "$2" < /dev/null \
    > "$CYC/$1.json" 2> "$CYC/$1.err" || code=$?
  echo "$code" > "$CYC/$1.exit"
  record "$1"
}
# O2: the operator pauses the worker; the coordinator's offer to it is
# accepted, its answer says that the worker is paused and names the command
# that withdraws it, and that command, run as printed, releases the task
# and the worker while the pause lasts. After the resume the task is offered
# to the same worker again: that answer names no pause, and the worker
# accepts. Without the pause the first answer says nothing.
case_o2() {
  case_start O2
  pinned
  hold coordinator "case O2: its steps"
  if faulted O2 "the operator pauses the worker before the offer"; then
    hold worker "case O2: an offer to a paused worker"
  else
    member resume worker
  fi
  new_task O2
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  must coordinator offer paused-offer "$BODY" --repository "$REPO_URL" --process
  check_case O2 offer
  local printed
  printed=$(python3 "$SIM/cases.py" printed_withdraw "$CYC/facts.json" paused-offer) ||
    fail "case $CYCLE: the offer's answer names no withdraw command ($CYC/paused-offer.json)"
  as_printed paused-withdraw "$printed"
  check_case O2 withdrawn
  member resume worker
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the second offer step on task $TASK"
  must coordinator offer resumed-offer "$BODY" --repository "$REPO_URL" --process
  waitfor "the resumed worker's accept" 300 at 'running/working *'
  hold worker "case O2: the accept"
  check_case O2 accepted
  close_task o2
  member resume worker
  member resume coordinator
}

# ---- F5: stale steps --------------------------------------------------------------------

# ended_records SINCE: the outcomes that the coordinator's launcher has logged since SINCE for TASK's
# recorded steps that a recovery ended, as JSON; record_ended SINCE: there is one.
ended_records() { dc logs --no-color --no-log-prefix --since "$1" sim-coordinator 2>&1 | python3 "$SIM/cases.py" ended_records "$TASK"; }
record_ended() {
  local ended
  ended=$(ended_records "$1") || return
  [ "$ended" != "[]" ]
}

# edit_status TEXT: the hub's admin edits TASK's next action to TEXT, at its
# current revision; the hub's HTTP status.
edit_status() {
  local body
  hubapi GET "/v1/tasks/$TASK" > "$CYC/task-edit.json" || return
  body=$(python3 "$SIM/cases.py" edit_body "$CYC/task-edit.json" "$1") || return
  hub sh -c 'curl -sS -o /dev/null -w "%{http_code}" --cacert /sim/tls/ca.pem -X PUT \
    -H "Authorization: Bearer $(cat "$HOME/admin.token")" -H "Content-Type: application/json" \
    -H "Idempotency-Key: sim-edit-$2-$(date +%s%N)" -d "$1" "https://sim-aimem:8440/v1/tasks/$2"' \
    sh "$body" "$TASK"
}
# active_proof_control FACT: b4's control for F5-replay and F5-resume: the
# independent member's live proof, its claim held before it is sent,
# replayed under its own step's key, which aimem accepts; the answer is the
# fact FACT, which the case's check must refuse.
active_proof_control() {
  local pid
  new_task "F5-control-$1"
  gate indep capture-reservation-claim
  gate indep hold-reservation-claim
  BODY=$(step_body claim) || fail "case $CYCLE: the body of the claim step on task $TASK"
  mstep_run indep claim "$1-claim" "$BODY" --repository "$REPO_URL" &
  pid=$!
  waitfor "sim-indep's claim, held before it is sent" 300 gated indep paused-reservation-claim
  local key
  key=$(pending_key indep) || fail "case $CYCLE: the request key of sim-indep's recorded claim"
  observe "$1" replay_claim indep "$key"
  dc exec -T -u member sim-indep sh -c 'rm -f /home/member/gate/paused-reservation-claim'
  gate indep go-reservation-claim
  wait "$pid" || true
  record "$1-claim"
}

# F5-stale: the coordinator's claim held before it is sent while the hub's
# admin edits the still unheld task: aimem refuses the claim begun at the
# old revision, aicrewd settles the offer not committed, and the offer begun
# again at the new revision commits. (A held task cannot go stale under its
# holder: aimem refuses a plain edit of it.) F5-replay: a proof replayed
# after its step settled, under a new key, is refused. F5-resume: the
# coordinator's launcher dies under its offer and resumes under a new
# generation: the old generation's proof is refused, the resumed member may
# not continue the offer, and aicrewd settles it not committed within 45 s.
# The launcher's recovery meets the offer before or after that settle, and
# each order is lawful (cases.py, RESUME_ORDERS).
# F5-delay: aicrewd's coordination answer delayed past aimem's 2 s budget:
# aimem refuses the claim as retryable, and the step's retry commits.
case_f5() {
  local since said
  case_start F5
  pinned
  hold worker "case F5: stale steps"
  hold coordinator "case F5: stale steps"
  local pid mark id

  new_task F5-held
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  must coordinator offer held-offer "$BODY" --repository "$REPO_URL" --process
  observe held_edit edit_status "edited while held"
  close_task held

  new_task F5-stale
  fault F5-stale gate coordinator hold-reservation-claim
  mark=$(calls_mark coordinator)
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  mstep_run coordinator offer stale-offer "$BODY" --repository "$REPO_URL" --process &
  pid=$!
  if [ "$SKIP" != F5-stale ]; then
    waitfor "the coordinator's claim, held before it is sent" 300 gated coordinator paused-reservation-claim
    observe stale_edit edit_status "edited mid-step"
    dc exec -T -u member sim-coordinator sh -c 'rm -f /home/member/gate/paused-reservation-claim'
    gate coordinator go-reservation-claim
  fi
  wait "$pid" || true
  record stale-offer
  observe stale_calls calls_since coordinator "$mark"
  check_case F5-stale stale
  waitfor "aicrewd settling the stale offer not committed" 120 settled_as closed
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  must coordinator offer stale-again "$BODY" --repository "$REPO_URL" --process
  take F5-stale-again
  python3 "$SIM/cases.py" held "$D" || fail "case F5: the offer begun again at the new revision does not hold the task"
  close_task stale

  new_task F5-replay
  gate coordinator capture-reservation-claim
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  must coordinator offer replay-offer "$BODY" --repository "$REPO_URL" --process
  id=$(attempt_id replay-offer) || fail "case F5: the attempt of the replayed offer"
  must coordinator withdraw replay-withdraw '{}' --attempt "$id" --task "$TASK"
  if faulted F5-replay "the settled offer's proof, replayed under a new key"; then
    observe replay replay_claim coordinator ""
  else
    dc exec -T -u member sim-coordinator sh -c 'rm -f /home/member/gate/captured-reservation-claim'
    active_proof_control replay
  fi
  check_case F5-replay replay
  close_task replay

  new_task F5-resume
  gate coordinator capture-reservation-claim
  fault F5-resume gate coordinator hold-reservation-claim
  BODY=$(step_body offer) || fail "case $CYCLE: the body of the offer step on task $TASK"
  mstep_run coordinator offer resume-offer "$BODY" --repository "$REPO_URL" --process &
  pid=$!
  if [ "$SKIP" != F5-resume ]; then
    waitfor "the coordinator's claim, held before it is sent" 300 gated coordinator paused-reservation-claim
    fact_of launcher_before started sim-coordinator
    step "killing sim-coordinator, and its launcher with it, under the offer"
    dc kill sim-coordinator >/dev/null
    wait "$pid" || true
    dc start sim-coordinator >/dev/null
    fact_of launcher_after started sim-coordinator
    waitfor "sim-coordinator's step channel after its restart" 120 channel_up coordinator
    dc exec -T -u member sim-coordinator sh -c 'rm -f /home/member/gate/paused-reservation-claim'
    mstep coordinator recover resume-recover ""
    observe resume_replay replay_claim coordinator ""
    waitfor "aicrewd settling the resumed coordinator's never-sent offer not committed" 45 settled_as closed
    mstep coordinator recover resume-recover-again ""
    mstep coordinator pending resume-pending ""
    since=$(json_field launcher_after < "$CYC/facts.json") || fail "case $CYCLE: the fact launcher_after"
    waitfor "the resumed launcher's line that the offer's record ended" 30 record_ended "$since"
    fact_of resume_ended ended_records "$since"
    id=$(attempt_of_task) || fail "case $CYCLE: the attempt of the resumed offer"
    fact_of resume_order python3 "$SIM/cases.py" resume_order "$CYC/facts.json" "$id"
    said=$(json_field resume_order < "$CYC/facts.json") || fail "case $CYCLE: the fact resume_order"
    ev observation task="$TASK" what="the recoveries after the resume, by order: $said"
  else
    wait "$pid" || true
    dc exec -T -u member sim-coordinator sh -c 'rm -f /home/member/gate/captured-reservation-claim'
    active_proof_control resume_replay
  fi
  record resume-offer
  check_case F5-resume resume
  close_task resume

  new_task F5-delay
  arm peer F5-delay delay_reply POST '^/v1/crew/coordination$' -delay 3s
  mark=$(calls_mark indep)
  BODY=$(step_body claim) || fail "case $CYCLE: the body of the claim step on task $TASK"
  must indep claim delay-claim "$BODY" --repository "$REPO_URL"
  disarm
  observe delay_calls calls_since indep "$mark"
  check_case F5-delay delay
  close_task delay
  member resume worker
  member resume coordinator
}

# ---- F6: recovery by the hub's admin ------------------------------------------------

# recover_hold VERB: the hub's admin recovers the task's hold (release to
# READY, cancel to CANCELLED) with an attestation, as aimem's runbook has it.
recover_hold() {
  hold_status > "$CYC/hold-$1.json"
  hubapi GET "/v1/tasks/$TASK" > "$CYC/task-$1.json"
  python3 "$SIM/cases.py" recover_body "$1" "$CYC/hold-$1.json" "$CYC/task-$1.json" |
    hub aimem reservation recover "$1" --task "$TASK" --key "sim-f6-$1-$TASK" --hub https://sim-aimem:8440 \
      --admin-token-file /home/aimem/admin.token --hub-ca-file /sim/tls/ca.pem >/dev/null
}
# cancel_task: the operator cancels the released task on the board, so that
# no later turn offers it again.
cancel_task() {
  hubapi GET "/v1/tasks/$TASK" > "$CYC/task-cancel.json"
  hubapi PUT "/v1/tasks/$TASK" "$(python3 "$SIM/cases.py" cancel_body "$CYC/task-cancel.json")" >/dev/null
}

case_f6() {
  case_start F6
  scenario "{$CASE_SCENARIO}"
  local verb
  for verb in release cancel; do
    # Each verb files its own task (hubapi's idempotency key names CYCLE)
    # and keeps its own snapshots.
    CYCLE=F6-$verb CYC=$OUT/case-F6/$verb
    mkdir -p "$CYC"
    hold worker "case F6-$verb: the offer"
    file_task
    waitfor "the coordinator's triage and offer of task $TASK" 300 at 'offered/* 0'
    hold coordinator "case F6-$verb: the recovery"
    member resume worker
    waitfor "the worker's accept" 300 at 'running/* *'
    hold worker "case F6-$verb: the recovery"
    fault "F6-$verb" recover_hold "$verb"
    reach "F6-$verb" recovered 120 "aicrewd closing the attempt as recovered" at 'closed/* *'
    check_case "F6-$verb" recovered
    [ "$verb" = cancel ] || cancel_task
    member resume coordinator
  done

  # F6-unreachable: sim-px-hub drops aicrewd's reads of the hub's peers and
  # the hub is stopped after the admin's recovery: nothing closes while the
  # hub is unreachable for aicrewd (four of its ticks); once the hub is back
  # and reachable, the attempt is closed as recovered.
  CYCLE=F6-unreachable CYC=$OUT/case-F6/unreachable
  mkdir -p "$CYC"
  hold worker "case F6-unreachable: the offer"
  file_task
  waitfor "the coordinator's triage and offer of task $TASK" 300 at 'offered/* 0'
  hold coordinator "case F6-unreachable: the recovery"
  member resume worker
  waitfor "the worker's accept" 300 at 'running/* *'
  hold worker "case F6-unreachable: the recovery"
  arm hub F6-unreachable drop_request GET '^/v1/identity/peers/' -persist
  recover_hold release
  if [ -n "$RULE" ]; then
    step "stopping sim-aimem"
    dc stop sim-aimem >/dev/null
  fi
  step "case F6-unreachable: four of aicrewd's ticks (65 s)"
  sleep 65
  if [ -n "$RULE" ]; then
    dc start sim-aimem >/dev/null
    waitfor "sim-aimem healthy after its restart" 120 healthy sim-aimem
  fi
  check_case F6-unreachable unreachable
  disarm
  waitfor "aicrewd closing the attempt as recovered, the hub back" 60 at 'closed/* *'
  take F6-unreachable-back
  python3 "$SIM/cases.py" recovered "$D" release || fail "case F6-unreachable: the attempt is not closed as recovered"
  cancel_task
  member resume coordinator
  member resume worker
}

# ---- F8: the hub away at a member's session refresh -----------------------------------

# launcher_log ROLE: all the member's launcher has logged, in CYC/serve-ROLE.log.
launcher_log() { dc logs --no-color --no-log-prefix "sim-$1" > "$CYC/serve-$1.log" 2>&1; }
# launcher_said ROLE N TEXT: since the case's mark, N or more lines have TEXT.
launcher_said() {
  launcher_log "$1" && python3 "$SIM/cases.py" said "$CYC/serve-$1.log" "$(cat "$CYC/mark-$1")" "$2" "$3"
}
member_ip() {
  docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(dc ps -q "sim-$1")"
}
# f8_watch: ends each part's fault at its own event, whichever comes first,
# and is true once both have ended. The worker's hub is back after its
# launcher's second failed try; the independent's, after its session ended.
F8_SHORT= F8_LONG=
f8_watch() {
  if [ -n "$F8_SHORT" ] && launcher_said worker 2 'msg="the hub could not verify the new handle"'; then
    RULE=$F8_SHORT RULE_PX=aimem
    disarm
    F8_SHORT= F8_SHORT_ENDED=1
  fi
  if [ -n "$F8_LONG" ] && launcher_said indep 1 'msg="the team session is no longer held"'; then
    RULE=$F8_LONG RULE_PX=aimem
    disarm
    F8_LONG= F8_LONG_ENDED=1
  fi
  [ -n "$F8_SHORT_ENDED" ] && [ -n "$F8_LONG_ENDED" ]
}
# f8_left_out: the end of a run without the fault of one part. It waits as
# long as the case does, while the other part's fault runs its course; then
# the log of the member that met no fault must have no failed verification.
# The other part's event alone does not prove its fault, since a session can
# end for another reason: sim-px-aimem must have dropped its request too.
f8_left_out() {
  local role=worker part=F8-long other end=$((SECONDS + 780))
  [ "$SKIP" = F8-short ] || { role=indep part=F8-short; }
  while [ "$SECONDS" -lt "$end" ]; do
    f8_watch >/dev/null 2>&1 || true
    sleep 2
  done
  other=$F8_LONG_ENDED
  [ "$SKIP" = F8-short ] || other=$F8_SHORT_ENDED
  [ -n "$other" ] || fail "AICREW_SIM_SKIP_FAULT=$SKIP: the other part's fault did not show within 780s"
  px_logged aimem "$part" dropped_request ||
    fail "AICREW_SIM_SKIP_FAULT=$SKIP: sim-px-aimem dropped no request of $part, so its event had another cause"
  launcher_log "$role" || fail "case F8: sim-$role's log"
  python3 "$SIM/cases.py" quiet "$CYC/serve-$role.log" "$CYC/mark-$role" ||
    fail "AICREW_SIM_SKIP_FAULT=$SKIP: sim-$role's log has a failed verification without the case's fault, or cannot be read"
  skipped "$SKIP" outage
}

# F8: sim-px-aimem drops a member's verification of its new handle, as a hub
# that cannot be reached would. The rules name one member's address each,
# so no other member meets the fault. A launcher refreshes about every 10
# minutes: the rules wait for it, and both parts wait at once.
# F8-short: the hub is back after the second failed try, and the worker's
# running turn survives. F8-long: the hub stays away until the old handle
# has ended; the launcher exits, starts again and resumes the session.
case_f8() {
  local go=/tmp/f8-go role ip
  case_start F8 1500
  F8_SHORT_ENDED= F8_LONG_ENDED=
  hold worker "case F8: its scenario"
  dc exec -T -u member sim-worker rm -f "$go" "$go.waiting"
  member_scenario worker "{\"wait_for\":\"$go\"}"
  for role in worker indep; do
    launcher_log "$role" || fail "case F8: sim-$role's log"
    wc -l < "$CYC/serve-$role.log" > "$CYC/mark-$role"
  done
  member resume worker
  member nudge worker "case F8: a turn that runs on"
  waitfor "the worker's waiting turn" 300 dc exec -T -u member sim-worker test -s "$go.waiting"
  dc exec -T -u member sim-worker cat "$go.waiting" > "$CYC/turn.txt" || fail "case F8: the waiting turn's id"
  ip=$(member_ip worker) || fail "case F8: sim-worker's address"
  [ -n "$ip" ] || fail "case F8: sim-worker has no address"
  arm aimem F8-short drop_request GET '^/v1/access/identity$' -persist -from "$ip"
  F8_SHORT=$RULE
  ip=$(member_ip indep) || fail "case F8: sim-indep's address"
  [ -n "$ip" ] || fail "case F8: sim-indep has no address"
  arm aimem F8-long drop_request GET '^/v1/access/identity$' -persist -from "$ip"
  F8_LONG=$RULE RULE=
  if [ -n "$SKIP" ]; then f8_left_out; fi
  reach F8-short outage 780 "the worker's second failed try and the end of the independent's session" f8_watch
  waitfor "the worker's verified handle" 120 launcher_said worker 1 'msg="the hub verified the new handle"'
  waitfor "the independent's resumed session" 180 launcher_said indep 1 'msg="in session"'
  dc exec -T -u member sim-worker touch "$go"
  waitfor "the end of the worker's waiting turn" 120 launcher_said worker 1 'msg="turn ended"'
  hold worker "case F8: its scenario's end"
  dc exec -T -u member sim-worker sh -c 'cat "$1/logs/turns.jsonl"' sh "$(mhome worker)" > "$CYC/turns-worker.jsonl" ||
    fail "case F8: the worker's turn records"
  launcher_log worker || fail "case F8: sim-worker's log"
  launcher_log indep || fail "case F8: sim-indep's log"
  check_case F8-short survived
  check_case F8-long resumed
  member_scenario worker '{}'
  dc exec -T -u member sim-worker rm -f "$go" "$go.waiting"
  member resume worker
}

# ---- F7: secrets ------------------------------------------------------------------------

# F7-leak: none of the secrets the run made appears in the containers' logs,
# the run's reports or aicrewd's audit. The run knows the secrets the
# runner moved (into), the hub's admin token, aicrewd's operator token and
# peer credentials, the coordination proofs sim-px-crew saw and the members'
# aimem session handles. Without its fault the case plants every one in a
# scanned log, and the scan must find each.
case_f7() {
  case_start F7
  local known=$KNOWN_DIR/secrets code=0 f peers
  { hub cat /home/aimem/admin.token; echo; } >> "$known"
  # aicrewd's credentials, as b4 knows them: the operator's token, and every
  # peer credential the hub provisioned (moved to aicrewd's host by archive,
  # not through into), at least the one peer credential the tested aimem's
  # provision writes (aimem 0.24.0 and later), aimem-peer.token.
  peers=$(op sh -c 'cd "$1/peer" && ls *.token' sh "$OPS_HOME") || fail "case F7: the peer credentials on aicrewd's host"
  for f in aicrew/etc/operator.token $peers; do
    case $f in aicrew/*) ;; *) f=peer/$f ;; esac
    op sh -c 'test -s "$1" && cat "$1"' sh "$OPS_HOME/$f" >> "$known" || fail "case F7: no $OPS_HOME/$f to know"
    echo >> "$known"
  done
  op test -s "$OPS_HOME/peer/aimem-peer.token" || fail "case F7: no peer credential aimem-peer.token to know"
  dc exec -T sim-px-crew sh -c 'cat /var/lib/simproxy/proofs 2>/dev/null || true' >> "$known"
  for role in coordinator worker indep; do
    dc exec -T -u member "sim-$role" sh -c 'cat "$1"/aimem/aicrew-sessions/*.json 2>/dev/null || true' sh "$(mhome "$role")" |
      python3 "$SIM/cases.py" handles >> "$known"
  done
  collect
  store_copy "$CYC/store" || fail "no stable copy of aicrewd's store for F7"
  if [ "$SKIP" = F7-leak ]; then
    step "case F7-leak: every known secret is planted in a scanned log"
    sed 's/^/planted /' "$known" > "$LOGS/planted.log"
  fi
  python3 "$SIM/cases.py" scan "$known" "$OUT" "$CYC/store" "$STAGE" "$KNOWN_DIR" \
    > "$KNOWN_DIR/scan.out" 2> "$KNOWN_DIR/scan.err" || code=$?
  cat "$KNOWN_DIR/scan.out"
  if [ "$SKIP" = F7-leak ]; then
    # Each secret, of every kind the run knows, is found where it was planted.
    local n found
    n=$(sed -n 's/^F7: \([0-9]*\) secrets known.*/\1/p' "$KNOWN_DIR/scan.out")
    found=$(grep -c ' in logs/planted\.log$' "$KNOWN_DIR/scan.err")
    [ "$code" = 1 ] && [ -n "$n" ] && [ "$found" = "$n" ] ||
      fail "AICREW_SIM_SKIP_FAULT=F7-leak: the scan found $found of the ${n:-?} planted secrets"
    skipped F7-leak scan
  fi
  cat "$KNOWN_DIR/scan.err" >&2
  [ "$code" = 0 ] || fail "case F7-leak: the secret scan"
}
