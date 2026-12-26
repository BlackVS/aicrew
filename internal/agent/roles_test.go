package agent

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/store"
)

// The guidance teaches exactly the launcher's operations: every step and
// local step, pending and recover, the inbox's read and acknowledgement, and
// the coordinator's escalation.
// A step added to the launcher, or renamed, fails here until the guidance
// teaches it (pilot G2).
func TestRoleGuidanceTeachesEveryOperation(t *testing.T) {
	want := map[string]bool{"pending": true, "recover": true, "inbox": true, "ack": true, "escalate": true}
	for op := range stepOps {
		want[op] = true
	}
	for op := range localOps {
		want[op] = true
	}
	got := guideOps()
	var missing, extra []string
	for op := range want {
		if !got[op] {
			missing = append(missing, op)
		}
	}
	for op := range got {
		if !want[op] {
			extra = append(extra, op)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("the guidance misses %v and teaches unknown %v", missing, extra)
	}
}

// The rendered guidance names every role, the inbox rule, the digest
// definition and the interim writing rule's canonical source, and each
// example body is JSON.
func TestRoleGuidanceContent(t *testing.T) {
	md := rolesMD()
	for _, s := range []string{"## Coordinator", "## Worker", "## Independent", "## Every member",
		"aicrew-agent session status", "aicrew-agent inbox", "inbox --ack", "at session start and after each step",
		"lowercase hex SHA-256 of the manifest's exact bytes at the pinned commit", "01a0d996-616b",
		"aicrew-agent step offer --body '{", "aicrew-agent step accept --attempt ATTEMPT_ID --task TASK_ID",
		"never use another\ncredential", "The launcher holds your session.", "are refused inside the client",
		managedNote} {
		if !strings.Contains(md, s) {
			t.Errorf("ROLES.md lacks %q", s)
		}
	}
	for op, bodies := range GuidanceBodies() {
		for _, b := range bodies {
			if !json.Valid([]byte(b)) || strings.ContainsAny(b, `'\`) {
				t.Errorf("%s: the example body is not JSON a single-quoted shell argument can hold: %s", op, b)
			}
		}
	}
	if strings.Contains(md, "(below)") || strings.Contains(md, "<<'EOF'") {
		t.Error("ROLES.md points below for the digest, or shows a heredoc")
	}
	// An accepted attempt that cannot proceed is blocked, not declined
	// (1171d): the worker's accept step and the credential rule say so.
	accept, _ := guideStepByOp("accept")
	if !strings.Contains(accept.What, blockAfterAccept) || !strings.Contains(md, "- **Credentials and connections.** "+credentialRule) {
		t.Error("ROLES.md's accept step or credential rule does not teach the block after accepting")
	}
	// Both roles' finalize steps say what the finalize writes on the task's
	// evidence_refs (78c9).
	finalizes := 0
	for _, r := range guideRoles {
		for _, s := range r.Steps {
			if s.Op != "finalize" {
				continue
			}
			finalizes++
			if !strings.Contains(s.What, finalizeEvidence) {
				t.Errorf("the %s's finalize step does not teach the delivery evidence: %s", r.Role, s.What)
			}
			// The worker acknowledges the merge message; the launcher's
			// confirmation comes as its own message (19a4).
			if r.Role == "worker" && !strings.Contains(s.What, workerMergeMessage) {
				t.Errorf("the worker's finalize step does not say what the merge message needs: %s", s.What)
			}
		}
	}
	if finalizes != 2 {
		t.Errorf("%d finalize steps in ROLES.md, want the coordinator's and the worker's", finalizes)
	}
	// Every step that names a result says where its number comes from, never
	// a guess (4d9a): the coordinator's from the submit announcement or
	// `aicrew-agent attempts`, the worker's from the delivery confirmation.
	for _, r := range guideRoles {
		for _, s := range r.Steps {
			if !strings.Contains(s.Body, "result_seq") {
				continue
			}
			want := resultSeqSource
			if r.Role == "worker" {
				want = workerResultSeq
			}
			if !strings.Contains(s.What, want) {
				t.Errorf("the %s's %s step does not say where result_seq comes from: %s", r.Role, s.Op, s.What)
			}
		}
	}
	for _, c := range crewCommands {
		if c.Name == "crew-review" && !strings.Contains(c.Body, resultSeqSource) {
			t.Error("/crew-review does not say where result_seq comes from")
		}
	}
}

// The block after accepting is taught as the work step's own form, and the
// credential rule keeps decline for an offer not yet accepted (1171d).
func TestBlockAfterAccept(t *testing.T) {
	work, _ := guideStepByOp("work")
	if !strings.Contains(blockAfterAccept, "`aicrew-agent step work "+work.Args+"`") ||
		!strings.Contains(blockAfterAccept, "`{\"intent\": \"block\", \"detail\": \"REASON\"}`") {
		t.Errorf("the block step is not in the taught form: %s", blockAfterAccept)
	}
	for _, s := range []string{"block the attempt with " + blockAfterAccept, "Before you accept an offer",
		"an offer you cannot verify is declined", "never work around it", "never weaken TLS verification"} {
		if !strings.Contains(credentialRule, s) {
			t.Errorf("the credential rule lacks %q", s)
		}
	}
}

// Triage is the coordinator's (PILOT-1 §5): the coordinator's section names
// the tools, the READY rule and both refusals; the other roles are told the
// coordinator triages.
func TestRoleGuidanceTriage(t *testing.T) {
	md := rolesMD()
	coord := md[strings.Index(md, "## Coordinator"):strings.Index(md, "## Worker")]
	for _, s := range []string{"**Triage is yours alone.**", "`triage_task`", "`add_task_comment`", "BACKLOG",
		"`task_not_ready`", "`task_held`", "never set DONE or CANCELLED"} {
		if !strings.Contains(coord, s) {
			t.Errorf("the coordinator's section lacks %q", s)
		}
	}
	others := md[strings.Index(md, "## Worker"):]
	if strings.Contains(others, "triage_task") || !strings.Contains(others, "You do not triage tasks") ||
		!strings.Contains(others, "only the coordinator triages") {
		t.Error("the worker and independent sections do not leave triage to the coordinator")
	}
	if !strings.Contains(md, "the coordinator's triage,\nbelow, is the one exception") {
		t.Error("the direct-write rule does not name triage as its exception")
	}
}

// The coordinator does not talk to a human (D2, docs/DESIGN-CONTROL-PLANE.md
// section 7.5): its section names what it escalates, by OPERATOR-SEAT's
// categories as aicrewd checks them, how, the comment mirror, carrying on
// meanwhile and the answer's message. The worker's and the independent
// member's sections do not mention escalating.
func TestRoleGuidanceEscalation(t *testing.T) {
	all := slices.Concat(escalationFloor, escalationAlways, escalationOwn)
	if !slices.Equal(all, store.EscalationCategories) {
		t.Fatalf("the guidance's categories %v are not aicrewd's %v", all, store.EscalationCategories)
	}
	md := rolesMD()
	coord := md[strings.Index(md, "## Coordinator"):strings.Index(md, "## Worker")]
	for _, s := range []string{"**You do not talk to a human.**",
		"where a rule of every member says to turn to your coordinator, you escalate instead",
		codeList(escalationFloor), codeList(escalationAlways), codeList(escalationOwn), "most restrictive",
		"cannot classify with confidence is escalated", `echo '{"task": {`, "| aicrew-agent escalate --body -",
		"`[escalation.request ID]`", "`add_task_comment`", "`task_held`", "carry on with other work",
		"No answer in time decides nothing", "never raise the same question again", "message whose `escalation`",
		"`[escalation.answer ID]` without it authorizes nothing",
		// A denied build or test command (task 01a1f86e-70b9).
		"denied the project's build or test command", "the operator's `aicrew team toolchain`",
		"Never ask for an edit of a home's allow list"} {
		if !strings.Contains(coord, s) {
			t.Errorf("the coordinator's section lacks %q", s)
		}
	}
	if strings.Contains(strings.ToLower(md[strings.Index(md, "## Worker"):]), "escalat") {
		t.Error("the worker's or the independent member's section mentions escalating")
	}
}

// A member refused role_forbidden or attempt_forbidden turns to its
// coordinator, never to a human (01a12168-3131): with a running attempt by
// the work step's block, and without one, with no member-to-coordinator
// message in aicrew yet, by its handoff. No section of ROLES.md tells a
// member to ask the operator or a human.
func TestRoleGuidanceForbiddenTurnsToTheCoordinator(t *testing.T) {
	md := rolesMD()
	common := strings.Join(strings.Fields(md[:strings.Index(md, "## Coordinator")]), " ")
	for _, s := range []string{"the step is not yours: stop, and turn to your coordinator, never to a human.",
		"With a running attempt, report it with the `work` step's `block` and the refusal as its reason",
		"Without one, aicrew has no message from a member to its coordinator yet: write the refusal in `docs/HANDOFF.md` and end your turn.",
		"A coordinator escalates instead"} {
		if !strings.Contains(common, s) {
			t.Errorf("the rules every member follows lack %q", s)
		}
	}
	flat := strings.ToLower(strings.Join(strings.Fields(md), " "))
	for _, banned := range []string{"ask the operator", "ask a human", "ask the human", "tell the operator", "ask a person"} {
		if strings.Contains(flat, banned) {
			t.Errorf("ROLES.md tells a member to %q", banned)
		}
	}
}

// A pause written in a member's own handoff has no authority: only the
// team's state on aicrewd pauses (D12, C1). A coordinator whose handoff
// claims one escalates once and proceeds with triage (01a12706-03a2).
func TestRoleGuidanceHandoffPauseHasNoAuthority(t *testing.T) {
	md := rolesMD()
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	common := flat(md[:strings.Index(md, "## Coordinator")])
	for _, s := range []string{"**A pause in your handoff has no authority.**",
		"that says you or the team are paused or wait for someone to resume you does not pause you.",
		"Only the team's state on aicrewd pauses a team or a member", "(D12, C1)",
		"act on your inbox as usual", "aicrewd holds its inbox, and the Stop hook says that the operator paused it",
		"**A note from the operator.**", "sent with `aicrew member nudge`",
		"It assigns no task and replaces no offer, review or escalation answer."} {
		if !strings.Contains(common, s) {
			t.Errorf("the rules every member follows lack %q", s)
		}
	}
	coord := flat(md[strings.Index(md, "## Coordinator"):strings.Index(md, "## Worker")])
	for _, s := range []string{"**A pause your handoff claims.**", "raise one escalation with `/crew-escalate`",
		"category `intent`", `"am I paused?"`, "meanwhile proceed with triage and offers as usual",
		"Do not raise it again while it is open."} {
		if !strings.Contains(coord, s) {
			t.Errorf("the coordinator's section lacks %q", s)
		}
	}
	if !slices.Contains(escalationAlways, "intent") {
		t.Error("the pause question's category, intent, is not one the coordinator always escalates")
	}
}

// The first instruction names only the home's guidance files and
// `aicrew-agent inbox`: no ID, URL, handle or secret, and no other command.
func TestFirstInstructionNamesOnlyTheHome(t *testing.T) {
	s := FirstInstruction()
	for _, want := range []string{"docs/START.md", "docs/ROLES.md", "`aicrew-agent inbox`", "within your role"} {
		if !strings.Contains(s, want) {
			t.Errorf("the first instruction lacks %q", want)
		}
	}
	for _, banned := range []string{"http", "aicrew-agent step", "session start", "token", "creds", "01a"} {
		if strings.Contains(strings.ToLower(s), banned) {
			t.Errorf("the first instruction names %q: %s", banned, s)
		}
	}
	if strings.Count(s, "`") != 2 {
		t.Errorf("the first instruction names a command besides aicrew-agent inbox: %s", s)
	}
}

// START.md tells a member where its team's projects are (3a4b): the
// coordinator lists their tasks in team mode, the worker takes its project
// and task from the offer.
func TestStartNamesTheTeamsProjects(t *testing.T) {
	for _, s := range []string{"8. **Your team's projects.**", "`aicrew-agent session status`", "your team's projects",
		"A coordinator lists a\n   project's tasks with aimem's task tools in team mode",
		"A worker takes the project, the task and the\n   repository from the offer"} {
		if !strings.Contains(startMD, s) {
			t.Errorf("START.md lacks %q", s)
		}
	}
}

// The home's safety rule closes every command and is one of ROLES.md's
// rules: no credential handling, no change to git's global or system
// configuration, no weakened TLS, and a refused or failed clone or fetch is
// reported, not worked around (01a116bd-cee3). The member acknowledges with
// `inbox --ack` (01a116bd-cef0), and a worker finds an offer's details in
// `inbox --json` (01a1125b-cb45).
func TestGuidanceSafetyAckAndOfferTexts(t *testing.T) {
	for _, want := range []string{"Never read `creds/`", "git's global or system configuration",
		"`http.sslVerify`", "`GIT_SSL_NO_VERIFY`", "a clone or a fetch is refused or fails, stop and report it",
		"never work around it"} {
		if !strings.Contains(credentialRule, want) {
			t.Errorf("the safety rule does not say %q", want)
		}
	}
	md := rolesMD()
	if !strings.Contains(md, "- **Credentials and connections.** "+credentialRule) {
		t.Error("ROLES.md's member rules do not carry the safety rule")
	}
	for _, c := range crewCommands {
		if !strings.Contains(commandMD(c), credentialRule) {
			t.Errorf("/%s does not end with the safety rule", c.Name)
		}
	}

	ack := "`aicrew-agent inbox --ack MESSAGE_ID"
	if !strings.Contains(md, ack) || !strings.Contains(md, "acknowledging is not a `step`") {
		t.Error("ROLES.md's member rules do not name inbox --ack")
	}
	// Waiting is an acknowledgement (01a22f17): the turn command and the
	// coordinator's section say so, so a coordinator that waits is not
	// escalated by the stop of a repeated turn.
	if !strings.Contains(waitByAck, "acknowledge the message: the event wakes you again") {
		t.Errorf("the wait rule changed: %q", waitByAck)
	}
	for _, c := range crewCommands {
		if c.Name == "crew-turn" && !strings.Contains(commandMD(c), "3. Acknowledge what you handled. "+waitByAck) {
			t.Error("/crew-turn does not say to acknowledge a message to wait")
		}
	}
	if !strings.Contains(md, "**Waiting is an acknowledgement.** "+waitByAck) {
		t.Error("the coordinator's section of ROLES.md does not say to acknowledge a message to wait")
	}
	// A coordinator keeps only its own decisions and open questions in its
	// handoff (increment 3): the turn command and its section say so.
	if !strings.Contains(handoffNotBrief, "keep in it only your own decisions and open questions") {
		t.Errorf("the handoff rule changed: %q", handoffNotBrief)
	}
	for _, c := range crewCommands {
		if c.Name == "crew-turn" && !strings.Contains(commandMD(c), "A coordinator: "+handoffNotBrief) {
			t.Error("/crew-turn does not say what a coordinator keeps out of its handoff")
		}
	}
	if !strings.Contains(md, "**Your handoff holds what is yours.** "+handoffNotBrief) {
		t.Error("the coordinator's section of ROLES.md does not say what to keep out of the handoff")
	}
	for _, c := range crewCommands {
		if (c.Name == "crew-accept" || c.Name == "crew-inbox") &&
			(!strings.Contains(c.Body, ack) || !strings.Contains(c.Body, "acknowledging is not a `step`")) {
			t.Errorf("/%s does not name inbox --ack", c.Name)
		}
	}

	var worker guideRole
	for _, r := range guideRoles {
		if r.Heading == sectionWorkerOffer {
			worker = r
		}
	}
	if !strings.Contains(worker.Intro, "An offer's details are in `aicrew-agent inbox --json`") ||
		!strings.Contains(worker.Intro, "only the message's text") {
		t.Errorf("the worker section does not say where an offer's details are: %q", worker.Intro)
	}
	for _, s := range worker.Steps {
		if s.Op == "accept" && !strings.Contains(s.What, "Read its details with `aicrew-agent inbox --json`") {
			t.Errorf("the accept step does not name inbox --json: %q", s.What)
		}
	}
}

// A coordinator reconciles its open attempts before anything else (pilot
// finding 2026-10-11): the first instruction, /crew-start, START.md and the
// coordinator's section of ROLES.md name the file the launcher records them
// in and the command that reads the current list. Only the coordinator's
// section says to.
func TestGuidanceReconcilesOpenAttemptsFirst(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	md := rolesMD()
	coord := flat(md[strings.Index(md, "## Coordinator"):strings.Index(md, "## Worker")])
	for _, s := range []string{"**Reconcile first.**", "`" + OpenAttemptsFile + "`", "`aicrew-agent attempts`",
		"withdraw an offer that can no longer be accepted (stale, expired or declined)",
		"then offer the task again", "An offer made before your session started is stale: never wait on it"} {
		if !strings.Contains(coord, s) {
			t.Errorf("the coordinator's section lacks %q", s)
		}
	}
	if strings.Contains(md[strings.Index(md, "## Worker"):], OpenAttemptsFile) {
		t.Error("the worker's or the independent member's section names the open attempts")
	}
	if s := FirstInstruction(); !strings.Contains(s, "A coordinator first reads "+OpenAttemptsFile+" and reconciles") {
		t.Errorf("the first instruction does not send a coordinator to %s: %s", OpenAttemptsFile, s)
	}
	var start string
	for _, c := range crewCommands {
		if c.Name == "crew-start" {
			start = flat(c.Body)
		}
	}
	if !strings.Contains(start, "If you are the coordinator, read `"+OpenAttemptsFile+"`") ||
		strings.Index(start, OpenAttemptsFile) > strings.Index(start, "Run `aicrew-agent inbox`") {
		t.Errorf("/crew-start does not read %s before the inbox: %s", OpenAttemptsFile, start)
	}
	if s := flat(startMD); !strings.Contains(s, "records the team's open attempts in `"+OpenAttemptsFile+"`") ||
		!strings.Contains(s, `under "Reconcile first"`) {
		t.Errorf("START.md does not name %s", OpenAttemptsFile)
	}
}

// The coordinator checks the open escalations before raising one, and
// never raises a question an open one already asks (pilot finding
// 2026-10-11: the same question was raised twice).
func TestGuidanceChecksOpenEscalationsFirst(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	md := rolesMD()
	coord := flat(md[strings.Index(md, "## Coordinator"):strings.Index(md, "## Worker")])
	if !strings.Contains(coord, "**How to escalate.** First run `aicrew-agent escalations`") ||
		!strings.Contains(coord, "when one already asks your question, do not raise it again") {
		t.Errorf("the coordinator's section does not check the open escalations first: %s", coord)
	}
	var body string
	for _, c := range crewCommands {
		if c.Name == "crew-escalate" {
			body = flat(c.Body)
		}
	}
	check, raise := strings.Index(body, "Run `aicrew-agent escalations`"), strings.Index(body, "Raise it with the step below")
	if check < 0 || raise < 0 || check > raise || !strings.Contains(body, "already asks this question, stop here") {
		t.Errorf("/crew-escalate does not check the open escalations before raising: %s", body)
	}
}

// Every member opens, labels and comments on pull requests with
// `aicrew-agent forge pr` and never with gh or another forge client (pilot
// finding 2026-10-11): ROLES.md says so, /crew-submit opens the pull
// request before submitting it, and /crew-review comments and labels with
// it.
func TestGuidancePullRequestsUseForgePR(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	md := flat(rolesMD())
	every := md[strings.Index(md, "## Every member"):strings.Index(md, "## Coordinator")]
	for _, want := range []string{"**Pull requests.** Open, read, label, comment on and mark ready pull requests with `aicrew-agent forge pr`",
		"`open --title TITLE --body-file FILE [--draft]`", "`label add|remove --pr N LABEL`", "`comment --pr N --body-file FILE`",
		"`ready --pr N`, which drops the draft flag",
		"Never use `gh`, `tea`, `glab` or another forge client"} {
		if !strings.Contains(every, want) {
			t.Errorf("ROLES.md's rules for every member lack %q", want)
		}
	}
	bodies := map[string]string{}
	for _, c := range crewCommands {
		bodies[c.Name] = flat(c.Body)
	}
	submit := bodies["crew-submit"]
	open, step := strings.Index(submit, "`aicrew-agent forge pr open --title TITLE --body-file FILE`"), strings.Index(submit, "work step below with `submit`")
	if open < 0 || step < 0 || open > step || !strings.Contains(submit, "Never use `gh`") ||
		!strings.Contains(submit, "`aicrew-agent forge pr ready --pr N`") {
		t.Errorf("/crew-submit does not open the pull request with forge pr before submitting: %s", submit)
	}
	if !strings.Contains(submit, "run the same command again: it answers with your pull request when that is open already") {
		t.Errorf("/crew-submit does not say what to do after an open without an answer: %s", submit)
	}
	// A member's review carries the one header the gates read, which the
	// review command writes (01a1fa07-5db2): the worker's submit, the
	// coordinator's review and every member's rule say so.
	header := "`" + ReviewHeaderForm + "`"
	for name, text := range map[string]string{"/crew-submit": submit, "/crew-review": bodies["crew-review"], "ROLES.md": every} {
		for _, want := range []string{header, "The gates read no other header, and `comment` refuses a review",
			"`Review: oh-code-review (LEVEL) via CLIENT`", "must be the pull request's head on the forge"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	// The worker's order while gates-green is in its set: its review last,
	// no ready and no submit of its own.
	worker := md[strings.Index(md, "## "+sectionWorkerAttempt):]
	for name, text := range map[string]string{"/crew-submit": submit, "ROLES.md's running attempt": worker} {
		for _, want := range []string{"Post your own review last.", "do not mark the pull request ready and do not submit: " +
			"the launcher does both once your review and the external one are READY at the head and CI is green there"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	// What the worker reads when it submitted anyway (01a206f8-24d0): the
	// guidance quotes the words the answers themselves begin with.
	refused := &Refusal{Code: "attempt_state", Message: "refused."}
	answers := []StepAnswer{submitMeetAnswer(refused, submitMet{inFlight: "req-1"}, "att-1", "L"),
		submitMeetAnswer(refused, submitMet{ref: "L"}, "att-1", "L"), submitMeetAnswer(refused, submitMet{ref: "M"}, "att-1", "L")}
	if answers[0].Status != StepPending || !strings.HasPrefix(answers[0].NextAction, inFlightWords+" ") ||
		answers[1].Status != StepDone || !strings.Contains(answers[1].NextAction, " "+submittedWords+", ") ||
		answers[2].Status != StepRefused || !strings.Contains(answers[2].Error.Message, " "+submittedWords+"; ") {
		t.Errorf("the answers do not begin their facts with the quoted words: %+v", answers)
	}
	for name, text := range map[string]string{"/crew-submit": submit, "ROLES.md's running attempt": worker} {
		for _, want := range []string{"If you submitted anyway, read the step's answer: `pending` with \"" + inFlightWords +
			"\" means the launcher's submit is in flight, so do not submit again; `done` with \"" + submittedWords +
			"\" means the attempt is submitted with your link, and there is nothing to submit; a refusal that says \"" +
			submittedWords + "\" means it is submitted with another result, or this launcher has no record of one."} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	if !strings.Contains(submit, "`aicrew-agent forge pr review --pr N --body-file FILE` posts your own review") ||
		!strings.Contains(every, "`review --pr N --body-file FILE [--head SHA]` for a review") {
		t.Errorf("/crew-submit or ROLES.md does not name the review command: %s", submit)
	}
	review := bodies["crew-review"]
	for _, want := range []string{"`aicrew-agent forge pr review --pr N --head SHA --body-file FILE`", "`aicrew-agent forge pr label add --pr N LABEL`",
		"`aicrew-agent forge pr show --pr N`", "Never use `gh`", "`aicrew-agent forge pr ready --pr N`: it needs no person"} {
		if !strings.Contains(review, want) {
			t.Errorf("/crew-review lacks %q: %s", want, review)
		}
	}
	// No managed text tells a member to run gh.
	all := md + " " + flat(startMD)
	for _, b := range bodies {
		all += " " + b
	}
	for _, bad := range []string{"`gh pr", "`gh api", "`gh issue", "`tea ", "`glab "} {
		if strings.Contains(all, bad) {
			t.Errorf("the managed guidance runs %s", bad)
		}
	}
}

// The section every turn reads tells a member that aimem's unreadable_text
// refusal is a correction to make in the same turn, with the fix the
// refusal names, and that the same text is refused again (01a17698-f6c3).
func TestRoleGuidanceUnreadableTextIsACorrection(t *testing.T) {
	md := rolesMD()
	start := strings.Index(md, "## "+sectionWriting)
	end := start + strings.Index(md[start:], "\n## "+sectionCoordinator)
	if start < 0 || end <= start {
		t.Fatal("ROLES.md has no writing section before the coordinator's")
	}
	writing := strings.Join(strings.Fields(md[start:end]), " ")
	for _, s := range []string{"When aimem refuses a write with `unreadable_text`", "the fix after `Next:`",
		"rewrite that text as it says and send it again in the same turn, as a correction, not a failed write.",
		"Sending the same text again gets the same refusal."} {
		if !strings.Contains(writing, s) {
			t.Errorf("the writing section lacks %q", s)
		}
	}
	for _, kind := range []string{kindCoordinator, kindWorkerOffer, kindWorkerAttempt, kindWorkerReview} {
		if !slices.Contains(kindSections("worker", kind), sectionWriting) {
			t.Errorf("a %s turn does not read the writing section", kind)
		}
	}
}

// ROLES.md teaches every member the internal review: recorded on the task
// with add_task_review, never on the forge by a role holder who is not the
// author (task 01a2607b-34e1).
func TestRoleGuidanceInternalReviews(t *testing.T) {
	md := rolesMD()
	for _, want := range []string{"- **Internal reviews.** ", "aimem's `add_task_review`", "`attempt_id`", "`idempotency_key`",
		"full head SHA", "never post it on the forge", "`list_task_reviews`"} {
		if !strings.Contains(md, want) {
			t.Errorf("ROLES.md lacks %q", want)
		}
	}
}
