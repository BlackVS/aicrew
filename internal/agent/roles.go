package agent

import (
	"fmt"
	"strings"
)

// The role guidance (pilot G2): the managed docs/ROLES.md of an agent home.
// It teaches each role's transitions as `aicrew-agent step` commands with
// their bodies, and the inbox rule. Its steps and example bodies are data
// here, so tests keep them in step with the launcher's operations and with
// aicrewd's body for each route.

// guideStep is one command the guidance teaches.
type guideStep struct {
	Op   string // the launcher's operation
	Args string // the command's arguments besides the body
	Body string // an example body, JSON; "" for none
	What string // when and why, one or two sentences
}

// guideRole is one section of a role's guidance in ROLES.md, under its
// Heading: a turn kind's (turnkinds.go). A role may have several.
type guideRole struct {
	Role    string
	Heading string
	Intro   string
	Steps   []guideStep
}

// offerExample is an offer's body; the worker's accept, and an independent
// claim, reuse its pin.
const offerExample = `{"worker_agent_id": "WORKER_AGENT_ID",
 "task": {"hub_id": "HUB_ID", "project_id": "PROJECT_ID", "task_id": "TASK_ID"},
 "expected_revision": 7,
 "repository": {"kind": "REPO_KIND", "url": "REPO_URL", "access": "write",
  "default_branch": "DEFAULT_BRANCH", "base_commit": "BASE_COMMIT", "branch": "work/TASK_ID"},
 "process": {"repo": "PROCESS_REPO", "commit": "PROCESS_COMMIT", "manifest": "PROCESS_MANIFEST"},
 "instruction_digest": "sha256:DIGEST", "expires_at": "2026-10-03T12:00:00Z"}`

const claimExample = `{"task": {"hub_id": "HUB_ID", "project_id": "PROJECT_ID", "task_id": "TASK_ID"},
 "expected_revision": 7,
 "repository": {"kind": "REPO_KIND", "url": "REPO_URL", "access": "write",
  "default_branch": "DEFAULT_BRANCH", "base_commit": "BASE_COMMIT", "branch": "work/TASK_ID"},
 "process": {"repo": "PROCESS_REPO", "commit": "PROCESS_COMMIT", "manifest": "PROCESS_MANIFEST"},
 "instruction_digest": "sha256:DIGEST"}`

// escalationExample is an escalation's body: the request's fields
// (docs/DESIGN-CONTROL-PLANE.md, section 7.5). It holds no single quote or
// backslash, so the guidance passes it to echo as it is.
const escalationExample = `{"task": {"hub_id": "HUB_ID", "project_id": "PROJECT_ID", "task_id": "TASK_ID"},
 "attempt_id": "ATTEMPT_ID", "category": "scope",
 "question": "Criterion 2 asks for a flag the parser has no place for. Add the flag, or amend the criterion?",
 "context": "The worker found that the parser reads its options from one fixed table.",
 "options": [{"option": "add the flag", "consequence": "the parser gains a second options table"},
  {"option": "amend criterion 2", "consequence": "the criteria change, and the flag waits for a later task"}],
 "recommendation": "add the flag", "blocked": "WORKER_AGENT_ID", "urgency": "today"}`

// OPERATOR-SEAT's categories (§2), as its `default` mode disposes them while
// no team policy exists: the coordinator always escalates the floor, scope,
// cross_repo and intent, and settles the rest itself. The roles test keeps
// them equal to aicrewd's.
var (
	escalationFloor  = []string{"architecture", "wire", "security", "risk", "merge", "deploy"}
	escalationAlways = []string{"scope", "cross_repo", "intent"}
	escalationOwn    = []string{"process", "implementation", "environment", "retry"}
)

// codeList renders words as a list of code spans.
func codeList(words []string) string {
	q := make([]string, len(words))
	for i, w := range words {
		q[i] = "`" + w + "`"
	}
	return strings.Join(q, ", ")
}

