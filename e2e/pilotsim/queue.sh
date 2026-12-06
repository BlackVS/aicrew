# The queue scenario (docs/E2E-PILOT-SIM.md, "The queue scenario"), sourced
# by scripts/pilot-sim.sh -queue after the smoke check and the fixtures, in
# place of the cycles and the cases. It uses the runner's own functions.
#
# queue-two: two READY tasks filed at once, carried by the scripted members
# with no member paused: the runner only merges each pull request as the
# operator once the coordinator accepted its result, as a cycle does. After
# the first task's delivery the second must be offered within
# QUEUE_OFFER_SECONDS (AICREW_SIM_QUEUE_OFFER_SECONDS, 600 by default), the
# scenario's named bound; the records are read only after the second
# delivery or that bound.
#
# queue-late: the board is empty after the last delivery (a second task the
# team never took is cancelled by the operator first, and the record says
# so); after QUEUE_LATE_SECONDS (AICREW_SIM_QUEUE_LATE_SECONDS, 300) one
# task is filed READY, and it must be offered within QUEUE_OFFER_SECONDS of
# its creation on the board. Each member's turn mark before and after the
# wait is recorded, for every member the runner starts (AICREW_ROLE).
#
# Each part runs its steps in a function that never fails on a stop it
# expects: a stop sets QSTOP and returns, the part writes its record, and
# only then fails. The offer is judged by the stores' own times. Neither
# part fails the run on a missing offer; the run fails when a part stopped
# (after its record), when a command fails that the steps do not expect
# (the runner's ERR trap, as everywhere in the runner), or with
# AICREW_SIM_QUEUE_STRICT=1, which fails a part whose next task is not
# offered in time (a test of two in a row, once it works), and queue-late
# when the wait was not quiet (wait_quiet below). The PR that
# added this file (#303) lists each exit with its record, each judgement
# of time with its clock, and the commands run inside a condition.

QUEUE_OFFER_SECONDS=${AICREW_SIM_QUEUE_OFFER_SECONDS:-600}
QUEUE_LATE_SECONDS=${AICREW_SIM_QUEUE_LATE_SECONDS:-300}
QUEUE_STRICT=${AICREW_SIM_QUEUE_STRICT:-}
for v in "$QUEUE_OFFER_SECONDS" "$QUEUE_LATE_SECONDS"; do
  case $v in '' | *[!0-9]* | 0*) fail "AICREW_SIM_QUEUE_*_SECONDS are whole numbers of seconds" ;; esac
done

