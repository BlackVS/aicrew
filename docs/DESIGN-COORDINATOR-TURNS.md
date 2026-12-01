# Which coordinator messages need the model

This is the design for feature 2 of the goal "aicrew develops aicrew
through the product": a coordinator's turn starts the model only where a
decision is needed. It is task `01a22cde-516d`. It builds on
DESIGN-TURNS.md, section 4 (the harness performs the mechanical steps,
T2), and section 8 (the coordinator under the same principles, T6), and
on section 3, "The handoff in the brief". Where this document narrows
T6, it says so.

The bounds are the coordinator's launcher and what aicrewd sends it. The
worker's turns are out of scope. Nothing the coordinator decides today
moves to the launcher: a kind is called mechanical here only when no
judgement is in it, and a kind with any doubt stays with the model, with
the reason. Where a step can be taken by the launcher or by aicrewd, that
is preferred over a cheaper model.

The fault model:
- one launcher per member home, and one turn at a time;
- messages are delivered at least once, and possibly again after a
  restart;
- a launcher stopped in the middle of a mechanical action is in scope:
  the action is repeated or reported, never half-recorded as done;
- two launchers for one home are not in scope.

## 1. The evidence

The first team's coordinator ran 52 turns, from 2026-11-20 to 2026-11-25,
for 13.22 USD. The architect read them on 2026-11-30 from the turn
records, by tool names only. For each turn, the file has:
- the trigger, with ids masked;
- the outcome, the duration and the cost;
- the launcher's step count and the denied tools;
- the tools the model called, with a shell command cut to its first
  words.

No message text was read. The records name each trigger's message kind
(`action.needed` or `lifecycle`) but not the subject kind inside an
`action.needed` message, nor which transition a `lifecycle` message
announces. **So the placement of a turn in the table below is inferred
from the tools it called.** Section 3 names the turns where the tools leave
two rows possible. Section 7 adds the subject kind and the transition to
the turn record, so that the run of feature 7 does not need this
inference.

What the tools show:

| Turns | USD | Trigger | What the tools did |
| --- | --- | --- | --- |
| 43 | 10.26 | action.needed | ran `verify-delivery` (once also `step confirm-delivery`), with the shell denied on 42 of them, no step taken, the message left unacknowledged |
| 4 | 1.02 | lifecycle | read the inbox, acknowledged, wrote a task comment or edited the handoff |
| 2 | 0.80 | action.needed | raised an escalation (`aicrew-agent escalate`) |
| 1 | 0.36 | action.needed | offered a task (`step offer`) after reading the members and the attempts |
| 1 | 0.30 | lifecycle | relayed an answer (`step answer`) |
| 1 | 0.48 | lifecycle | reviewed a pull request (`step review`) |

Every turn edited `docs/HANDOFF.md`. Of the 43, 41 were the loop of
2026-11-20 between 17:42 and 17:53: one message, one turn about every 16
seconds. The other two ran on 2026-11-25 at 11:41 and 11:42, and the
second ended `stopped`.

Since v0.11.5 the launcher checks a delivery itself (`internal/agent/delivery.go`,
task `01a1fa19`). A message whose subjects are all pull subjects needing
`merged` for an accepted attempt is deferred while the launcher runs
`verify-delivery`. On a confirmation it takes `step confirm-delivery` and
acknowledges the message, with no model turn. Since the same task, a turn
without progress on its messages waits, and the third such turn holds the
member (`internal/agent/unacked.go`). Neither is a general stop: the
second and third turns still run, and a hold is told only to the team's
*other* coordinators (`internal/store/holds.go`, which leaves out the held
member), so in a team with one coordinator it is told to no one.

## 2. The messages a coordinator receives

A message has one of three kinds (`internal/store/messages.go`,
`internal/store/actions.go`):
- `action.needed`: written by aicrewd's wake handler, one per run of a
  subscription, carrying the subjects the run found;
- `lifecycle`: written in the transaction of the transition it announces;
- `message`: written by a member; it informs and never assigns work.

The subscriptions are data, embedded in `internal/events/subscriptions.json`.
Those that reach the coordinator:

| Subscription | Event | Coordinator's condition |
| --- | --- | --- |
| `board-wake` | `board.changed` | not aicrew's own change, and to READY or of a task the team has an attempt for |
| `forge-wake` | `forge.changed` | a change bearing on a submit, or any change while the result is submitted (`submit-or-submitted`), and needing a decision (`action`); or a declared check failing on consecutive heads (`check-streak`) |
| `blocked-wake` | `attempt.changed` | the worker reported blocked |
| `automation-wake` | `automation.run` | a run failed |
| `review-pickup-wake` | `timer.due` | always |

The `answer-wake` subscription goes to the worker only.

### 2.1 The table

Each row is one kind as the coordinator receives it, with the code that
produces it. The "Model?" column says whether a decision is needed. For a
mechanical row, the "Instead" column says what the launcher or aicrewd
does, and the "Record" column names the record that action leaves, for the
next model turn and for a person. Turns are the first team's, placed as
section 3 says.

**Action needed** (`internal/store/actions.go`, `events.go`, the wake
handler):

| Row | Kind | Produced by | Model? | Instead | Record | Turns |
| --- | --- | --- | --- | --- | --- | --- |
| A1 | pull, needs `merged`, attempt accepted | `events.go` pull wake (`pullNeeds`, `actions.go:326`) | no, while the check confirms | the launcher's delivery check (v0.11.5): `verify-delivery`, then `step confirm-delivery` and the acknowledgement | the step's receipt in aicrewd; the brief's "Delivery checks" lines; the launcher's log | 43 |
| A2 | pull, needs `merged`, not confirmed by the check, or the confirm refused | the same, after `delivery.go` gives up | yes: why it does not confirm is a judgement | — | — | 0 |
| A3 | pull, needs `review` (a BLOCKER at the head), `ci` or `pre_push` while the result is submitted | `events.go` pull wake | yes: return for rework or not | — | — | 0 |
| A4 | pull, needs `gates` (both gates green at the head) while submitted | `events.go` pull wake | yes: the review of the result | — | — | 0 |
| A5 | pull, needs `closed` or `reopened` | `events.go` pull wake | yes: what becomes of the attempt | — | — | 0 |
| A6 | pull, `check-streak` | `events.go` pull wake | yes | — | — | 0 |
| A7 | board: a task to READY, one READY task, one free worker that may take it | `events.go:641` (`wakeBoard`) | no: section 5, increment 6 | the launcher takes `step offer` with T6's conditions | the offer's lifecycle message; the launcher's mechanics log | 1 |
| A8 | board: anything else (several READY tasks or free workers, or a change of a task the team has an attempt for) | `wakeBoard` | yes: a choice, or what the change means for the attempt | — | — | 0 |
| A9 | blocked: a worker's blocked report | `internal/store/sources.go:318` | yes: answer or escalate | — | — | 0 or 2 (section 3) |
| A10 | automation: a run failed | `internal/store/automations.go:405` | yes | — | — | 0 |
| A11 | review_pickup: the external reviewer has not picked up a request | `internal/store/reviewpickup.go:145` | yes: the coordinator checks the reviewer or escalates; whether the reviewer is down is not a fact the launcher holds | — | — | 0 or 2 (section 3) |

**Lifecycle**, to every active member but the actor, unless noted:

| Row | Transition | Produced by | Model? | Instead | Record | Turns |
| --- | --- | --- | --- | --- | --- | --- |
| L1 | a worker submitted a result | `work.go:522` (`IntentSubmit`, the step's checked message) | yes: the review | — | — | 1 |
| L2 | an escalation was answered (to the coordinators and the blocked member) | `escalations.go:304` | no, when the escalation names a blocked attempt: section 5, increment 5 | aicrewd records the answer on the blocked report in the answer's transaction, as `step answer` does | the answer's lifecycle message and the answer record in aicrewd | 1 |
| L3 | an escalation was answered, naming no blocked member | `escalations.go:304` | yes: act on the decision | — | — | 0 |
| L4 | information only: a worker accepted, claimed or declined an offer; a resume; the claim refused by aimem; a stop requested or confirmed; a stopped task released to READY; a result finalized; a repository blocked or unblocked; another member's hold; events parked | `attempts.go:531, 1003, 1037`; `claim.go:151`; `work.go:482, 522` (`IntentResume`); `stop.go:158, 210`, and `stop.go:299` for a release to READY; `repository.go:123`; `holds.go:359`; `events.go:493` | no: nothing in them asks the coordinator to act (section 5, increment 4) | the launcher acknowledges them; the facts they carry are in the next brief (section 4) | the launcher's mechanics log; aicrewd's acknowledgement | 4 |
| L5 | the offer released, or stale | `attempts.go:1053`; `staleoffers.go:44` | yes: whether to offer again, and to whom | — | — | 0 |
| L6 | a note from the operator | `control.go:139` | yes: a person's words | — | — | 0 |
| L7 | the team's READY tasks in a project | `readytasks.go:92` | as A7 and A8 | as A7 and A8 | as A7 and A8 | 0 |
| L8 | a worker released its stopped task as BLOCKED, with a blocker | the text built at `stop.go:274`, posted by `stop.go:299` | yes: what the blocker means for the task | — | — | 0 |

**Message** (`messages.go:243`): a member's own text. Yes, always: it is a
member's words.

Rows the coordinator does not receive, though the code writes them: the
offer it made itself (`attempts.go:1137`, sent as the coordinator); a
blocked step's lifecycle message (`work.go:520` leaves the coordinators
out, since `blocked-wake` carries it with the facts); its own accept,
return and delivery confirm (`work.go:232, 242`, `confirm.go:111`); and
the answer subject (`answer.go:153`), which goes to the worker.

### 2.2 Code against records (criterion 1)

- **In the records but not in the code:** none. Both trigger kinds the
  records show, `action.needed` and `lifecycle`, are produced as the table
  says.
- **In the code but not in the records:**
  - the `message` kind;
  - the subjects pull with `review`, `ci`, `gates`, `closed`, `reopened`
    or `pre_push`, check-streak, automation and review_pickup;
  - the lifecycle rows L3, L5, L6, L7 and L8.

  The first team's one cycle did not produce them, or their turns cannot
  be told from the tools (section 3).
- **A2** exists only since v0.11.5. The 43 turns of A1 ran before the
  launcher's delivery check, so under today's code they would be A1's
  deferral and no model turn.

### 2.3 What stays the model's

- a review: L1, A3 and A4;
- an escalation, and any answer to a block: A9 and L3;
- a choice between tasks or members when there is more than one: A8 and
  L7;
- what a pull request's close, reopen or failing check means for the
  attempt: A2, A5, A6 and A10;
- whether to offer again after a decline, a release or a stale offer: L5
  and L8;
- a person's words, and a member's: L6 and `message`;
- a missing external review: A11.

This narrows T6 (DESIGN-TURNS section 8), which put the whole offer
policy in aicrewd. T6's offer policy, increment 5 of DESIGN-TURNS, has no
code in this tree. Here, an offer is mechanical only when there is
exactly one READY task and one free worker that may take it. Any choice
between tasks or members stays the model's.

## 3. The 52 turns by row (criterion 2)

| Row | Turns | How placed |
| --- | --- | --- |
| A1 | 43 | `verify-delivery` and `confirm-delivery` are run only for a merged pull request of an accepted result |
| A7 | 1 | `step offer` after reading the members and the attempts, on `action.needed`: a board subject |
| A9 or A11 | 2 | `escalate` on `action.needed`, at 2026-11-20 10:06 and 17:17; see below |
| L1 | 1 | `step review` on `lifecycle`: a submitted result |
| L2 | 1 | `step answer` on `lifecycle`: an answered escalation, relayed to the blocked worker |
| L4 | 4 | an inbox read, an acknowledgement, a comment or a handoff edit, and no step |
| **Total** | **52** | |

**The turns the tools leave open:**
- **The two escalation turns** (10:06 and 17:17) are A9 (a blocked
  report, which says "escalate with these facts attached") or A11 (a
  missing review pickup, which says "or escalate"). The 17:17 turn read the
  pull request first (`forge pr`), which fits either. Both rows stay the
  model's, so the count of model turns does not depend on this.