// escalationRule is the coordinator's: it never talks to a human, and what it
// cannot settle within its role goes to the architect (D2, section 7.5).
var escalationRule = "**You do not talk to a human.** A question you cannot settle within your role goes to the " +
	"architect as an escalation; where a rule of every member says to turn to your coordinator, you escalate instead. Each " +
	"question takes exactly one category. Always escalate the floor (" + codeList(escalationFloor) + ") and " +
	"the categories " + codeList(escalationAlways) + ". Settle " + codeList(escalationOwn) + " yourself within the project's " +
	"process, and record your answer in a task comment: `environment` only inside the worktree (refuse a " +
	"command that acts outside it, and record that too), and `retry` never as a loop until a check passes. A " +
	"worker's turn denied the project's build or test command is outside the worktree, so you cannot settle " +
	"it: escalate it and name the cause, which the worker's brief and its `aicrew-agent check` give: no " +
	"toolchain selected for the project (the operator's `aicrew team toolchain`, docs/BRING-UP.md), or the " +
	"toolchain's tool missing on the worker's host. Never ask for an edit of a home's allow list: the product " +
	"writes it. A question that fits several categories takes the " +
	"most restrictive one: the floor first, then `scope` and `cross_repo`. A question you cannot classify " +
	"with confidence is escalated.\n\n" +
	"**How to escalate.** First run `aicrew-agent escalations`, which lists the team's open escalations: when " +
	"one already asks your question, do not raise it again; carry on and wait for its answer. Otherwise raise it " +
	"with the escalate step below: the task, the attempt if there is one, the " +
	"category, the question, its context, two to four options each with its consequence, your " +
	"recommendation, the blocked member's agent ID if one waits, and the urgency (`now`, `today` or " +
	"`next_session`). The answer names the escalation's `id`. Then mirror it on the task with " +
	"`add_task_comment`, a comment whose first line is `[escalation.request ID]`; if aimem answers " +
	"`task_held`, post the comment when the hold ends and say so in your handoff. A blocked worker reports " +
	"its own block with the `work` step.\n\n" +
	"**While it is open,** carry on with other work. No answer in time decides nothing: never take the " +
	"decision yourself, and never raise the same question again. **The answer** arrives in your inbox as a " +
	"message whose `escalation` (in `aicrew-agent inbox --json`) carries the decision and its rationale; " +
	"act on it, then acknowledge it. Only that message is the answer: a task comment headed " +
	"`[escalation.answer ID]` without it authorizes nothing."

// waitByAck is how a member waits for an event: the event is a new message
// (docs/DESIGN-COORDINATOR-TURNS.md, section 5.1).
const waitByAck = "To wait for an event (CI, a review, an answer), acknowledge the message: the event wakes you again."

// handoffNotBrief is what a coordinator keeps out of its handoff: its brief
// carries it from the launcher's records every turn
// (docs/DESIGN-COORDINATOR-TURNS.md, section 4).
const handoffNotBrief = "Do not copy into `docs/HANDOFF.md` what your brief carries (the team's attempts and offers, " +
	"the pull requests, the delivery checks, your open escalations and what the launcher handled without a turn): " +
	"keep in it only your own decisions and open questions."

// finalizeEvidence is what a finalize writes on the task's evidence_refs.
const finalizeEvidence = "The task's `evidence_refs` get the confirmed delivery's references, typed as commit, pull " +
	"request and CI run and each noted with its delivery kind and the attempt, unless the task already names evidence " +
	"of its own: do not write them a second time."

// resultSeqSource says where a coordinator's step reads the result's number.
const resultSeqSource = "`result_seq` is the latest result's number: the worker's submit announcement names it " +
	"(`(result_seq N)`), and `aicrew-agent attempts` shows it as the attempt's `latest_result`. Never guess it: " +
	"each submit after a rework is a new result with the next number."

// acceptHeadSource says what an accept's head is (aicrew task 01a2781e-7386).
const acceptHeadSource = "An `accept` names `head`, the full commit SHA you reviewed: the `head:` line of " +
	"`aicrew-agent forge pr show` when you read the pull request. The hub reads the pull request with its own identity " +
	"and refuses the accept when its head is another one: then read it again, review the new head and accept naming it. " +
	"A `rework` names no head."

// workerResultSeq says where a worker's finalize reads the result's number.
const workerResultSeq = "`result_seq` is the number in the coordinator's \"confirmed the delivery of result N\" message; " +
	"never guess it."