# act WHAT: the runner's own action, with its time, for the record.
act() {
  python3 -c 'import json,sys,datetime; print(json.dumps({"at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ"), "what": sys.argv[1]}))' \
    "$1" >> "$QD/runner.jsonl"
  ev observation task="${TASK:-}" what="$1"
}
# The predicates below run inside conditions: a failure of any command in
# them is a false answer, never an offer or a state.
# qstate TASK: the task's latest attempt as STATE/PHASE, or none; status 1
# when the store could not be read.
qstate() { store_copy "$QD/peek" && python3 "$SIM/queuerecord.py" state "$QD/peek" "$1"; }
qat() {
  local s
  s=$(qstate "$1") || return 1
  [[ "$s" == $2 ]]
}
# qoffered TASK: a read of the store that succeeded shows the task with an
# attempt.
qoffered() {
  local s
  s=$(qstate "$1") || return 1
  [ -n "$s" ] && [ "$s" != none ]
}
# qwait SECS PREDICATE...: like waitfor, but a timeout returns 1 instead of
# failing the run, so the part can write its record first.
qwait() {
  local limit=$1 i
  shift
  for ((i = 0; i < limit; i += 2)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 2
  done
  return 1
}
# qfile LABEL: a READY task on the board, as the operator files it; its ID.
qfile() {
  CYCLE=$1 hubapi POST "/v1/projects/$PROJECT/tasks" '{"title":"Pilot simulation queue task '"$1"'","objective":"Add the file sim/TASK.md to the repository through a reviewed pull request.","acceptance_criteria":"The pull request adds one file, and the external review and CI pass at its head.","non_goals":"Everything else.","state":"READY","blocker":"","dependencies":[],"candidate_refs":[],"evidence_refs":[],"next_action":"Triage it.","archived":false}' |
    json_field id
}
# qstop WHAT [TASK]: the part stops here: QSTOP says where, with the task's
# attempt as the store last showed it.
qstop() {
  local s=
  [ -z "${2:-}" ] || s=" (the attempt's last state: $(qstate "$2" || echo unread))"
  QSTOP="$1$s"
  act "stopped: $QSTOP"
}
# qcarry TASK LABEL: the operator's part of one task: once the coordinator
# accepted the result, merge its pull request; then wait for the delivery.
# A task that stops on the way sets QSTOP. It runs with errexit on, never
# inside a condition.
qcarry() {
  local task=$1 label=$2 pull merge
  if ! qwait 1200 qat "$task" 'running/accepted'; then
    qstop "$label: the coordinator's acceptance of the result did not come within 1200s" "$task"
    return 0
  fi
  if ! pull=$(python3 "$SIM/cycle.py" pull "$QD/peek" "$task"); then
    qstop "$label: no pull request in aicrewd's store" "$task"
    return 0
  fi
  if ! forge POST "$PILOT/pulls/$pull/merge" '{"Do":"merge"}' >/dev/null; then
    qstop "$label: the forge refused the operator's merge of #$pull" "$task"
    return 0
  fi
  if ! merge=$(forge GET "$PILOT/pulls/$pull" | json_field merge_commit_sha) ||
    ! [[ "$merge" =~ ^[0-9a-f]{40}$ ]]; then
    qstop "$label: #$pull has no merge commit after the operator's merge (${merge:-unread})" "$task"
    return 0
  fi
  act "the operator merged #$pull ($label) at $merge"
  if ! qwait 120 pilot_ci_is "$merge" success; then
    qstop "$label: sim-ci's status on the merge commit of #$pull did not come within 120s" "$task"
    return 0
  fi
  if ! qwait 600 qat "$task" 'closed/finalized'; then
    qstop "$label: the delivery and finalize did not come within 600s" "$task"
    return 0
  fi
  act "$label's attempt is closed/finalized"
}
# qwait_offer TASK START: watches for the task's offer for
# QUEUE_OFFER_SECONDS from now (START is earlier, so that covers the bound),
# then judges it from the stores' own times with one more read: "offered"
# when its first attempt came within QUEUE_OFFER_SECONDS of START, "offered
# late (N s)" after it, else "not offered". It runs in a command
# substitution: a store that cannot be read at the end returns 1.
qwait_offer() {
  local end=$((SECONDS + QUEUE_OFFER_SECONDS))
  while [ "$SECONDS" -lt "$end" ] && ! qoffered "$1"; do sleep 2; done
  store_copy "$QD/peek" || return 1
  python3 "$SIM/queuerecord.py" offer "$QD/peek" "$1" "$2" "$QUEUE_OFFER_SECONDS"
}
# wait_quiet BEFORE AFTER: whether one member's two turn marks around the
# empty wait show no turn: both read "idle N" with the same N. A turn that
# ended there changes N, one still running reads "running N" (also when it
# spans both marks), and a mark that could not be read ("unread", empty or
# any other text) is not quiet either.
wait_quiet() {
  case $1 in "idle "[0-9]*) ;; *) return 1 ;; esac
  case ${1#idle } in *[!0-9]*) return 1 ;; esac
  [ "$1" = "$2" ]
}
# qsettle ROLE: waits up to 300 s for the member's turns to stop; a member
# that keeps running turns is recorded, not failed: that is the team's
# behaviour, which the record is for.
qsettle() {
  local end=$((SECONDS + 300))
  while [ "$SECONDS" -lt "$end" ]; do
    if idle "$1"; then return 0; fi
  done
  act "sim-$1 still ran turns 300 s after the last delivery ($(turn_mark "$1"))"
}
# qtake DIR TASK...: the record's copies: aicrewd's store, the homes, each
# task with its history and comments, and the IDs.
qtake() {
  local d=$1 t
  shift
  mkdir -p "$d/aimem"
  store_copy "$d/store" || fail "no stable copy of aicrewd's store for $d"
  take_homes "$d"
  for t in "$@"; do
    [ -n "$t" ] || continue
    hubapi GET "/v1/tasks/$t" > "$d/aimem/task-$t.json"
    hubapi GET "/v1/tasks/$t/history" > "$d/aimem/history-$t.json"
    hubapi GET "/v1/tasks/$t/comments" > "$d/aimem/comments-$t.json"
  done
  python3 -c 'import json,sys; print(json.dumps({"worker": sys.argv[1], "coordinator": sys.argv[2],
    "runner": [json.loads(l) for l in open(sys.argv[3])]}))' "$WORKER_ID" "$COORD_ID" "$QD/runner.jsonl" > "$d/ids.json"
}
# qrecord FIRST SECOND: the part's copies and its record, with QSTOP when
# the part stopped; written before any verdict of the part. Either task may
# be empty when the part stopped before it was filed.
qrecord() {
  printf '%s' "$QSTOP" > "$QD/stopped.txt"
  qtake "$QD" "$1" "$2"
  python3 "$SIM/queuerecord.py" record "$QD" "$1" "$2" > "$QD/summary.txt" ||
    fail "the $(basename "$QD") record could not be written ($QD)"
  summary=$(cat "$QD/summary.txt") || fail "the ${QD##*/} record ($QD/summary.txt)"
  ev observation task="$2" what="${QD##*/}: $summary"
}

