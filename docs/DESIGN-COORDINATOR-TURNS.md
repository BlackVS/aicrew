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

**A row is per subject; a turn is per message.** An `action.needed`
message carries one subject or several. The wake handler batches the
subjects one run found, and the message names a task and an attempt only
when it has a single subject (`internal/store/actions.go:519-528`; a board
change and a blocked report in one message, `board_test.go`). So:
- each subject has its own row;
- a message goes without a turn only when **every** subject's row is
  mechanical, as the delivery check already requires (`delivery.go`,
  `classify`: one subject that is not a confirmed merge sends the whole
  message to a turn);
- otherwise the whole message goes to one turn, and its mechanical
  subjects are carried in that turn's brief as they are today;
- a task, where a rule needs one (the stop's escalation, section 5), comes
  from the subjects, not from the message's envelope.

A lifecycle message announces one transition, so it has one row.

**Action needed** (`internal/store/actions.go`, `events.go`, the wake
handler), one row per subject:

| Row | Subject | Produced by | Model? | Instead | Record | Turns |
| --- | --- | --- | --- | --- | --- | --- |
| A1 | pull, needs `merged` alone, for the accepted result's own pull request | `events.go` pull wake (`pullNeeds`, `actions.go:326`) | no, while the check confirms | the launcher's delivery check (v0.11.5): `verify-delivery`, then `step confirm-delivery` and the acknowledgement | the step's receipt in aicrewd; the brief's "Delivery checks" lines; the launcher's log | 43 |
| A2 | pull, needs `merged`, not confirmed by the check, or the confirm refused | the same, after `delivery.go` gives up | yes: why it does not confirm is a judgement | — | — | 0 |
| A3 | pull, needs `review` (a BLOCKER at the head), `ci` or `pre_push` while the result is submitted | `events.go` pull wake | yes: return for rework or not | — | — | 0 |
| A4 | pull, needs `gates` (both gates green at the head) while submitted | `events.go` pull wake | yes: the review of the result | — | — | 0 |
| A5 | pull, needs `closed` or `reopened` | `events.go` pull wake | yes: what becomes of the attempt | — | — | 0 |
| A6 | pull, `check-streak` | `events.go` pull wake | yes | — | — | 0 |
| A7 | board: a task to READY, one READY task, one free worker that may take it | `events.go:641` (`wakeBoard`) | no: section 6, increment 6 | the launcher takes `step offer` with T6's conditions | the offer's lifecycle message; the launcher's mechanics log | 0 or 1 (section 3) |
| A8 | board: anything else (several READY tasks or free workers, or a change of a task the team has an attempt for) | `wakeBoard` | yes: a choice, or what the change means for the attempt | — | — | 0 or 1 (section 3) |
| A9 | blocked: a worker's blocked report | `internal/store/sources.go:318` | yes: answer or escalate | — | — | 0 or 2 (section 3) |
| A10 | automation: a run failed | `internal/store/automations.go:405` | yes | — | — | 0 |
| A11 | review_pickup: the external reviewer has not picked up a request | `internal/store/reviewpickup.go:145` | yes: the coordinator checks the reviewer or escalates; whether the reviewer is down is not a fact the launcher holds | — | — | 0 or 2 (section 3) |
| A12 | pull, needs `merged`, while the attempt is open but its result not yet accepted | `events.go` pull wake; the launcher's `classify` (`delivery.go:424-435`) | yes: the merge came before the coordinator's acceptance, which is its review; the launcher notes the pull request (`DeliveryEarly`) and starts the delivery check by itself once aicrewd lists the attempt accepted | — | — | 0 |
| A13 | pull, needs `merged`, for another pull request than the accepted result's | the same (`delivery.go:415-421`) | yes: whether that merge is the delivery; the brief says to escalate it if it is | — | — | 0 |

**Lifecycle**, to every active member but the actor, unless noted:

| Row | Transition | Produced by | Model? | Instead | Record | Turns |
| --- | --- | --- | --- | --- | --- | --- |
| L1 | a worker submitted a result | `work.go:522` (`IntentSubmit`, the step's checked message) | yes: the review | — | — | 1 |
| L3 | an escalation was answered (to the coordinators, and to the blocked member when one is named) | `escalations.go:304` | yes: act on the decision; whether it still fits the blocked member's current report is a judgement (section 6.1) | — | — | 1 |
| L4 | information only: a worker accepted an offer and started work; a worker claimed a task and started work; a worker resumed work; a stop requested by the operator; a stop confirmed; a result finalized; a repository's project granted again (no longer blocked) | `attempts.go:1037`; `claim.go:151`; `work.go:522` (`IntentResume`, "resumed work on task"); `stop.go:158` (the operator as actor), `stop.go:210`; `work.go:482`; `repository.go:123` (the unblocked text) | no: each text reports a transition a worker, the operator or aicrewd made, and none asks the coordinator to act (section 6, increment 4) | the launcher acknowledges them; the facts they carry are in the next brief (section 4) | the launcher's mechanics log; aicrewd's acknowledgement time | 0 to 4 (section 3) |
| L5 | the offer declined, released or stale; a stopped task released to READY | `attempts.go:531` (the decline is local: the reservation stays until the coordinator withdraws the offer, `attempts.go:495`, and ROLES.md tells it to withdraw a declined offer); `attempts.go:1053`; `staleoffers.go:44`; `stop.go:299` (the READY text) | yes: withdraw where needed, and whether to offer again, and to whom; a stop's release does not wake the board, since the change is aicrew's own (`board-wake`'s `not-own-change`) | — | — | 0 |
| L6 | a note from the operator | `control.go:139` | yes: a person's words | — | — | 0 |
| L7 | the team's READY tasks in a project | `readytasks.go:92` | as A7 and A8 | as A7 and A8 | as A7 and A8 | 0 |
| L8 | a worker released its stopped task as BLOCKED, with a blocker | the text built at `stop.go:274`, posted by `stop.go:299` | yes: what the blocker means for the task | — | — | 0 |
| L9 | aimem refused a worker's claim because the task is not READY | `attempts.go:1001-1003` | yes: the text asks the coordinator to triage the task to READY | — | — | 0 |
| L10 | any lifecycle message whose **sender is another coordinator**: its offer, its acceptance of a result, its return for rework, its delivery confirm, its stop request | `attempts.go:1137`; `work.go:232, 242`; `confirm.go:111`; `stop.go:158` (a coordinator as actor). Each is sent to every active member but the sender (`attempts.go:1158-1159`, `messages.go:338-341`), and the sender is recorded (`SenderAgentID`, `messages.go:258`). A second coordinator membership can receive them, since only one coordinator *session* is active at a time (`store.go:983-984`) | yes, by the rule for a doubt: a coordinator that takes over reconciles a peer's acts (ROLES.md, "Reconcile first"), and whether to follow or undo them is a judgement. The launcher tells the row from the sender's role in the team's membership | — | — | 0 |
| L11 | information that may need a judgement: a repository blocked (the text says "the hub's operator grants it again, or the attempt is closed", without saying who closes it); another member's hold (whether to move the work of a held worker); events parked (wakes are lost until a release, and only the coordinators are told) | `repository.go:115-119`; `holds.go:359`; `events.go:493-496` | yes, by the rule for a doubt: each reports a fault the coordinator may have to act on or escalate | — | — | 0 to 4 (section 3) |

There is no row L2: a mechanical relay of an answer was considered and not
done (section 6.1).

**Message** (`messages.go:243`): a member's own text. Yes, always: it is a
member's words.

Rows the coordinator does not receive, though the code writes them: the
offer it made itself (`attempts.go:1137` leaves out the sender); a
blocked step's lifecycle message (`work.go:520` leaves the coordinators
out, since `blocked-wake` carries it with the facts); its own accept,
return and delivery confirm (`work.go:232, 242`, `confirm.go:111`); and
the answer subject (`answer.go:153`), which goes to the worker.

**How the rows were checked.** For every row called information only, the
text its producer writes was read for a request to the receiver (an
imperative, "the coordinator ...", or an outcome that waits on someone not
named). The decline, the refused claim, the release to READY, the
repository block, the hold and the parked events failed that test and
are rows for the model. Every rule in this document that the code applies
per subject (the delivery deferral, the task of a batched message) is
stated per subject. Every lifecycle row was read for its sender: any row a
coordinator can send is L10 when the sender is another coordinator. Every
mechanical action was read for a state the code checks at the moment of
the action (an attempt's phase, a task's READY state, a worker being
free), and the row says what happens when that check refuses: A7's offer
falls to a turn (increment 6).

### 2.2 Code against records (criterion 1)

- **In the records but not in the code:** none. Both trigger kinds the
  records show, `action.needed` and `lifecycle`, are produced as the table
  says.
- **In the code but not in the records:**
  - the `message` kind;
  - the subjects pull with `review`, `ci`, `gates`, `closed`, `reopened`
    or `pre_push`, a merge before acceptance or of another pull request,
    check-streak, automation and review_pickup;
  - the lifecycle rows L5 to L10, and L11 unless one of the four
    turns of section 3 was one.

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
- what a pull request's close, reopen, failing check or unexpected merge
  means for the attempt: A2, A5, A6, A10, A12 and A13;
- withdrawing an offer and whether to offer again: L5 and L8;
- a peer coordinator's acts, which one taking over reconciles: L10;
- triage of a task a claim found not READY: L9;
- a fault reported to the team: L11;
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
| A7 or A8 | 1 | `step offer` after reading the members and the attempts, on `action.needed`: a board subject; see below |
| A9 or A11 | 2 | `escalate` on `action.needed`, at 2026-11-20 10:06 and 17:17; see below |
| L1 | 1 | `step review` on `lifecycle`: a submitted result |
| L3 | 1 | `step answer` on `lifecycle`: an answered escalation, relayed to the blocked worker by the coordinator's model |
| L4 or L11 | 4 | an inbox read, an acknowledgement, a comment or a handoff edit, and no step; see below |
| **Total** | **52** | |

**The turns the tools leave open:**
- **The offer turn** (2026-11-20 10:04:22) is A7 or A8. The records hold
  no count of the READY tasks or the free workers the turn saw, and a
  choice between two tasks gives the same tools: reading the members and
  the attempts, then one offer. So no turn of the first team is surely
  mechanical under A7; increment 2's record (section 7) tells them apart.
- **The two escalation turns** (10:06 and 17:17) are A9 (a blocked
  report, which says "escalate with these facts attached") or A11 (a
  missing review pickup, which says "or escalate"). The 17:17 turn read the
  pull request first (`forge pr`), which fits either. Both rows stay the
  model's, so the count of model turns does not depend on this.
- **The four information turns** (2026-11-20 10:04:58, 17:16 and 17:18,
  and 2026-11-25 11:45): which transition each announced is not in the
  records. By their neighbours they fit an accept after the offer
  (10:04:58), a stop or a resume, and a finalize, which are L4. A hold or
  parked events (L11) would give the same tools. So between 0 and 4 of
  them are mechanical under L4.
- **The answer relay** (17:09) is L3. Its `step answer` is an answer to a
  blocked report, so the 10:06 escalation was one about a block. That
  supports A9 for the 10:06 turn.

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

**What was missing**, and goes into the brief within its existing bounds
(`maxBriefTeam` and the brief's bound), since increment 3
(`internal/agent/briefcoord.go`):
- the coordinator's open escalations, with their category and age, from
  the escalation list (`GET /v1/crew/escalations` for the session,
  `OpenEscalationsWithToken`);
- the messages the launcher handled without a turn since the last turn
  started, one line per action of its mechanics log (section 7) with the
  action's messages and result: a delivery confirmed or acknowledged, or
  for a stuck set (section 5.2) its escalation raised and its messages
  acknowledged, "which wait for the escalation of stuck set <identity>".
  Increment 4b adds the line for an information-only lifecycle message
  ("acknowledged as information: <transition> on task X") when it writes
  that action to the log. The brief's page of open escalations is the
  first page the tick read for its stuck sets; only a tick that read none
  (no set waits, or the first page's read failed) reads one for the
  brief.

Held members are not added. Another member's hold reaches the coordinator
as a message of its own (row L11), which starts a turn. The team state
that shows every hold is the operator's, and no session route reads it, so
this design adds none.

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
and holds the member after the third such turn. Instead, the launcher
handles the stuck messages as one **stuck set**. Its identity is the
member's id and the time its count began (the count's `Since`, as the
hold's identity already is). The identity has a fixed size, so it always
fits the question's bound of 1 KiB (`maxEscalationQuestion`) however many
messages the set holds.

**The set is exactly the messages the turn's brief carried in full.** The
brief carries at most ten pending messages in full (`maxBriefMessages`,
`internal/agent/brief.go:34`) and counts the rest in one line, while the
turn's count holds every unacknowledged id (`unacked.go`). Only a message
the brief carried was delivered: aicrewd refuses to acknowledge one that
was not (`ErrNotDelivered`, `internal/store/messages.go:737-744`). And
only such a message has content the record can save. So any other
message the count held is not in the set. It stays pending, is not
acknowledged, and gets its own turn, where the stop applies to it afresh.

In order:
1. It writes the **set's record** into its turn state,
   `state/turns.json` (`TurnStateFile`). That file is already written
   whole and atomically (`writeAtomic`, `internal/agent/turns.go:212`),
   and it already keeps today's count (`unackedState`) and the delivery
   checks. The record holds:
   - the set's identity;
   - its stage, `recorded`;
   - the stuck messages themselves: what a brief would have carried of
     them, and nothing more.

   The content is redacted with the brief's own redaction
   (`internal/agent/brief.go:195`: forge tokens and token shapes) before
   it is written, since the file is in the member's home. The record is
   bounded by what the brief carries. From this step on, the messages'
   content no longer depends on aicrewd's pending read. Nothing is sent
   to aicrewd before this write succeeds: a record that was not written
   (a full disk, say) raises nothing and acknowledges nothing, and the
   messages keep today's count and waits.
2. It raises **one escalation** through today's path, as the
   coordinator's session: `POST /v1/crew/escalations`
   (`RaiseEscalationWithToken`). No route is new. The escalation carries:
   - **task:** for an `action.needed` message, taken from its subjects
     (section 2.1), since a batched message has no task in its envelope;
     for a lifecycle or member message, the task in its envelope
     (`Message.Task`, set by `postLifecycle`, `messages.go:256-259`). The
     first task found among the set's messages is the escalation's, with
     the others named in the context;
   - **category:** `retry` (see below);
   - **urgency:** `today`;
   - **question:** its first line is the set's identity, `stuck set
     <member id> <since>`. Then a sentence built from the condition of
     5.1 that fired: "The coordinator's turn T on these messages
     acknowledged none of them and took no step", or "Two turns in a row,
     T1 and T2, acknowledged none of these messages; they took N1 and N2
     steps". Then the reason (the denials, if any), and "What should be
     done with them?";
   - **options:** "give them one more turn after the cause is repaired"
     and "they need nothing";
   - **recommendation:** the first;
   - **context:** the set's message ids, the other tasks they name, then
     the counted turns' ids, ends, outcomes and summaries, bounded (the
     last turn's steps and denials are in the question). The launcher's own state
     keeps the full set, so a context that is cut loses nothing the
     release needs.
3. It **acknowledges** the stuck messages (`POST /v1/crew/inbox/ack`,
   `AckWithToken`). They leave the pending read, so held messages can never
   fill its page of 100 (`maxInboxPage`, oldest first) and hide a later
   message, the answer included. The brief names them in one line each:
   "messages M1, M2 wait for the escalation of stuck set <identity>".
4. It moves the record to the stage `waiting`, with the escalation's id
   when it is known.

After each stage is saved in the turn state, the launcher writes a line
for it, each saying what that stage is: `recorded` ("its escalation is
raised next"), `raised` ("its messages are acknowledged next"),
`acknowledged` ("acknowledged by the launcher for its escalation, not by a
turn"), `answered` (with how the launcher learnt it) and `removed` (with
why).
Increment 1a writes them to the launcher's log; the mechanics log
(section 7) takes them with increment 2. The record in the turn state is
what recovery reads, and the line reports it. A line can be lost: see the
limit in section 7.

The set's identity, not the escalation's id, keys the launcher's state, the
brief's line and the log. The identity is on disk from step 1, and
the id may not be: a raise recovered after a restart learns that it
committed, but not its id (section 5.4). The id is recorded when the
raise's reply gives it, when the open escalations list it (their
questions carry the identity), or when a brief reads the answer, since
the answer's message carries the escalation's id and its question carries
the identity.

The coordinator keeps its turns for every other message: no member hold is
reported for an escalated set. The member is not held, and its stuck
messages are no longer unacknowledged. So the `unacknowledged` hold's text
(`holds.go:391-394`) would be false for them: "left message(s)
unacknowledged", "gives it one turn again at", "the hold ends when the
member acknowledges". The escalation is what shows the wait. The hold
kind and its text stay as they are, for the fallback below, where they
are true.

**What the acknowledgement's record says.** In aicrewd an acknowledgement
records its time only (`acknowledged_at` on the recipient's row,
`messages.go:753`). It does not record who acknowledged, or why, whether a
turn did it or the launcher. So today the acknowledgement itself cannot
say that the launcher did it for the escalation of a stuck set. What says
so is:
- the escalation, in aicrewd: its question's first line is the set's
  identity, and its context lists the message ids, as far as its bound
  allows;
- the launcher's turn state, which keeps the full set under the set's
  identity;
- the launcher's mechanics log;
- the turn records, where no turn acknowledged them.

For the acknowledgement to carry it in aicrewd, the acknowledgement must
record its actor and reason. That is increment 1b, on the store schema and
the acknowledgement route, a **sensitive** surface (section 6).

The category is `retry`. No code routes an escalation by its category:
`aicrew escalations wait` and the operator's list show every category
alike, and the answer's message only names it, so the word speaks to its
readers alone. `retry` says what the launcher observed, a turn that would
be repeated without progress, and the coordinator's rules already forbid
`retry` as a loop (ROLES.md, the escalation rule); the launcher
classifies no cause, which goes in the question's sentence and the
context.

**The fallback: today's waits and hold.** A set is not escalated, and
keeps today's behaviour, in two cases: the waits of five and 20 minutes,
the member held after the third turn, and the hold's text, which is true
there. The cases are:
- **None of the stuck messages names a task**, in its envelope or in any
  subject (an operator
  note, a project's READY list, parked events). An escalation names its
  task (`EscalationRequest.validate`), so it cannot be raised. This is a
  gap of today's path, named rather than designed around. Those messages
  stay unacknowledged, as today, so this case keeps today's exposure to a
  full page.
- **The set holds the answer to an escalation the launcher raised.** No
  second escalation is raised for one set, so the stop cannot itself
  loop.

**Who reads the escalation today.** Raising it writes the escalation's row
and nothing else (`escalations.go`). No message goes anywhere. It is read:
- by the architect session, when it runs `aicrew escalations wait`, which
  polls the list route (`cmd/aicrew/escalations_wait.go`,
  DESIGN-CONTROL-PLANE 7.7);
- by the operator, with `aicrew escalations`.

In the first team, the 17:09 turn relayed an answer with `step answer`,
which follows an answered escalation about a block. So an escalation of
that day was answered, and the path has a reader when the architect
session watches it. Nothing tells a person when no session watches it.
That is a gap of today's path. Feature 3's seat is where the escalation is
read once the seat exists.

### 5.3 How the set is released

The release does not rest on what a turn happens to read. The launcher
learns of the answer itself, and hands the set to the next turn in a part
of the brief the bound never cuts.

- **By the escalation's answer.** While a set waits, each tick of the
  launcher reads the open escalations the coordinator sees, every page
  (`GET /v1/crew/escalations`, the `escalations` step the coordinator's
  own `aicrew-agent escalations` uses; the team's, for its coordinator).
  A waiting set whose identity line is the first line of no open
  escalation's question is answered: the store lists an escalation until
  it is answered (`answered_at = ''`). Only a **complete, successful**
  read proves it: every page read without an error, following each
  page's `next` until a page has none, and aicrewd sets `next` only on a
  full page. The cursor is the last escalation's creation time and id,
  so an escalation opened before the read is never skipped. An error, a
  refusal, a page that is not one, or more pages than one read follows
  (100 pages of 20) prove nothing: the set stays waiting and the next
  tick reads again. The read runs only while a set waits, once a tick,
  on no timer of its own; a set recorded during the tick is raised and
  acknowledged then, and waits for the next tick's read. A brief that reads the answer's message among
  its ten records the answer's message id too.
- **The answer's turn.** An answered set gives the coordinator one turn:
  the turn a pending message starts anyway, or, with nothing pending, a
  turn the launcher starts for the set, as it does for its delivery
  checks. Its trigger names how many sets are answered and at most three
  of them, so the line does not grow with their number. That turn's brief carries a section, **Escalations of stuck
  messages, answered**, written before the delivery lines and the
  messages. It says where the answer is, by means that exist today:
  - the answer still unacknowledged, and read by the brief: "the answer
    is message A: read its decision with `aicrew-agent inbox --json`";
  - otherwise: the lifecycle message whose `escalation.id` is the
    escalation's, in `aicrew-agent inbox --json` while it is
    unacknowledged. If a turn of the coordinator already acknowledged it,
    the decision is where that turn recorded it, in `docs/HANDOFF.md`, or
    in the task's `[escalation.answer <id>]` comment. When neither gives
    it, the coordinator escalates once, naming the escalation, and does
    not guess.

  Then the set's messages, from the record. The launcher stores no
  decision and no rationale; the answer stays aicrewd's.
- **By the operator's pause and resume**, which clears the launcher's
  sets as it clears today's count, also while the member is held. A
  waiting set's messages are already acknowledged, so the escalation is
  the only thing left open; the architect or the operator answers it or
  leaves it. A set cleared before its acknowledgement leaves its messages
  pending, and they get a turn after the resume.

**A named limit: an answer a turn already acknowledged.** A turn can read
the answer with `aicrew-agent inbox` and acknowledge it before the
launcher's section reaches a turn. No route of a member reads an answered
escalation (the inbox lists unacknowledged messages, and the escalation
read lists open ones), so the section can point only at the handoff and
the task's comment, with the escalation as the last resort. The path loses
convenience, not the decision: the turn that acknowledged the answer had
the question, with the set's identity, and the decision in front of it.

**The section's bound.** The section holds the answered sets, each with
its pointer and its messages, within 12 KiB. A message past that is
named by id, with the record (`state/turns.json`, `stuck`) as where its
text is; a later set past it waits for the next turn, which the launcher
starts for it. Before the section come only the brief's first line, who
and where (well under 1 KiB), the task (at most 8 KiB, and none for a
coordinator without an attempt) and the line of what started the turn,
which names at most three ids and counts the rest (a pending summary names
at most ten messages).
So the section ends within about 22 KiB of the brief's 24 KiB, and the
last resort, which cuts the body and never the last part with where to
fetch more, cannot reach it. A test holds the task and the section at
their bounds and checks both.

**When the record is removed.** Once a turn that ran (one that finished,
or stopped or reached its budget without the loop stopping, the same rule
as a delivery check's) had the section whole, the record goes at the next
tick. A turn that failed, or a section the cut reached, leaves the record,
and the next turn carries it. So a record lives from the first turn that
changed nothing until a turn had its messages with the pointer to the
answer. If that turn changes nothing on the answer, the answer stays
pending under the fallback above. It is also removed by the operator's
pause and resume.

A new message does not release a set: a member writing to the coordinator
gets its own turn and cannot restart the set's count.

### 5.4 Faults

The raise uses an idempotency key derived from the set's identity, so
every attempt at raising one set sends the same key. What the store
answers to that key is the proof of a raise. The launcher already reads it
this way for `step confirm-delivery` after a restart (`delivery.go:625`).

- **A success** returns the escalation, new or replayed within the same
  session generation.
- **The refusal code `idempotency_conflict`**
  (`store.ErrIdempotencyConflict`, `server/session.go:250`) means the set
  was raised already. The store keeps a receipt only for a committed
  command, and it finds one for this caller, session and key
  (`command.go:82-91`). The digest differs only because a restarted
  launcher resumes its session with a new generation, which is part of
  the raise's input (`escalations.go:175-178`). So the raise committed
  before the restart.
- **Any other error** is a failure to raise, never a proof. This includes
  `request_in_progress`, an unreachable aicrewd, `project_not_granted` and
  `invalid_request`. The record stays at `recorded`, and the raise is
  tried again on a later tick, with the same key.

Success and `idempotency_conflict` are treated alike. The launcher goes on
to the acknowledgement (step 3), whether or not it knows the escalation's
id. It learns of the answer from the open escalations, by the identity
line in their questions (section 5.3), so recovery depends neither on the
escalation's id nor on where the answer sits in the pending page.

**Every boundary, walked in order.** For each point where the launcher can
stop, the table says what the next start reads, and from where. "State"
is `state/turns.json`, and "pending" is aicrewd's pending read.

| The launcher stops | The next start reads | And does |
| --- | --- | --- |
| after the turn, before the count and step 1 are saved (they are one write of the turn state) | the state: the turn running, no count and no record for these messages; pending: the messages | records the turn as interrupted and runs a turn on them again, as today; that turn is counted, so the stop costs at most one turn |
| after step 1 (`recorded`), before the raise, or after the raise and before `raised` is saved | the state: the record at `recorded` | raises with the set's key; a success or `idempotency_conflict` means raised, and anything else is retried later; then `raised`, then step 3 |
| after `raised`, before the acknowledgement commits | the state: the record at `raised`; pending: the messages | step 3. The `raised` line may be missing (section 7, the limit) |
| after the acknowledgement commits, before `waiting` is saved | the state: the record at `raised`, with the messages' content; pending: nothing of them | step 3 again, which returns them as `Already` (`messages.go:748`); then `waiting`. The content comes from the record, not from aicrewd |
| at `waiting`, before the answer | the state: the record; the open escalations: the set's | nothing; the brief names the set. The `acknowledged` line may be missing (section 7, the limit) |
| after the answer arrives, before `answered` is saved | the state: the record at `waiting`; the open escalations: not the set's; pending: the answer, at whatever position, or nothing if a turn acknowledged it | a complete read of the open escalations finds the set's gone: `answered`; the next turn carries the section |
| at `answered`, before or during the turn that carries it | the state: the record at `answered`, not carried | the `answered` line may be missing; a turn, started by a pending message or for the set, with the section from the record; a turn that failed carries nothing and the next one does |
| after that turn ran, before the removal | the state: the record, carried | removes the record |
| after the removal, before its log line | the state: no record | nothing: the set is done. The `removed` line may be missing (section 7, the limit) |

Every row reads only the state and aicrewd. None depends on a message
still being in the pending page, none depends on the escalation's id, and
none depends on what a turn read or acknowledged.
A message delivered again after a restart has the same id, already in a
set or already acknowledged, so it is not a new message.

### 5.5 The loop of 2026-11-20, worked through

At 17:42:27 an `action.needed` message arrived with a pull subject needing
`merged` (row A1, before v0.11.5's deferral existed). The turn ran
`verify-delivery`; the shell was denied; it took no step and acknowledged
nothing. Its record: outcome finished, steps 0, denials `Bash`.

- **Then:** 40 more turns on the same message by 17:53, and two more on
  2026-11-25.
- **Under 5.1:** conditions 1 to 4 hold after the first turn, so no
  second turn starts. The launcher raises one escalation, on the pull
  subject's task, `retry`, "the coordinator's turn T on these messages
  acknowledged none of them and took no step; the shell was denied once".
  It then acknowledges the message. The architect answers, for example
  "the delivery check needs the launcher; it needs nothing". The answer's
  turn reads that and ends.
- **The cost:** two turns (0.41 USD and the answer's) instead of 43
  (10.26 USD).

Under today's code, the message would not reach a turn at all: A1's
deferral runs the check in the launcher. The stop is for every other
message a turn cannot act on.

## 6. The increments (criterion 4)

They are listed in order of gain, by the first team's turns. Each is one
task and one pull request.

| # | Increment | Size | Surface | Check |
| --- | --- | --- | --- | --- |
| 1a | **The stop of a repeated turn** (section 5): condition 4 added to "without progress"; after the first such turn, one escalation on the existing route, with the set's identity in its question and its sentence built from the condition that fired, then the set acknowledged and kept under the escalation; release by the answer, which the launcher learns from a complete read of the open escalations, with one turn whose brief carries the set in a section the bound never cuts; the set's record, with the messages' redacted content, in the turn state before the raise, and nothing raised when that write fails; recovery by raising again with the set's key, where `idempotency_conflict` alone means raised already; the record removed once a turn that ran had the section whole; today's waits and hold kept for the two fallbacks | M | ordinary: the launcher only, as a client of the existing escalation and acknowledgement routes; no route, guard, wire or store change | a simulation scenario: a coordinator's turn that cannot act on a message gets one turn and one escalation, and another message still gets its turn; held messages never fill the pending page (more than 100 of them, then an answer, which is read); an answer releases one turn, whose brief carries the set before the messages, also when the answer sits behind more than ten older messages or a turn acknowledged it through `aicrew-agent inbox`; an incomplete read of the open escalations (a refusal, a page that is not one, more pages than one read follows) leaves the set waiting, and several full pages are followed; the section at its bound with the task at its own leaves the brief's last part; a record that is not written raises and acknowledges nothing; a pause during a hold clears the sets; 400 sets answered at once drain over successive turns, each carrying at least one; one read of the open escalations a tick; a turn that acknowledges to wait is not counted; two turns that take steps but acknowledge nothing stop after the second; a real launcher restart, which resumes the session with a new generation, between the raise and the acknowledgement, while more than 100 older messages are pending and the escalation is answered during the downtime: the conflict is read as raised, nothing is raised twice, and the launcher learns of the answer from the open escalations, not from the brief; a stop right after the acknowledgement commits, and the answer's turn still carries the messages' original content from the record; each row of section 5.4's boundary table, stopped there once (a fresh loop on the state that row leaves); any other refusal leaves the set to be raised again; a stuck lifecycle message (a submitted result, L1) is escalated on its envelope's task; eleven fresh, short lifecycle notices: the ten the brief carried form the set and are acknowledged, and the eleventh stays pending and gets its own turn; a message with no task falls back to today's hold |
| 1b | **The acknowledgement records who made it** (section 5.2): an acknowledgement records its actor (a turn, or the launcher) and, for a stuck set, the escalation | S | **sensitive**: the store schema and the acknowledgement route | store and route tests that a launcher's acknowledgement for an escalation reads back as that, and a turn's as a turn's; an acknowledgement without the fields keeps today's meaning |
| 2 | **The turn record for feature 7** (section 7): causes per subject, the board counts, `acknowledged`, `changed_nothing`, and the mechanics log | S | ordinary: the launcher's turn log | unit tests of the record's fields, a batched message among them; the simulation's turn records carry them |
| 3 | **The brief carries what the handoff need not** (section 4): the open escalations and the launcher's handled messages in the brief; the turn command and ROLES.md say not to copy them, and to acknowledge to wait | S | ordinary: the brief and managed guidance; the command guard is not touched | brief tests within the bounds; a simulation coordinator's handoff stays within 4 KiB of sections over a cycle |
| 4 | **Information-only lifecycle messages without a turn** (row L4 only): aicrewd's lifecycle message names its transition in a structured field; the launcher acknowledges the L4 transitions, writes its mechanics log, and starts no turn | M, split into two S | 4a: aicrewd's message and its JSON, **sensitive** (wire protocol); 4b: the launcher, ordinary | 4a: store and route tests that each producer names its transition; 4b: a simulation cycle in which accepts, resumes and finalizes start no coordinator turn, while a decline, a refused claim, a release to READY, any message sent by another coordinator (an offer, an acceptance, a stop request among them), a repository block, a hold and parked events each still start one |
| 6 | **The offer with one task and one worker** (row A7), filed only if feature 7's board causes (an upper bound on A7, section 7) show the turns worth it: the launcher reads the team's READY tasks and free workers, which increment 2 does not, records their counts in the board cause, and takes `step offer` on a board subject when exactly one READY task and one free worker meet T6's conditions (size XS to M, the project granted, the capability), and every other subject of the message is mechanical; otherwise the turn runs | M | ordinary: the launcher, as a client of the existing offer step | a simulation: one task and one worker are offered without a turn; two tasks, two workers, or the board subject batched with a blocked report start the turn; an offer the step refuses (the task no longer READY, the worker no longer free) starts the turn |

There is no increment 5: it was the answer relay, considered and not done
(section 6.1). The numbers of the others are kept, since review comments
on this document name them.

**A review does not prove this design complete.** Each increment's pull
request traces its own rows against the code at that time again, and a
difference corrects the row in that pull request.

None is finer than S. Increment 1a comes first: it bounds what any message
a turn cannot act on can cost, whichever kind it is. Increment 2 must land
before feature 7's run. Increment 3 cuts the cost of every coordinator
turn, since every turn edited the handoff.

### 6.1 Considered and not done

**aicrewd relaying an escalation's answer to the blocked worker.** The
idea was that when an escalation names a blocked member and its attempt,
aicrewd records the answer on the blocked report in the answer's
transaction, as `step answer` does, and the coordinator takes no turn. It
is not done, for two states of ordinary use in which the relay is wrong or
refused:
- **The worker resumed before the answer.** `step answer` requires the
  attempt to be running and blocked (`answer.go:95-97`). A relay under
  that guard would refuse the decision, and one without it would answer a
  report that no longer exists.
- **The worker resumed and blocked again before the answer.** The attempt
  is running and blocked once more, on a different blocker, under the same
  attempt id. The relay would deliver the decision on the first blocker as
  the answer to the second.

Telling these apart needs new behaviour on aicrewd's routes. The gain is
one turn of the first team's 52. That is below the threshold for a
mechanical step: a step forgotten at least once, or a cost on every turn.
So the answer's notice always goes to a turn (L3), and the coordinator's
model decides whether the decision fits the worker's current report.

## 7. What the run of feature 7 records

Each coordinator turn is to be classified from its record alone,
without reading its text. The turn record (`TurnRecord`,
`internal/agent/turns.go`) has today:
- the trigger line;
- the outcome, the steps and the denials;
- the cost;
- the messages the brief carried.

Increment 2 adds:
- **`causes`:** for each message the turn was started for, its kind and
  its rows: for an `action.needed` message one entry **per subject**, with
  the subject's kind, a pull subject's needs, its task and the row of
  section 2.1; for a lifecycle message its transition, once increment 4a
  names it, and its row; for a member's message the row `message`. A
  batched message is one turn with several causes, so a turn counts once,
  under every row among its causes. A board subject's entry carries its
  change and the row "A7 or A8", with `counts_read: false`: the launcher
  reads neither the team's READY tasks nor its free workers, so the number
  of board causes is an upper bound on A7, which is enough to decide
  whether increment 6 is filed; increment 6 adds those reads, and the
  counts with them. A lifecycle message's row comes from its fields alone:
  L10 when its sender is another coordinator in the team's members, L3
  when it carries an answered escalation, L6 when it carries an operator's
  note, and `lifecycle` otherwise until increment 4a names its transition;
  no producer's text is matched. Where the launcher cannot tell rows apart
  the entry names them all (a merge with the open attempts unread is "A1,
  A2, A12 or A13", a pre-push need "A3 or A6", and a lifecycle message
  whose sender's role could not be read "L10 or" its row by the other
  fields), and a message past the brief's ten is marked `unread`, with its
  kind alone. A message that arrived after the turn was admitted and that
  the brief carried is a cause too, after the admitted ones; section 5.1
  compares the admitted messages alone. On the record of a turn that did
  not end, the causes and `steps_before` are what the launcher had saved
  when it stopped, and either may be missing (a limit the scope owner
  accepted);
- **`acknowledged`:** the ids among the causes that aicrewd's pending read
  no longer lists after the turn;
- **`changed_nothing`:** section 5.1's result, with the condition that
  fired and the step counts: the turn's, and the counted turn before's
  whenever that turn was on the same messages and its count is known. An
  unknown count is left out, never written as 0. On a record whose turn
  did not end (found running at a restart), the top-level step count is
  not a measurement, and `changed_nothing` says so: it carries the reason
  "the turn did not end" and no `steps`.

The launcher's **mechanics log** (`logs/mechanics.jsonl`, beside the turn
log) records every message handled without a turn. Each entry is written
**started** before the action and **completed** after it, and a started
entry without a completion is never counted done. The log reports, and
recovery does not read it. A stuck set is recovered from its record in
the turn state (section 5.4). Any other action (a confirm, an offer, an
acknowledgement) is repeated under its own idempotency rules, which the
existing steps keep. An entry has:
- the message ids, their rows by subject, the action (`confirm-delivery`,
  `acknowledge`, `offer`, `escalate`) and its result (`done`, `done
  already`, `refused: CODE`, or `not answered` when the call may have
  committed); the step's key, under which aicrewd keeps its receipt, for
  the calls whose key the launcher chooses (the delivery confirmation and
  the stuck set's raise), and the escalation's id when known. An
  acknowledgement's line carries its message ids and no key: the step
  makes its own;
- for an acknowledgement, whether it was information only (L4) or a stuck
  set, under the set's identity.

So feature 7's classification is a count: model turns by row from the
turn records, and mechanical actions by row from the mechanics log. A
mechanical row that still has a model turn shows as one, and its reason is
recorded in the goal's log.

**The limit: the mechanics log is a diagnostic record, not a ledger.** The
action itself is recorded in aicrewd (the acknowledgement, the
escalation, the step's receipt) and in the turn state. A launcher that
stops between an action and its log line loses that line. So a count read
from the log can be lower than the truth, by the number of such stops.
Where the log and aicrewd's records differ, aicrewd's records decide.
Nothing is added to recover a lost line: nothing reads the log to decide
an action, so a missing line misleads no one and reports nothing false.