var guideRoles = []guideRole{
	{Role: "coordinator", Heading: sectionCoordinator, Intro: "You plan the team's work: you offer tasks to workers, review their results, and " +
		"finalize them once their delivery is confirmed.\n\n" +
		"**Waiting is an acknowledgement.** " + waitByAck + " A turn that leaves its messages unacknowledged " +
		"and changes nothing gets no second turn on them: the launcher escalates them once, acknowledges them, " +
		"and gives them one turn with the answer.\n\n" +
		"**Your handoff holds what is yours.** " + handoffNotBrief + "\n\n" +
		"**Triage is yours alone.** With aimem's `triage_task`, move a task of the team's projects between BACKLOG " +
		"and READY and set its `next_action`; comment on it with `add_task_comment`. A task must be READY before " +
		"you offer it: an offer of any other task is refused with `task_not_ready`, so assess it, triage it to READY, " +
		"then offer it. Never triage a task under a hold (aimem answers `task_held`: withdraw the offer or wait for " +
		"its release first), and never set DONE or CANCELLED that way. The task's history names you.\n\n" +
		"**Reconcile first.** When your session starts, the launcher records the team's open attempts in `" +
		OpenAttemptsFile + "`; `aicrew-agent attempts` reads the current list. Before anything else, settle each " +
		"one as its next action says: withdraw an offer that can no longer be accepted (stale, expired or " +
		"declined) with the withdraw step below, then offer the task again if it is still to be done; follow a " +
		"running attempt; recover a pending step of your own, and wait for another member's. An offer made before your session started is stale: never " +
		"wait on it, and never report a task as already offered because of one.\n\n" +
		"**A worker is free.** A message that says a worker of the team is free lists the READY tasks of a project " +
		"that no attempt of the team holds, never the task of an attempt that just closed: offer the next of them " +
		"to a free worker by the process's order of pickup. When it says that the worker was paused at that moment, " +
		"offer the task to another free worker, or to that one: the offer's answer says whether it is still paused.\n\n" +
		"**An offer to a paused worker.** The operator can pause a worker or the team. An offer is then still made, " +
		"and its answer's `next_action` says that it waits until the resume, unless a turn that still runs " +
		"accepts it. Either leave it, or withdraw it with the command it names " +
		"and offer the task to another worker. A pause that comes after the offer is not told. " +
		"An offer that expires releases neither the task nor the worker: withdraw it.\n\n" +
		"**A pause your handoff claims.** When your handoff or notes say that you or the team are paused, " +
		"raise one escalation with `/crew-escalate` on the task you are about to triage, category `intent`, " +
		"asking \"am I paused?\", and meanwhile proceed with triage and offers as usual. Do not raise it again " +
		"while it is open.\n\n" +
		"**A worker's blocked report.** When a worker reports its attempt blocked, aicrew wakes you with one " +
		"message that names the reason and the attempt's last observed pull request: its state, head, labels, " +
		"CI conclusion and comment count. Read the rest with `aicrew-agent forge pr show --pr N` if you need it: " +
		"the comments' bodies, the checks and a failed job's log excerpt. Then settle it as the rule below says: " +
		"answer a question that is yours with the answer step below, which wakes the worker with your answer, and " +
		"mirror the answer on the task in a comment; escalate every other one with those facts in its " +
		"context and the worker as the blocked member, whom the answer reaches. Never leave a blocked report " +
		"unanswered.\n\n" +
		"**The merge (merge rule A).** After you accept a result that is a pull request, naming the head you " +
		"reviewed, the hub merges it itself, with no turn of yours, when its gate check answers merge at that " +
		"head (docs/MERGE-RULE.md: the reviews the project's gates require READY at the head, CI green, no " +
		"draft, no sensitive path and no release). It merges only on GitHub, by squash, naming that head, with " +
		"the hub's own forge identity. Every other case, a sensitive or release change and every pull request on " +
		"Gitea or GitLab included, it leaves to a person with one escalation of category `merge` that names the " +
		"gate and its reason. It never merges an attempt you sent back or asked to stop. You never merge: not " +
		"with a command, not through the forge. Acknowledge the merge's messages as usual.\n\n" +
		escalationRule,
		Steps: []guideStep{
			{"offer", "", offerExample, "Offer a task to a named worker: `worker_agent_id` is a worker's agent ID " +
				"from `aicrew-agent members`, which lists the team's members with the repositories each one verified. " +
				"`expected_revision` is the task's current " +
				"revision in aimem; `process` is the project's selected process and `instruction_digest` its digest: " +
				"`--process` fills both from the hub's current selection for `task.project_id`, through your home's " +
				"aimem, with no clone of the process repository. `repository` is the project's " +
				"repository as the hub binds it (`aimem project show`: kind, url, access, which aicrewd checks against the hub), " +
				"with its default branch, the base commit and the attempt's branch; `--repository REPO_URL` fills the URL, " +
				"default branch and base commit from the forge with your own credential. The launcher reads the task's " +
				"dependencies itself and refuses an offer while any is not DONE."},
			{"withdraw", "--attempt ATTEMPT_ID --task TASK_ID", "", "Release an offer that was declined, expired or is no " +
				"longer wanted, before it was accepted."},
			{"review", "--attempt ATTEMPT_ID", `{"result_seq": 1, "decision": "accept", "head": "HEAD_SHA"}`, "Decide on the worker's latest " +
				"submitted result: `accept`, or `rework` to send it back. " + resultSeqSource + " " + acceptHeadSource},
			{"confirm-delivery", "--attempt ATTEMPT_ID", `{"result_seq": 1, "evidence": [` +
				`{"kind": "reviewed_head", "ref": "REVIEW_URL"}, {"kind": "human_merge", "ref": "MERGE_COMMIT_URL"}, ` +
				`{"kind": "post_merge_ci", "ref": "CI_RUN_URL"}]}`, "Your launcher takes this step itself after the " +
				"accepted result was merged, by the launcher itself or by a person: it runs the delivery check (the verify-delivery skill's script) " +
				"with the home's forge credential, waits while CI on the merge commit runs, and records the evidence " +
				"the check returns. You do not run the check; your turn cannot. When the brief says the launcher's " +
				"check is not confirmed, escalate with its reason and acknowledge the attempt's messages. " +
				resultSeqSource},
			{"finalize", "--attempt ATTEMPT_ID --task TASK_ID", `{"result_seq": 1}`, "Finalize the accepted, delivered " +
				"result as DONE, if the worker has not. " + resultSeqSource + " " + finalizeEvidence},
			{"answer", "--attempt ATTEMPT_ID", `{"text": "Retry with the cache cleared: the runner disk was full."}`,
				"Answer a worker's blocked report whose question is yours (see \"A worker's blocked report\" above). " +
					"aicrew wakes the worker with the answer. Only the team's coordinator may, and only while the " +
					"attempt is blocked."},
			{"stop", "--attempt ATTEMPT_ID", `{"reason": "Priorities changed; the parser work waits."}`, "Ask the " +
				"worker to stop a running attempt. The worker confirms and releases the task."},
			{"escalate", "", escalationExample, "Raise a question you cannot settle to the architect, as the " +
				"coordinator's \"How to escalate\" in `docs/ROLES.md` says. Only the team's coordinator may."},
		}},
	{Role: "worker", Heading: sectionWorkerOffer, Intro: "You take the tasks offered to you: you accept or decline " +
		"them, do the work in your own worktree, submit the result, and finalize it once its delivery is confirmed. " +
		"You do not triage tasks: the coordinator does. This section is for a turn without a running attempt. " +
		"An offer's details are in `aicrew-agent inbox --json`, in its message's " +
		"`offer`: the repository's kind, URL, branch and base commit, the process pin's repository, commit " +
		"and manifest, the instruction digest and the expiry. The plain `aicrew-agent inbox` shows only the " +
		"message's text.",
		Steps: []guideStep{
			{"accept", "--attempt ATTEMPT_ID --task TASK_ID", `{"instruction_digest": "sha256:DIGEST"}`, "Accept an " +
				"offer from your inbox. Read its details with `aicrew-agent inbox --json`. Compute the digest " +
				"yourself with `aicrew-agent digest` from the pin the offer names (see \"The instruction digest\" " +
				"above); it must " +
				"equal the offer's. Then start your worktree in the offer's `repository`: its `base_commit` on its `branch`. " +
				"If the worktree cannot be made, decline is refused once you accepted: block the attempt with " +
				blockAfterAccept + ", the failure as the reason."},
			{"decline", "--attempt ATTEMPT_ID", "", "Decline an offer you cannot take, for example when the pinned " +
				"process or its required skills are not available to you."},
		}},
	{Role: "worker", Heading: sectionWorkerAttempt, Intro: "A turn of your running attempt: go on from the Next of " +
		"the CURRENT ATTEMPT section in your brief, in the attempt's worktree, until you submit the result or block. " +
		"The loop gives you another turn after this one while the attempt is in work.",
		Steps: []guideStep{
			{"work", "--attempt ATTEMPT_ID --task TASK_ID", `{"intent": "submit", "detail": "RESULT_URL"}`, "Report " +
				"progress: `submit` with the result's link (a pull request), `block` with the reason as `detail`, " +
				"or `resume` after a block or a rework decision. " + submitOrder + " The coordinator's answer to " +
				"a block arrives in your inbox as an `action.needed` message: act on it, then `resume`."},
			{"finalize", "--attempt ATTEMPT_ID --task TASK_ID", `{"result_seq": 1}`, "Finalize your accepted result " +
				"as DONE once the coordinator confirmed its delivery. " + workerMergeMessage + " " + workerResultSeq + " " + finalizeEvidence},
			{"confirm-stop", "--attempt ATTEMPT_ID", "", "Confirm that you stopped, after the coordinator asked."},
			{"release", "--attempt ATTEMPT_ID --task TASK_ID", `{"target": "BLOCKED", "blocker": "Waiting on the schema decision."}`,
				"After confirming a stop, release the task: `READY`, or `BLOCKED` with a blocker."},
		}},
	{Role: "worker", Heading: sectionWorkerReview, Intro: reviewResultRule},
	{Role: "independent", Heading: sectionIndependent, Intro: "You choose your own tasks in the team's projects: you claim one, then work and " +
		"finalize it as a worker does. A coordinator reviews and confirms its delivery. Claim only READY tasks: " +
		"only the coordinator triages, and a claim of any other task is refused with `task_not_ready`, which " +
		"aicrewd reports to the coordinator.",
		Steps: []guideStep{
			{"claim", "", claimExample, "Claim a task for yourself, with the project's selected process and " +
				"its digest (see \"The instruction digest\" above). aimem checks the task's dependencies when it " +
				"takes the claim and refuses it while any is not DONE; read them first to avoid a refused claim."},
		}},
}