# queue_two_steps: queue-two up to its record. Sets Q1, Q2 (T1 the task
# offered first; until an offer, the two in the order filed) and Q2_OFFER,
# and QSTOP when it stops.
queue_two_steps() {
  local a b i delivered
  if ! a=$(qfile q1); then qstop "the operator could not file the first task"; return 0; fi
  Q1=$a
  act "the operator filed task $a READY"
  if ! b=$(qfile q2); then qstop "the operator could not file the second task"; return 0; fi
  Q2=$b
  act "the operator filed task $b READY"
  for ((i = 0; i < 600; i += 2)); do
    if qoffered "$a"; then Q1=$a Q2=$b; break; fi
    if qoffered "$b"; then Q1=$b Q2=$a; break; fi
    sleep 2
  done
  if [ "$i" -ge 600 ]; then
    qstop "the coordinator offered neither task within 600s of the filing (T1 and T2 are in the order filed)"
    return 0
  fi
  act "the coordinator offered $Q1 first: T1 is $Q1, T2 is $Q2"
  qcarry "$Q1" T1
  [ -z "$QSTOP" ] || return 0
  delivered=$(python3 "$SIM/queuerecord.py" delivered "$QD/peek" "$Q1")
  if [ -z "$delivered" ]; then qstop "T1 is finalized with no delivery time in aicrewd's store" "$Q1"; return 0; fi
  act "T1's delivery was confirmed at $delivered; the runner watches ${QUEUE_OFFER_SECONDS}s for T2's offer"
  if ! Q2_OFFER=$(qwait_offer "$Q2" "$delivered"); then
    Q2_OFFER="unread"
    qstop "no copy of aicrewd's store for T2's verdict"
    return 0
  fi
  act "T2: $Q2_OFFER, by aicrewd's times from T1's delivery"
  if [ "$Q2_OFFER" != "not offered" ]; then qcarry "$Q2" T2; fi
}

queue_two() {
  begin queue-two $((3600 + QUEUE_OFFER_SECONDS))
  QD=$OUT/queue-two
  rm -rf "$QD"
  mkdir -p "$QD"
  : > "$QD/runner.jsonl"
  scenario "{$SCENARIO_REPOS}"
  QSTOP= Q1= Q2= Q2_OFFER="not reached"
  queue_two_steps
  qrecord "$Q1" "$Q2"
  [ -z "$QSTOP" ] || fail "queue-two stopped: $QSTOP ($QD/record.md)"
  [ -z "$QUEUE_STRICT" ] || [ "$Q2_OFFER" = offered ] ||
    fail "queue-two: the second READY task: $Q2_OFFER, bound ${QUEUE_OFFER_SECONDS}s from the first delivery ($QD/record.md)"
}