- **The four L4 turns** (2026-11-20 10:04:58, 17:16 and 17:18, and
  2026-11-25 11:45): which transition each announced is not in the
  records. By their neighbours they fit an accept after the offer
  (10:04:58), a stop or a resume, and a finalize. All of them are in L4,
  so the count per row does not depend on which.
- **The answer relay** (17:09): L2 if the escalation named the blocked
  worker. The tools show a `step answer`, which is an answer to a blocked
  report, so the 10:06 escalation was one about a block. That supports A9
  for the 10:06 turn.

## 4. The coordinator's handoff and the brief

The coordinator's `docs/HANDOFF.md` stays wholly the model's. The launcher
writes no part of it. A launcher-written part of a member's file would be
a second parser and a second owner, the class that #295 paid for. The
brief carries the file within the bound of DESIGN-TURNS section 3, "The
handoff in the brief": the header whole, and the sections within 4 KiB.

A turn does not pay to write down what the launcher knows, because the
brief carries those facts from the launcher's own records.

**What the brief already carries** (`internal/agent/brief.go`,
`turnkinds.go`):
- the messages of the turn, with their subjects' content;
- the team's open attempts (`## The team`), which include open offers
  with their state and next action, and each attempt's latest result and
  handoff push;
- the pull requests the launcher observes, with the review at the head and
  the failed checks;
- the delivery checks in progress (`Delivery checks:`).