// commonSteps are every member's.
var commonSteps = []guideStep{
	{"inbox", "", "", "Read your oldest unacknowledged messages. `aicrew-agent inbox --ack ID,ID` acknowledges " +
		"the ones you handled."},
	{"pending", "", "", "List the steps your launcher recorded and has not settled."},
	{"recover", "", "", "Finish the recorded steps after a failure or a restart."},
}

// workerMergeMessage is what a worker does with the message that its pull
// request was merged: the coordinator's launcher checks the delivery, and
// its confirmation is a message of its own.
const workerMergeMessage = "A message that your pull request was merged needs no step from you: acknowledge it. " +
	"The coordinator's launcher checks the delivery, and its confirmation comes as its own message."

// guideOps are the operations the guidance teaches: inbox and ack through
// `aicrew-agent inbox`, the rest through `aicrew-agent step`.
func guideOps() map[string]bool {
	ops := map[string]bool{"ack": true}
	for _, s := range commonSteps {
		ops[s.Op] = true
	}
	for _, r := range guideRoles {
		for _, s := range r.Steps {
			ops[s.Op] = true
		}
	}
	return ops
}

// GuidanceBodies are the example bodies the role guidance shows, by the
// launcher's operation; aicrewd's tests decode each into its route's body.
func GuidanceBodies() map[string][]string {
	out := map[string][]string{}
	for _, r := range guideRoles {
		for _, s := range r.Steps {
			if s.Body != "" {
				out[s.Op] = append(out[s.Op], s.Body)
			}
		}
	}
	return out
}

