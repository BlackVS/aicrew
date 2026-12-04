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
# Each part's record is DIR/queue-two/ and DIR/queue-late/ (queuerecord.py),
# written before any verdict of the part. The offer is judged by the
# store's own times. Neither part fails the run on a missing offer; the run
# fails when the stack does, when a task stops on the way (after its
# record), or with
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
# qwait SECS CMD...: like waitfor, but a timeout returns 1 instead of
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
# qcarry TASK LABEL: the operator's part of one task: once the coordinator
# accepted the result, merge its pull request; then wait for the delivery.
# A task that stops progressing returns 1 and sets QSTOP to the step it
# stopped at, with the attempt's last state, for the record.
qcarry() {
  local task=$1 label=$2 pull merge
  QSTOP=
  qwait 1200 qat "$task" 'running/accepted' ||
    { qstop "$task" "$label: the coordinator's acceptance of the result did not come within 1200s"; return 1; }
  pull=$(python3 "$SIM/cycle.py" pull "$QD/peek" "$task") ||
    { qstop "$task" "$label: no pull request in aicrewd's store"; return 1; }
  forge POST "$PILOT/pulls/$pull/merge" '{"Do":"merge"}' >/dev/null
  merge=$(forge GET "$PILOT/pulls/$pull" | json_field merge_commit_sha)
  act "the operator merged #$pull ($label) at $merge"
  qwait 120 pilot_ci_is "$merge" success ||
    { qstop "$task" "$label: sim-ci's status on the merge commit of #$pull did not come within 120s"; return 1; }
  qwait 600 qat "$task" 'closed/finalized' ||
    { qstop "$task" "$label: the delivery and finalize did not come within 600s"; return 1; }
}
qstop() {
  QSTOP="$2 (the attempt's last state: $(qstate "$1" || echo unread))"
  act "stopped: $QSTOP"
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
# qoffered TASK: a read of the store that succeeded shows the task with an
# attempt; a failed read is no offer.
qoffered() {
  local s
  s=$(qstate "$1") || return 1
  [ -n "$s" ] && [ "$s" != none ]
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
# qwait_offer TASK START: watches for the task's offer for
# QUEUE_OFFER_SECONDS from now (START is earlier, so that covers the bound),
# then judges it from the store's own times with one more read: "offered"
# when its first attempt came within QUEUE_OFFER_SECONDS of START, "offered
# late (N s)" after it, else "not offered". A store that cannot be read at
# the end returns 1.
qwait_offer() {
  local end=$((SECONDS + QUEUE_OFFER_SECONDS))
  while [ "$SECONDS" -lt "$end" ] && ! qoffered "$1"; do sleep 2; done
  store_copy "$QD/peek" || return 1
  python3 "$SIM/queuerecord.py" offer "$QD/peek" "$1" "$2" "$QUEUE_OFFER_SECONDS"
}

# qrecord FIRST SECOND: the part's copies and its record, written before
# any verdict of the part.
qrecord() {
  qtake "$QD" "$1" "$2"
  python3 "$SIM/queuerecord.py" record "$QD" "$1" "$2" > "$QD/summary.txt" ||
    fail "the $(basename "$QD") record could not be written ($QD)"
  ev observation task="$2" what="$(basename "$QD"): $(cat "$QD/summary.txt")"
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
  local i
  Q1=
  for ((i = 0; i < 600; i += 2)); do
    if qoffered "$a"; then Q1=$a Q2=$b; break; fi
    if qoffered "$b"; then Q1=$b Q2=$a; break; fi
    sleep 2
  done
  [ -n "$Q1" ] || fail "the coordinator's first offer did not happen within 600s"
  act "the coordinator offered $Q1 first: T1 is $Q1, T2 is $Q2"
  local stopped= delivered
  Q2_OFFER="not reached"
  if qcarry "$Q1" T1; then
    delivered=$(python3 "$SIM/queuerecord.py" delivered "$QD/peek" "$Q1")
    act "T1's attempt is closed/finalized (delivery confirmed at $delivered); the runner watches ${QUEUE_OFFER_SECONDS}s for T2's offer"
    [ -n "$delivered" ] || fail "queue-two: T1 is finalized with no delivery time in aicrewd's store"
    Q2_OFFER=$(qwait_offer "$Q2" "$delivered") || fail "queue-two: no copy of aicrewd's store for T2's verdict"
    act "T2: $Q2_OFFER, by the store's times from the delivery"
    if [ "$Q2_OFFER" != "not offered" ]; then
      if qcarry "$Q2" T2; then act "T2's attempt is closed/finalized"; else stopped=$QSTOP; fi
    fi
  else
    stopped=$QSTOP
  fi
  qrecord "$Q1" "$Q2"
  [ -z "$stopped" ] || fail "queue-two stopped: $stopped ($QD/record.md)"
  [ -z "$QUEUE_STRICT" ] || [ "$Q2_OFFER" = offered ] ||
    fail "queue-two: the second READY task: $Q2_OFFER, bound ${QUEUE_OFFER_SECONDS}s from the first delivery ($QD/record.md)"
}

queue_late() {
  begin queue-late $((1800 + QUEUE_LATE_SECONDS + QUEUE_OFFER_SECONDS))
  QD=$OUT/queue-late
  rm -rf "$QD" && mkdir -p "$QD" && : > "$QD/runner.jsonl"
  local before_c before_w after_c after_w last=$Q1
  [ "$Q2_OFFER" = "not offered" ] || last=$Q2
  if [ "$Q2_OFFER" = "not offered" ]; then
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
  local filed stopped=
  filed=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  Q3=$(qfile q3) || fail "queue-late: the operator could not file T3"
  act "the operator filed T3 $Q3 READY"
  Q3_OFFER=$(qwait_offer "$Q3" "$filed") || fail "queue-late: no copy of aicrewd's store for T3's verdict"
  act "T3: $Q3_OFFER, by the store's times from the filing"
  if [ "$Q3_OFFER" != "not offered" ]; then
    if qcarry "$Q3" T3; then act "T3's attempt is closed/finalized"; else stopped=$QSTOP; fi
  fi
  qrecord "$last" "$Q3"
  [ -z "$stopped" ] || fail "queue-late stopped: $stopped ($QD/record.md)"
  [ -z "$QUEUE_STRICT" ] || [ "$Q3_OFFER" = offered ] ||
    fail "queue-late: the task filed on an empty board: $Q3_OFFER, bound ${QUEUE_OFFER_SECONDS}s from its filing ($QD/record.md)"
}

queue_two
queue_late
ev scenario_end name="$SCENARIO" result=PASS
SCENARIO=
collect
step "pilot-sim -queue: done: queue-two (T2 $Q2_OFFER) and queue-late (T3 $Q3_OFFER); the records are $OUT/queue-two/record.md and $OUT/queue-late/record.md"