**What is missing**, and goes into the brief within its existing bounds
(`maxBriefTeam` and the brief's bound):
- the coordinator's open escalations, with their category and age, from
  the escalation list (`GET /v1/crew/escalations` for the session,
  `OpenEscalationsWithToken`);
- the messages the launcher handled without a turn since the last turn,
  one line each, from its mechanics log (section 7): "acknowledged as
  information: <transition> on task X". Another member's hold is among
  them, since it arrives as an L4 message. The team state that shows
  every hold is the operator's, and no session route reads it, so this
  design adds none.

Then the turn command and the coordinator's ROLES.md section say two
things:
- do not copy into `docs/HANDOFF.md` what the brief carries (the attempts,
  the offers, the pull requests, the deliveries, the escalations): keep in
  it only your own decisions and open questions;
- to wait for an event (CI, a review, an answer), acknowledge the message:
  the event wakes you again.

So the sections of the handoff hold only what is the model's, and stay
within the 4 KiB rule of the brief.

## 5. The stop of a repeated turn

### 5.1 What "the turn changed nothing" means

A coordinator's turn **changed nothing** when all of these hold, each read
from what the launcher records of the turn:
1. its cause was the member's unacknowledged messages, not a continuation
   or a timer;
2. it ended (finished, or cut by its own budget or time);
3. it acknowledged none of the messages it was started for (aicrewd's
   pending read after the turn still lists every one of them);
4. it took no step (the turn record's `steps` is 0), **or** the turn
   before it on the same messages also acknowledged none of them.

The turn's denials do not decide it. They are recorded as the reason
("the shell was denied 1 time"), since a turn can change nothing without a
denial.

A turn that waits on purpose is not counted. Waiting for CI, a review or
an answer is acknowledging the message, as section 4 tells the
coordinator: the event that ends the wait is a new message. A turn that
takes a step and leaves the message for later is not counted the first
time. A second turn on the same messages that again acknowledges none of
them is counted, whatever steps it took, so a turn repeating a step cannot
loop either.

This is `unacked.go`'s "turn without progress" with condition 4 added. It
stops after the first turn when nothing moved at all, and after the
second when steps were taken but the messages stayed.

### 5.2 What happens instead of a second turn

After the **first** turn that changed nothing, the launcher does not start
another turn for the same messages. Today it waits five minutes, then 20,
and holds the member after the third such turn. Instead, the stuck
messages are kept from the turn gate and from later briefs, as the
delivery check keeps its deferred messages (`delivery.go`), and the brief
names them in one line each ("message M waits for escalation E"). The
coordinator keeps its turns for every other message. The launcher:
1. raises **one escalation** through today's path, as the coordinator's
   session: `POST /v1/crew/escalations` (`RaiseEscalationWithToken`). No
   route is new:
   - task: the message's task;
   - category: `process` (see below);
   - urgency: `today`;
   - question: "The coordinator's turn on message M changed nothing: it
     acknowledged nothing and took no step (the reason, such as the shell
     being denied). What should be done with it?";
   - options: "release it for one more turn after the cause is repaired"
     and "acknowledge it, it needs nothing";
   - recommendation: the first;
   - context: the turn's id, outcome, denials and summary, bounded.
2. reports the hold to aicrewd, as today (`ReportHoldWithToken`, kind
   `unacknowledged`, which names the stuck messages), so the team state
   and `aicrew status` show it. The hold is of those messages, not of the
   member's other turns.
3. writes both to its mechanics log.

The category is `process` because the team's process did not move. The
coordinator settles `process` questions itself (ROLES.md, the
escalation rule), but this one is raised by the launcher because the
coordinator could not settle it, so it goes to the architect. If the
architect prefers another category, it is a one-word change of the
increment.

**A message without a task** (an operator note, a project's READY list,
parked events) cannot be escalated: an escalation names its task
(`EscalationRequest.validate`). For those, the stop holds without an
escalation, and the hold is shown in the team state. This is a gap of
today's path, named rather than designed around.

**Who reads the escalation today.** Raising it writes the escalation's row
and nothing else (`escalations.go`). No message goes anywhere. It is read:
- by the architect session, when it runs `aicrew escalations wait`, which
  polls the list route (`cmd/aicrew/escalations_wait.go`,
  DESIGN-CONTROL-PLANE 7.7);
- by the operator, with `aicrew escalations`.

In the first team, the 17:09 turn relayed an answer with `step answer`,
which follows an answered escalation about a block. So an escalation of
that day was answered, and the path has a reader when the architect
session watches it. Nothing tells a person when no session watches it. That is a
gap of today's path. Feature 3's seat is where the escalation is read
once the seat exists.

### 5.3 How the message is released

- **By the escalation's answer.** The answer's lifecycle message
  (`escalations.go:304`) reaches the coordinator. It releases the stuck
  messages for **one** more turn, carrying the answer. If that turn too
  changes nothing, the messages stay held and no second escalation is
  raised for them.
- **By an acknowledgement** of the messages from anywhere, as today.
- **By the operator's pause and resume**, as today.

A new message alone does not release the stuck ones, as today: a member
writing to a held coordinator cannot restart the count.

### 5.4 Faults

- **The launcher stops after raising the escalation but before recording
  it.** The escalation's idempotency key is derived from the stuck set's
  identity (the count's `Since`, as the hold's identity already is), so
  the repeat after a restart returns the same escalation.
- **The launcher stops before raising it.** The count is in the turn
  state on disk (`unackedState`), so the next tick sees a turn that
  changed nothing and no escalation recorded, and raises it.
- **The same message is delivered again after a restart.** It is the same
  id in the stuck set, so it is not a new message.

### 5.5 The loop of 2026-11-20, worked through

At 17:42:27 an `action.needed` message arrived with a pull subject needing
`merged` (row A1, before v0.11.5's deferral existed). The turn ran
`verify-delivery`; the shell was denied; it took no step and acknowledged
nothing. Its record: outcome finished, steps 0, denials `Bash`.

- **Then:** 40 more turns on the same message by 17:53, and two more on
  2026-11-25.
- **Under 5.1:** conditions 1 to 4 hold after the first turn, so no
  second turn starts. The launcher raises one escalation (task, `process`,
  "the turn changed nothing: the shell was denied once") and the hold. The
  architect answers, for example "the delivery check needs the launcher;
  acknowledge it". That releases one more turn, which acknowledges the
  message.
- **The cost:** one turn (0.41 USD) instead of 43 (10.26 USD).

Under today's code, the message would not reach a turn at all: A1's
deferral runs the check in the launcher. The stop is for every other
message a turn cannot act on.

## 6. The increments (criterion 4)

They are listed in order of gain, by the first team's turns. Each is one
task and one pull request.

| # | Increment | Size | Surface | Check |
| --- | --- | --- | --- | --- |
| 1 | **The stop of a repeated turn** (section 5): condition 4 added to "without progress"; after the first such turn, the stuck messages kept from the gate and the brief, one escalation on the existing route and the hold, with no second turn on them; release by the answer, once; the idempotency key from the stuck set | M | ordinary: the launcher only, as a client of an existing route; no route, guard or wire change | a simulation scenario: a coordinator's turn that cannot act on a message gets one turn, one escalation and a hold, while another message still gets its turn; an answer releases one turn; a turn that acknowledges to wait is not counted; two turns that take steps but acknowledge nothing stop after the second; a restart between the raise and its record raises nothing twice |
| 2 | **The turn record for feature 7** (section 7) | S | ordinary: the launcher's turn log | unit tests of the record's fields; the simulation's turn records carry them |
| 3 | **The brief carries what the handoff need not** (section 4): the open escalations and the launcher's handled messages in the brief; the turn command and ROLES.md say not to copy them, and to acknowledge to wait | S | ordinary: the brief and managed guidance; the command guard is not touched | brief tests within the bounds; a simulation coordinator's handoff stays within 4 KiB of sections over a cycle |
| 4 | **Information-only lifecycle messages without a turn** (row L4): aicrewd's lifecycle message names its transition in a structured field; the launcher acknowledges the L4 transitions, writes its mechanics log, and starts no turn | M, split into two S | 4a: aicrewd's message and its JSON, **sensitive** (wire protocol); 4b: the launcher, ordinary | 4a: store and route tests that each producer names its transition; 4b: a simulation cycle in which accepts, resumes and finalizes start no coordinator turn |
| 5 | **The answer relayed by aicrewd** (row L2): when an escalation names a blocked attempt, its answer is recorded as the answer to the blocked report, in the answer's transaction | S | **sensitive**: aicrewd's escalation answer route and its store transaction | store tests: the answer reaches the worker as `step answer` does, once, and a coordinator answer recorded before it is not overwritten |
| 6 | **The offer with one task and one worker** (row A7): the launcher takes `step offer` on a board subject when exactly one READY task and one free worker meet T6's conditions (size XS to M, the project granted, the capability); otherwise the turn runs | M | ordinary: the launcher, as a client of the existing offer step | a simulation: one task and one worker are offered without a turn; two tasks, or two workers, start the turn |

None is finer than S. Increment 1 comes first: it bounds what any message
a turn cannot act on can cost, whichever kind it is. Increment 2 must land
before feature 7's run. Increment 3 cuts the cost of every coordinator
turn, since every turn edited the handoff.

## 7. What the run of feature 7 records

Each coordinator turn is to be classified from its record alone,
without reading its text. The turn record (`TurnRecord`,
`internal/agent/turns.go`) has today:
- the trigger line;
- the outcome, the steps and the denials;
- the cost;
- the messages the brief carried.

Increment 2 adds:
- **`causes`:** for each message the turn was started for, its kind, its
  subjects' kinds with a pull subject's needs, or its lifecycle transition
  once increment 4a names it, and the row of section 2.1 (`A1` to `A11`,
  `L1` to `L8`, `message`);
- **`acknowledged`:** the ids among them that aicrewd's pending read no
  longer lists after the turn;
- **`changed_nothing`:** section 5.1's result, with its reason.

The launcher's **mechanics log** (`logs/mechanics.jsonl`, beside the turn
log) records every message handled without a turn. Each entry is written
before the action and completed after it: a started entry with no
completion is repeated on the next tick, never counted done. An entry has:
- the message id, its row, the action (`confirm-delivery`, `acknowledge`,
  `offer`, `escalate`, `hold`), its result, and aicrewd's receipt or the
  escalation's id.

So feature 7's classification is a count: model turns by row from the
turn records, and mechanical actions by row from the mechanics log. A
mechanical row that still has a model turn shows as one, and its reason is
recorded in the goal's log.