func stepLine(s guideStep) string {
	if s.Op == "escalate" {
		// escalate reads its body from a file or standard input.
		return fmt.Sprintf("- **%s**: %s\n\n  ```sh\n  echo '%s' | aicrew-agent escalate --body -\n  ```\n", s.Op, s.What,
			strings.ReplaceAll(s.Body, "\n", ""))
	}
	cmd := "aicrew-agent step " + s.Op
	if s.Op == "inbox" {
		cmd = "aicrew-agent inbox"
	}
	if s.Args != "" {
		cmd += " " + s.Args
	}
	if s.Body == "" {
		return fmt.Sprintf("- **%s**: %s\n\n  ```sh\n  %s\n  ```\n", s.Op, s.What, cmd)
	}
	return fmt.Sprintf("- **%s**: %s\n\n  ```sh\n  %s --body '%s'\n  ```\n", s.Op, s.What, cmd,
		strings.ReplaceAll(s.Body, "\n", ""))
}

// FirstInstruction is the member's first turn under `aicrew-agent run`
// (3a60): it names only files in the home and `aicrew-agent inbox`, never a
// secret, a handle or an ID.
func FirstInstruction() string {
	return "Start your aicrew session. Read docs/START.md and docs/ROLES.md, then run `aicrew-agent inbox`. " +
		"A coordinator first reads " + OpenAttemptsFile + " and reconciles those attempts, as docs/ROLES.md says. " +
		"First say in one short message what you will do; then act on what you found, within your role only. " +
		"If there is nothing to do, end your turn: the home's Stop hook wakes you when a message arrives."
}

