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
# task is filed READY, and it must be offered within QUEUE_OFFER_SECONDS.
# The turns each member ran during the wait are recorded.
#
# Each part's record is DIR/queue-two/ and DIR/queue-late/ (queuerecord.py).
# Neither part fails the run on what the team does; the run fails only when
# the stack does (a waitfor of the stack's own), or with
# AICREW_SIM_QUEUE_STRICT=1, which fails a part whose next task is not
# offered in time (a test of two in a row, once it works).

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
# qstate TASK: the task's latest attempt as STATE/PHASE, or none.
qstate() { store_copy "$QD/peek" && python3 "$SIM/queuerecord.py" state "$QD/peek" "$1"; }
qat() { [[ "$(qstate "$1")" == $2 ]]; }
# qfile LABEL: a READY task on the board, as the operator files it; its ID.
qfile() {
  CYCLE=$1 hubapi POST "/v1/projects/$PROJECT/tasks" '{"title":"Pilot simulation queue task '"$1"'","objective":"Add the file sim/TASK.md to the repository through a reviewed pull request.","acceptance_criteria":"The pull request adds one file, and the external review and CI pass at its head.","non_goals":"Everything else.","state":"READY","blocker":"","dependencies":[],"candidate_refs":[],"evidence_refs":[],"next_action":"Triage it.","archived":false}' |
    json_field id
}
# qcarry TASK LABEL: the operator's part of one task: once the coordinator
# accepted the result, merge its pull request; then wait for the delivery.
qcarry() {
  local task=$1 label=$2 pull merge
  waitfor "the coordinator's acceptance of $label's result" 1200 qat "$task" 'running/accepted'
  pull=$(python3 "$SIM/cycle.py" pull "$QD/peek" "$task") || fail "$label: no pull request in aicrewd's store"
  forge POST "$PILOT/pulls/$pull/merge" '{"Do":"merge"}' >/dev/null
  merge=$(forge GET "$PILOT/pulls/$pull" | json_field merge_commit_sha)
  act "the operator merged #$pull ($label) at $merge"
  waitfor "sim-ci's status on the merge commit of #$pull" 120 pilot_ci_is "$merge" success
  waitfor "$label's delivery and finalize" 600 qat "$task" 'closed/finalized'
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
    hubapi GET "/v1/tasks/$t" > "$d/aimem/task-$t.json"
    hubapi GET "/v1/tasks/$t/history" > "$d/aimem/history-$t.json"
    hubapi GET "/v1/tasks/$t/comments" > "$d/aimem/comments-$t.json"
  done
  python3 -c 'import json,sys; print(json.dumps({"worker": sys.argv[1], "coordinator": sys.argv[2],
    "runner": [json.loads(l) for l in open(sys.argv[3])]}))' "$WORKER_ID" "$COORD_ID" "$QD/runner.jsonl" > "$d/ids.json"
}
# qoffered TASK: the task has an attempt.
qoffered() { [ "$(qstate "$1")" != none ]; }
qany() { qoffered "$1" || qoffered "$2"; }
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
# qwait_offer TASK LABEL: "offered" once the task has an attempt within
# QUEUE_OFFER_SECONDS, else "not offered".
qwait_offer() {
  local end=$((SECONDS + QUEUE_OFFER_SECONDS))
  while [ "$SECONDS" -lt "$end" ]; do
    if qoffered "$1"; then echo offered; return 0; fi
    sleep 2
  done
  echo "not offered"
}