# queue_late_steps: queue-late up to its record. Sets LAST (the task whose
# delivery the record measures from), Q3 and Q3_OFFER, QWAIT when the empty
# wait was not quiet for a member, and QSTOP when it stops.
queue_late_steps() {
  local created i marks= seen= quiet=1 members=("${!AICREW_ROLE[@]}") before=() after=()
  LAST=$Q1
  if [ "$Q2_OFFER" = "not offered" ]; then
    if ! hubapi GET "/v1/tasks/$Q2" > "$QD/t2-cancel.json" ||
      ! CYCLE=q2-cancel hubapi PUT "/v1/tasks/$Q2" "$(python3 "$SIM/cases.py" cancel_body "$QD/t2-cancel.json")" >/dev/null; then
      qstop "the operator could not cancel T2 $Q2"
      return 0
    fi
    act "the operator cancelled T2 $Q2, which the team never took, so the board is empty"
  else
    LAST=$Q2
  fi
  # members: every member the runner starts, from its own list (AICREW_ROLE).
  for i in "${!members[@]}"; do qsettle "${members[i]}"; done
  for i in "${!members[@]}"; do
    before[i]=$(turn_mark "${members[i]}") || before[i]=unread
    seen+="${members[i]} ${before[i]}; "
  done
  act "the board is empty; turn marks: ${seen}the runner waits ${QUEUE_LATE_SECONDS}s"
  sleep "$QUEUE_LATE_SECONDS"
  for i in "${!members[@]}"; do after[i]=$(turn_mark "${members[i]}") || after[i]=unread; done
  for i in "${!members[@]}"; do
    marks+="${marks:+, }${members[i]} ${before[i]} -> ${after[i]}"
    wait_quiet "${before[i]}" "${after[i]}" || quiet=
  done
  act "after ${QUEUE_LATE_SECONDS}s with an empty board: turn marks $marks"
  [ "${#members[@]}" -gt 0 ] || { quiet= marks="no member to sample"; }
  [ -n "$quiet" ] || QWAIT=$marks
  if ! Q3=$(qfile q3); then qstop "the operator could not file T3"; return 0; fi
  created=$(python3 "$SIM/queuerecord.py" created "$Q3")
  act "the operator filed T3 $Q3 READY; the board created it at $created"
  if ! Q3_OFFER=$(qwait_offer "$Q3" "$created"); then
    Q3_OFFER="unread"
    qstop "no copy of aicrewd's store for T3's verdict"
    return 0
  fi
  act "T3: $Q3_OFFER, from its creation on the board to its first attempt in aicrewd"
  if [ "$Q3_OFFER" != "not offered" ]; then qcarry "$Q3" T3; fi
}

queue_late() {
  begin queue-late $((1800 + QUEUE_LATE_SECONDS + QUEUE_OFFER_SECONDS))
  QD=$OUT/queue-late
  rm -rf "$QD"
  mkdir -p "$QD"
  : > "$QD/runner.jsonl"
  QSTOP= LAST= Q3= Q3_OFFER="not reached" QWAIT=
  queue_late_steps
  qrecord "$LAST" "$Q3"
  [ -z "$QSTOP" ] || fail "queue-late stopped: $QSTOP ($QD/record.md)"
  [ -z "$QUEUE_STRICT" ] || [ "$Q3_OFFER" = offered ] ||
    fail "queue-late: the task filed on an empty board: $Q3_OFFER, bound ${QUEUE_OFFER_SECONDS}s from its creation ($QD/record.md)"
  [ -z "$QUEUE_STRICT" ] || [ -z "$QWAIT" ] ||
    fail "queue-late: the empty wait was not quiet (a turn, or a mark that could not be read): $QWAIT ($QD/record.md)"
}

queue_two
queue_late
ev scenario_end name="$SCENARIO" result=PASS
SCENARIO=
collect
step "pilot-sim -queue: done: queue-two (T2 $Q2_OFFER) and queue-late (T3 $Q3_OFFER); the records are $OUT/queue-two/record.md and $OUT/queue-late/record.md"