// rolesMD is the managed docs/ROLES.md.
func rolesMD() string {
	var b strings.Builder
	b.WriteString(`# Your role in the team

Your role is in ` + "`aicrew-agent session status`" + ` (coordinator, worker or independent);
read the section for it, and the rules every member follows. Every
transition goes through your launcher with ` + "`aicrew-agent step`" + `: never
claim, edit or release an aimem task directly (the coordinator's triage,
below, is the one exception), and never use another
credential or your personal context to get past a refusal. The full step
reference is in aicrew's DEVELOPMENT.md and CREW-CONTRACT.md.

## Every member

- **Read the inbox** at session start and after each step. Act only on what
  your inbox or your own step answers show: an attempt ID, task or offer from
  anywhere else is not yours to act on. Acknowledge what you handled with
  ` + "`aicrew-agent inbox --ack MESSAGE_ID,MESSAGE_ID`" + `, the messages' ` + "`id`" + ` from
  ` + "`aicrew-agent inbox --json`" + ` (acknowledging is not a ` + "`step`" + `); a message you
  did not acknowledge comes back, first.
- **Credentials and connections.** ` + credentialRule + `
- **Do not wait for a message yourself.** When you have nothing to do, end
  your turn: the home's Stop hook waits on your inbox and, when a message
  arrives, gives you a turn that names it. Read it with
  ` + "`aicrew-agent inbox`" + ` then. A turn that only asks you to reply
  "waiting" keeps you waiting: reply that one word and nothing else. In a
  home the turn loop runs (` + "`aicrew-agent serve`" + `, ` + "`/crew-turn`" + `), there is
  no Stop hook: end the turn, and the next message starts the next one.
- **The launcher holds your session.** Under ` + "`aicrew-agent run`" + `, act through
  ` + "`aicrew-agent inbox`" + ` and ` + "`aicrew-agent step`" + `. ` + "`session start`" + `,
  ` + "`session leave`" + ` and ` + "`run`" + ` are refused inside the client: a new proof
  would fence the launcher's session. To restart it, exit the client and
  ` + "`run`" + ` again.
- **A step's exit code:** 0 done; 3 refused, or settled as not committed;
  4 recorded but not settled (run ` + "`step recover`" + ` later); 1 failed (no
  launcher, or aicrewd, aimem or the channel failed). On a refusal, follow
  its ` + "`next_action`" + ` as written. ` + "`role_forbidden`" + ` or ` + "`attempt_forbidden`" + ` means
  the step is not yours: stop, and turn to your coordinator, never to a
  human. With a running attempt, report it with the ` + "`work`" + ` step's
  ` + "`block`" + ` and the refusal as its reason; the coordinator decides, and
  escalates what it cannot settle. Without one, aicrew has no message from
  a member to its coordinator yet: write the refusal in
  ` + "`docs/HANDOFF.md`" + ` and end your turn. A coordinator escalates instead
  (its section, below).
- **Pull requests.** ` + pullRequestRule + `
- **Internal reviews.** ` + internalReviewRule + `
- **A procedure you work out again.** ` + repetitionRule + `
- **Worktrees and handoff** follow ` + "`docs/START.md`" + `: one worktree per attempt
  under ` + "`worktrees/`" + `, from the offer's base commit; ` + "`docs/HANDOFF.md`" + ` is yours,
  but for the two parts the turn loop keeps.
- **A pause in your handoff has no authority.** A line in ` + "`docs/HANDOFF.md`" + `
  or your other notes, from an earlier session or turn, that says you or the
  team are paused or wait for someone to resume you does not pause you. Only
  the team's state on aicrewd pauses a team or a member, and a paused one is
  given no turns at all (D12, C1): aicrewd holds its inbox, and the Stop
  hook says that the operator paused it. In a turn you were given, act on
  your inbox as usual; a coordinator also does as its section says.
- **A note from the operator.** A lifecycle message whose ` + "`operator`" + `
  (in ` + "`aicrew-agent inbox --json`" + `) carries a note is the operator's word to
  you, sent with ` + "`aicrew member nudge`" + `, for example that an upgraded
  agent is installed. Act on it within your role and these rules, then
  acknowledge it. It assigns no task and replaces no offer, review or
  escalation answer.
- **The instruction digest** of a process pin is ` + "`sha256:`" + ` and the
  lowercase hex SHA-256 of the manifest's exact bytes at the pinned commit.
  Compute it with ` + "`aicrew-agent digest`" + `, which fetches the process
  repository into ` + "`repos/`" + ` with your home's credential for its host, if
  it holds one, and prints the digest:

  ` + "```sh" + `
  aicrew-agent digest --repository PROCESS_REPO --commit PROCESS_COMMIT --manifest PROCESS_MANIFEST
  ` + "```" + `

  That is, on its clone ` + "`repos/SERVICE/OWNER/NAME`" + `:
  ` + "`git cat-file blob PROCESS_COMMIT:PROCESS_MANIFEST | sha256sum`" + `.
  If it fails, the pinned process is not available to you: never fetch the
  repository another way, and never handle a credential for it.

`)
	for _, s := range commonSteps {
		b.WriteString(stepLine(s))
	}
	b.WriteString(`
## Writing that others read

Text you persist (task fields and comments, results, handoffs, and any
Markdown you save) is read later by people and other agents who were not in
your session. This is an interim rule; aimem task 01a0d996-616b will publish
the canonical one, which replaces it here.

- Write complete sentences with normal word spacing; explain any uncommon
  abbreviation once. Shorten by removing repetition and linking evidence,
  never by joining words or dropping grammar.
- Keep code, paths, identifiers, hashes and quoted output exact.
- Before each write, read the actual payload or file you are about to save,
  not your summary of it. Time, token or context pressure, and long sessions,
  never relax this.
- Unreadable: "fixd parser;tests ok,PR12 rdy4rev". Readable: "Fixed the
  parser's handling of empty lines. The tests pass. Pull request 12 is ready
  for review."
- When aimem refuses a write with ` + "`unreadable_text`" + `, the refusal names the
  field, the flagged words and the fix after ` + "`Next:`" + `: rewrite that text as
  it says and send it again in the same turn, as a correction, not a failed
  write. Sending the same text again gets the same refusal.
`)
	for _, r := range guideRoles {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n", r.Heading, r.Intro)
		for _, s := range r.Steps {
			b.WriteString(stepLine(s))
		}
	}
	b.WriteString("\n" + managedNote)
	return b.String()
}