queue_two() {
  begin queue-two $((3600 + QUEUE_OFFER_SECONDS))
  QD=$OUT/queue-two
  rm -rf "$QD" && mkdir -p "$QD" && : > "$QD/runner.jsonl"
  scenario "{$SCENARIO_REPOS}"
  local a b
  a=$(qfile q1) || fail "queue-two: the operator could not file the first task"
  act "the operator filed task $a READY"
  b=$(qfile q2) || fail "queue-two: the operator could not file the second task"
  act "the operator filed task $b READY"
  # T1 is the task the coordinator offered first, T2 the other one.
  waitfor "the coordinator's first offer" 600 qany "$a" "$b"
  if qoffered "$a"; then Q1=$a Q2=$b; else Q1=$b Q2=$a; fi
  act "the coordinator offered $Q1 first: T1 is $Q1, T2 is $Q2"
  qcarry "$Q1" T1
  act "T1's attempt is closed/finalized; the runner waits up to ${QUEUE_OFFER_SECONDS}s for T2's offer"
  Q2_OFFER=$(qwait_offer "$Q2")
  act "T2: $Q2_OFFER"
  if [ "$Q2_OFFER" = offered ]; then
    qcarry "$Q2" T2
    act "T2's attempt is closed/finalized"
  fi
  qtake "$QD" "$Q1" "$Q2"
  python3 "$SIM/queuerecord.py" record "$QD" "$Q1" "$Q2" > "$QD/summary.txt" ||
    fail "the queue-two record could not be written ($QD)"
  ev observation task="$Q2" what="queue-two: $(cat "$QD/summary.txt")"
  [ -z "$QUEUE_STRICT" ] || [ "$Q2_OFFER" = offered ] ||
    fail "queue-two: the second READY task was not offered within ${QUEUE_OFFER_SECONDS}s of the first delivery ($QD/record.md)"
}

queue_late() {
  begin queue-late $((1800 + QUEUE_LATE_SECONDS + QUEUE_OFFER_SECONDS))
  QD=$OUT/queue-late
  rm -rf "$QD" && mkdir -p "$QD" && : > "$QD/runner.jsonl"
  local before_c before_w after_c after_w last=$Q1
  [ "$Q2_OFFER" != offered ] || last=$Q2
  if [ "$Q2_OFFER" != offered ]; then
    hubapi GET "/v1/tasks/$Q2" > "$QD/t2-cancel.json"
    CYCLE=q2-cancel hubapi PUT "/v1/tasks/$Q2" "$(python3 "$SIM/cases.py" cancel_body "$QD/t2-cancel.json")" >/dev/null ||
      fail "queue-late: the operator could not cancel T2 $Q2"
    act "the operator cancelled T2 $Q2, which the team never took, so the board is empty"
  fi
  qsettle coordinator
  qsettle worker
  before_c=$(turn_mark coordinator) before_w=$(turn_mark worker)
  act "the board is empty; turns so far: coordinator ${before_c#* }, worker ${before_w#* }; the runner waits ${QUEUE_LATE_SECONDS}s"
  sleep "$QUEUE_LATE_SECONDS"
  after_c=$(turn_mark coordinator) after_w=$(turn_mark worker)
  act "after ${QUEUE_LATE_SECONDS}s with an empty board: coordinator turns ${before_c#* } -> ${after_c#* }, worker turns ${before_w#* } -> ${after_w#* }"
  Q3=$(qfile q3) || fail "queue-late: the operator could not file T3"
  act "the operator filed T3 $Q3 READY"
  Q3_OFFER=$(qwait_offer "$Q3")
  act "T3: $Q3_OFFER"
  [ -z "$QUEUE_STRICT" ] || [ "$Q3_OFFER" = offered ] ||
    fail "queue-late: the task filed on an empty board was not offered within ${QUEUE_OFFER_SECONDS}s"
  [ "$Q3_OFFER" != offered ] || { qcarry "$Q3" T3; act "T3's attempt is closed/finalized"; }
  qtake "$QD" "$last" "$Q3"
  python3 "$SIM/queuerecord.py" record "$QD" "$last" "$Q3" > "$QD/summary.txt" ||
    fail "the queue-late record could not be written ($QD)"
  ev observation task="$Q3" what="queue-late: $(cat "$QD/summary.txt")"
}

queue_two
queue_late
ev scenario_end name="$SCENARIO" result=PASS
SCENARIO=
collect
step "pilot-sim -queue: done: queue-two (T2 $Q2_OFFER) and queue-late (T3 $Q3_OFFER); the records are $OUT/queue-two/record.md and $OUT/queue-late/record.md"
