package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Managed Claude Code commands (ef73): `join` writes the team's recurring
// instructions into the home as slash commands, so a member never needs a
// typed prompt. Every role's commands are in every home, as every role's
// section is in ROLES.md: a member's role can change, and a refresh does not
// ask aicrewd. A role's command checks the member's role first. The steps a
// command teaches are rendered from the same data as ROLES.md (roles.go), so
// the two cannot disagree.

// crewCommand is one managed command.
type crewCommand struct {
	Name string // the command, without its slash; always crew-…
	Role string // the role it is for; "" for every member
	Desc string // the one-line description the client lists
	Hint string // the argument hint, if it takes one
	Body string // what to do, in Markdown
	Ops  []string
}

// crewCommands are the managed commands, in the order the client lists them.
var crewCommands = []crewCommand{
	{Name: "crew-start", Desc: "Start your aicrew session: read the home guidance and your inbox, then act within your role",
		Body: "Start your aicrew session.\n\n" +
			"1. Read `docs/START.md` and `docs/ROLES.md`.\n" +
			"2. Run `aicrew-agent session status`: it names your role and your team's projects.\n" +
			"3. If you are the coordinator, read `" + OpenAttemptsFile + "`, the team's open attempts at this " +
			"session's start, and reconcile them first, as `docs/ROLES.md` says under \"Reconcile first\".\n" +
			"4. Run `aicrew-agent inbox`.\n" +
			"5. Say in one short message what you will do; then act on what you found, within your role only.\n" +
			"6. If there is nothing to do, end your turn: the home's Stop hook wakes you when a message arrives.\n\n" +
			"Never run `aicrew-agent session start`, `session leave` or `run` here: the launcher holds this " +
			"home's session, and they are refused inside the client.",
		Ops: []string{"inbox"}},
	{Name: "crew-turn", Hint: "<brief>",
		Desc: "One headless turn of your aicrew session: read the brief and your notes, act within your role, update your handoff, end",
		Body: "The turn loop (`aicrew-agent serve`) started this turn, a fresh conversation, with the brief below: " +
			"your attempt's state on its first line, who and where you are, the frozen task, what started the turn " +
			"with the messages' content, a coordinator's team, open escalations and what the launcher handled, the " +
			"pull requests as last observed, a worker's handoff and the attempt's ledger, and where to fetch more. Nobody answers a question during a turn, and nothing reaches you " +
			"until it ends.\n\n" +
			"$ARGUMENTS\n\n" +
			"1. Read `docs/HANDOFF.md` and your own notes. Read no managed doc in full: the brief names the " +
			"sections of `docs/ROLES.md` for this turn's kind; read those when the brief does not settle what " +
			"to do.\n" +
			"2. Act on the brief within your role, as those sections say: it holds your status and the messages, " +
			"so read `aicrew-agent inbox` only for what it cut, and `aicrew-agent session status` only when it " +
			"says to. If you are the coordinator, read the board for the tasks the messages name. A worker with " +
			"a running attempt goes on with its work: the loop gives it another turn after this one, until it " +
			"submits or blocks.\n" +
			"3. Acknowledge what you handled. " + waitByAck + "\n" +
			"4. Update `docs/HANDOFF.md` with what you did and what comes next: the next turn starts from it and " +
			"a new brief, with nothing of this conversation. A worker with an attempt keeps the four parts of its " +
			"CURRENT ATTEMPT section current (Done, Decisions, Next, Open questions); two turns in a row that " +
			"make no step and leave them unchanged stall the attempt. The section's heading and first line and " +
			"the Archive are the turn loop's. A coordinator: " + handoffNotBrief + "\n" +
			"5. End the turn. Never wait inside it: no sleep, no polling, no background watch. The next " +
			"message starts the next turn.\n\n" +
			"A procedure you work out again is not automated in the turn: propose it as `docs/ROLES.md` says " +
			"under \"" + sectionEveryMember + "\" (a worker under Open questions in its handoff and in its pull " +
			"request's body, a coordinator in an `[automate]` task comment), and go on by hand.\n\n" +
			"A turn runs without prompts, under an allow list: git, `aicrew-agent`, edits in `worktrees/` and of " +
			"`docs/HANDOFF.md`, and the project's build and test commands only when the operator selected a " +
			"toolchain for the project: your brief's task section says whether one is, and which command it " +
			"admits. Run each command alone, in one Bash " +
			"call, from the home: no `cd`, `&&`, `;`, pipe or redirection, since a compound command is judged as " +
			"a whole and denied. The one exception is a selected toolchain's commands, which run in your " +
			"attempt's worktree as `cd worktrees/NAME && COMMAND`: " +
			"one `cd` into your own worktree, then one such command, nothing more. Use the Bash tool, not PowerShell. Read files with the Read tool and change them " +
			"with the Edit tool, never with the shell. When a call is denied, run what you need again alone as " +
			"these steps say; never work around a denial, and report one you cannot avoid in the handoff.\n\n" +
			"Never run `aicrew-agent session start`, `session leave`, `run` or `serve` here: the loop holds this " +
			"home's session.",
		Ops: []string{"inbox"}},
	{Name: "crew-inbox", Desc: "Read your aicrew inbox, act on it within your role, and acknowledge what you handled",
		Body: "Run `aicrew-agent inbox`. Act only on what it shows, within your role and your accepted attempt. " +
			"Acknowledge each message you handled with `aicrew-agent inbox --ack MESSAGE_ID,MESSAGE_ID`, the " +
			"messages' `id` from `aicrew-agent inbox --json` (acknowledging is not a `step`); an offer is handled " +
			"once you accepted or declined it, since the inbox shows only unacknowledged messages. An offer's " +
			"repository, branch, base commit and process pin are in `aicrew-agent inbox --json`.",
		Ops: []string{"inbox"}},
	{Name: "crew-triage", Role: "coordinator", Hint: "<task id>",
		Desc: "Coordinator: triage an aimem task between BACKLOG and READY",
		Body: "Triage task $ARGUMENTS of one of your team's projects (`aicrew-agent session status` lists them).\n\n" +
			"1. Read it with aimem's `get_task`. Assess it against its acceptance criteria, non-goals and " +
			"dependencies.\n" +
			"2. With aimem's `triage_task`, move it between BACKLOG and READY and set its `next_action`; record " +
			"your assessment with `add_task_comment`.\n" +
			"3. Never triage a task under a hold (aimem answers `task_held`: withdraw the offer or wait for its " +
			"release first), and never set DONE or CANCELLED this way."},
	{Name: "crew-offer", Role: "coordinator", Hint: "<task id> <worker agent id>",
		Desc: "Coordinator: offer a READY aimem task to a worker",
		Body: "Offer task $ARGUMENTS.\n\n" +
			"1. Read the task with aimem's `get_task`. If it is not READY, triage it first (`/crew-triage`).\n" +
			"2. Check that every dependency is DONE; the launcher refuses the offer otherwise.\n" +
			"3. Take the worker's agent ID from `aicrew-agent members`: a worker that verified the project's " +
			"repository at write access.\n" +
			"4. Pass `--process` to fill the offer's `process` pin and `instruction_digest` from the hub's current " +
			"selection for the task's project; the hub vouches for both, and you clone nothing.\n" +
			"5. Name the project's repository as the hub binds it (`aimem project show`), or pass " +
			"`--repository REPO_URL` to fill it from the forge.\n" +
			"6. Send the offer with the step below, then tell the worker nothing else: the offer reaches its inbox.",
		Ops: []string{"offer"}},
	{Name: "crew-review", Role: "coordinator", Hint: "<attempt id>",
		Desc: "Coordinator: review a worker's submitted result against the task's frozen scope",
		Body: "Review the latest result submitted on attempt $ARGUMENTS.\n\n" +
			"1. Read the task's frozen scope: objective, acceptance criteria and non-goals.\n" +
			"2. Review the submitted pull request at level high with the `oh-code-review` skill, against that " +
			"scope. Read its head and labels with `aicrew-agent forge pr show --pr N`, post the review with " +
			"`aicrew-agent forge pr review --pr N --head SHA --body-file FILE`, SHA being the head you reviewed (" +
			reviewPostRule + "), record it on the task with aimem's `add_task_review` as \"Internal reviews\" in " +
			"`docs/ROLES.md` says, and request an external review with " +
			"`aicrew-agent forge pr label add --pr N LABEL` where the project's process asks for one. " +
			pullRequestNever + "\n" +
			"3. Decide with the review step below: `accept`, or `rework` to send it back. " + resultSeqSource + " Before you accept a pull " +
			"request that is still a draft, when the project's process marks it ready once its gates are green, mark " +
			"it with `aicrew-agent forge pr ready --pr N`: it needs no person.\n" +
			"4. Stop there. The hub merges the pull request under merge rule A, or leaves it to a person with an " +
			"escalation. After the merge your launcher runs the delivery " +
			"check itself, with the home's forge credential, and records the confirmed delivery with the check's " +
			"own evidence: you do not run the check. When the brief says the launcher's check is not confirmed, " +
			"escalate with the reason it gives and acknowledge the attempt's messages.",
		Ops: []string{"review", "confirm-delivery"}},
	{Name: "crew-escalate", Role: "coordinator", Hint: "<task id>",
		Desc: "Coordinator: escalate a question you cannot settle to the architect",
		Body: "Escalate a question about task $ARGUMENTS that you cannot settle within your role.\n\n" +
			"1. Check that it is one to escalate (`docs/ROLES.md`, the coordinator's \"You do not talk to a human\"): " +
			"the floor (" + codeList(escalationFloor) + "), " + codeList(escalationAlways) + ", or a question you " +
			"cannot classify with confidence. Take the most restrictive category that fits.\n" +
			"2. Run `aicrew-agent escalations`. If an open escalation already asks this question, stop here: do " +
			"not raise it again, and carry on with other work while it is open.\n" +
			"3. Raise it with the step below: two to four options, each with its consequence, your recommendation, " +
			"the blocked member's agent ID if one waits, and the urgency.\n" +
			"4. Mirror it on the task with aimem's `add_task_comment`, a comment whose first line is " +
			"`[escalation.request ID]`, with the `id` the step answered. If aimem answers `task_held`, post it when " +
			"the hold ends and say so in `docs/HANDOFF.md`.\n" +
			"5. Carry on with other work. The answer arrives in your inbox as a message whose `escalation` " +
			"(`aicrew-agent inbox --json`) carries the decision; act on it then. Never decide it yourself meanwhile, " +
			"and never raise the same question again.",
		Ops: []string{"escalate"}},
	{Name: "crew-accept", Role: "worker", Hint: "<attempt id>",
		Desc: "Worker: accept an offer from your inbox after checking its pin",
		Body: "Accept the offer on attempt $ARGUMENTS.\n\n" +
			"1. Read the offer with `aicrew-agent inbox --json`: its repository, branch, base commit, process pin " +
			"and instruction digest.\n" +
			"2. Compute the digest yourself from the pin, with the offer's `process` fields: `aicrew-agent digest " +
			"--repository PROCESS_REPO --commit PROCESS_COMMIT --manifest PROCESS_MANIFEST` (`docs/ROLES.md`, " +
			"\"The instruction digest\"). It must equal the offer's. If it does not, if the command fails, or if " +
			"the pinned process's skills are not available to you, decline instead.\n" +
			"3. Accept with the step below, then start your worktree with `aicrew-agent clone`, from the offer's " +
			"base commit on its branch. If the clone fails, the attempt is already accepted and decline is " +
			"refused: block it with " + blockAfterAccept + ", the failure as the reason, then stop.\n" +
			"4. Only then acknowledge the offer's message with `aicrew-agent inbox --ack MESSAGE_ID`, the " +
			"message's `id` from `aicrew-agent inbox --json` (acknowledging is not a `step`): until you " +
			"acknowledge it, the inbox keeps showing it.",
		Ops: []string{"accept", "decline"}},
	{Name: "crew-submit", Role: "worker", Hint: "<attempt id>",
		Desc: "Worker: open your pull request and submit it for the coordinator's review",
		Body: "Submit the result of attempt $ARGUMENTS.\n\n" +
			"1. Push your branch, then open its pull request from your worktree with `aicrew-agent forge pr open " +
			"--title TITLE --body-file FILE`, with `--draft` while a gate is open if the project's process says " +
			"so. It prints the pull request's number and URL. If it says that the forge did not answer or may have " +
			"opened it all the same, run the same command again: it answers with your pull request when that is " +
			"open already.\n" +
			"2. Take it through the gates the project's process requires: `aicrew-agent forge pr show --pr N` " +
			"reads it, `aicrew-agent forge pr label add|remove --pr N LABEL` labels it, `aicrew-agent forge " +
			"pr comment --pr N --body-file FILE` comments on it, `aicrew-agent forge pr review --pr N --body-file " +
			"FILE` posts your own review of it from the worktree at the commit you reviewed (" + reviewPostRule +
			"), and `aicrew-agent forge pr ready --pr N` marks a " +
			"draft ready when the process says its gates are green. " + submitOrder + " Mark ready and submit " +
			"yourself only where the project's process disables it. " + pullRequestNever + "\n" +
			"3. Where you submit yourself (the project's process disables `gates-green`), submit its URL with the " +
			"work step below with `submit`; `block` with the reason, or `resume` after a block, use the same step.",
		Ops: []string{"work"}},
	{Name: "crew-claim", Role: "independent", Hint: "<task id>",
		Desc: "Independent member: claim a READY task for yourself",
		Body: "Claim task $ARGUMENTS for yourself. It must be READY; only the coordinator triages, and a claim of " +
			"any other task is refused with `task_not_ready`. Read its dependencies first, then claim with the " +
			"step below, with the project's selected process and its digest.",
		Ops: []string{"claim"}},
	{Name: "crew-handoff", Desc: "Write your handoff in docs/HANDOFF.md",
		Body: "Update `docs/HANDOFF.md`, which is yours, so that a fresh session with no transcript can continue: " +
			"the goal; what was done, with the attempts, tasks, pull requests and commands that matter; decisions " +
			"and why; what was verified and how; open questions; the concrete next steps. Write complete " +
			"sentences (`docs/ROLES.md`, \"Writing that others read\"). Never write a secret into it."},
}

// guideStepByOp is the step ROLES.md teaches for op.
func guideStepByOp(op string) (guideStep, bool) {
	for _, s := range commonSteps {
		if s.Op == op {
			return s, true
		}
	}
	for _, r := range guideRoles {
		for _, s := range r.Steps {
			if s.Op == op {
				return s, true
			}
		}
	}
	return guideStep{}, false
}

// commandMD renders c as a Claude Code command file: its frontmatter, then
// commandBody.
func commandMD(c crewCommand) string {
	var b strings.Builder
	b.WriteString("---\ndescription: " + c.Desc + "\n")
	if c.Hint != "" {
		b.WriteString("argument-hint: " + c.Hint + "\n")
	}
	b.WriteString("---\n\n")
	return b.String() + commandBody(c)
}

// turnPromptHead and turnPromptTail are the turn command's text before and
// after its $ARGUMENTS, as commandBody renders it.
var turnPromptHead, turnPromptTail = turnPromptParts()

func turnPromptParts() (string, string) {
	for _, c := range crewCommands {
		if c.Name == "crew-turn" {
			body := commandBody(c)
			if strings.Count(body, "$ARGUMENTS") != 1 {
				panic("the crew-turn command's text must hold $ARGUMENTS exactly once")
			}
			head, tail, _ := strings.Cut(body, "$ARGUMENTS")
			return head, tail
		}
	}
	panic("no crew-turn command")
}

// TurnPrompt is a headless turn's prompt (DESIGN-TURNS section 3, "The
// prompt"): the managed /crew-turn command's text, rendered by the same
// function as its file, with the brief in place of $ARGUMENTS. The
// launcher sends this text rather than `/crew-turn <brief>`, which the
// client puts in the model's context twice: once as the command's
// arguments and once in its expanded text.
func TurnPrompt(brief string) string { return turnPromptHead + brief + turnPromptTail }

// BriefOfTurnPrompt is the brief a turn's prompt carries, and whether p is
// a turn's prompt.
func BriefOfTurnPrompt(p string) (string, bool) {
	if len(p) < len(turnPromptHead)+len(turnPromptTail) || !strings.HasPrefix(p, turnPromptHead) ||
		!strings.HasSuffix(p, turnPromptTail) {
		return "", false
	}
	return p[len(turnPromptHead) : len(p)-len(turnPromptTail)], true
}

// commandBody is c's text after its frontmatter: what the client expands
// the command to.
func commandBody(c crewCommand) string {
	var b strings.Builder
	if c.Role != "" {
		fmt.Fprintf(&b, "This command is for the %s role. First run `aicrew-agent session status` and read `role`; "+
			"if it is not %s, stop and say so.\n\n", c.Role, c.Role)
	}
	b.WriteString(c.Body + "\n\n" + credentialRule + "\n")
	if len(c.Ops) > 0 {
		b.WriteString("\nThe steps, as `docs/ROLES.md` teaches them:\n\n")
		for _, op := range c.Ops {
			s, _ := guideStepByOp(op)
			b.WriteString(stepLine(s))
		}
	}
	b.WriteString("\n" + strings.ReplaceAll(managedNote, "This file", "This command"))
	return b.String()
}

// credentialRule closes every command and is one of ROLES.md's rules: smoke
// runs showed a member with broad tool access reach for a credential file
// when a clone was refused (ef73), and turn off TLS verification in git's
// global configuration when one failed (6006). A failure before an offer is
// accepted declines it; one after accepting blocks the attempt, since an
// accepted attempt is RUNNING and decline is refused there (1171d).
const credentialRule = "Never read `creds/`, and never put a credential into a command, URL, environment " +
	"variable or git configuration. Never change git's global or system configuration, and never weaken " +
	"TLS verification (`http.sslVerify`, `GIT_SSL_NO_VERIFY` or an unverified connection). When an access, " +
	"a clone or a fetch is refused or fails, stop and report it; never work around it. Before you accept " +
	"an offer, report it by declining the offer (an offer you cannot verify is declined). After you " +
	"accepted it, decline is refused: block the attempt with " + blockAfterAccept + ", the failure as the " +
	"reason."

// blockAfterAccept is the step, in the form the steps are taught, that
// reports an accepted attempt which cannot proceed.
const blockAfterAccept = "`aicrew-agent step work --attempt ATTEMPT_ID --task TASK_ID` with the body " +
	"`{\"intent\": \"block\", \"detail\": \"REASON\"}`"

// pullRequestNever is what every pull request instruction says about other
// forge clients (pilot finding 2026-10-11).
const pullRequestNever = "Never use `gh`, `tea`, `glab` or another forge client, or a forge's API with a " +
	"credential: their account is not yours. When a `forge pr` command is refused or fails, stop and report it."

// submitOrder is the worker's order of the last steps while the release's
// gates-green automation is in its set (01a1fa07-5db2): its own submit
// beside the launcher's would meet it on aicrewd.
const submitOrder = "Post your own review last. While `gates-green` is in your set (`aicrew-agent check` lists " +
	"the effective set), do not mark the pull request ready and do not submit: the launcher does both once your " +
	"review and the external one are READY at the head and CI is green there, and the attempt's lifecycle " +
	"message tells you. If you submitted anyway, read the step's answer: `pending` with \"" + inFlightWords + "\" " +
	"means the launcher's submit is in flight, so do not submit again; `done` with \"" + submittedWords + "\" means " +
	"the attempt is submitted with your link, and there is nothing to submit; a refusal that says \"" +
	submittedWords + "\" means it is submitted with another result, or this launcher has no record of one."

// reviewPostRule says how a member's review is posted so that the gates
// count it (01a1fa07-5db2): the header is the command's, never the
// member's.
const reviewPostRule = "the command writes the one header line the gates read, `" + ReviewHeaderForm + "`, at the " +
	"level of the file's line `Review: oh-code-review (LEVEL) via CLIENT`, so the file starts below the header; " +
	"the head is the commit your worktree stands on, or `--head SHA`, and must be the pull request's head on the " +
	"forge. The gates read no other header, and `comment` refuses a review"

// pullRequestRule is ROLES.md's rule on pull requests, which every member
// follows.
const pullRequestRule = "Open, read, label, comment on and mark ready pull requests with `aicrew-agent forge pr`, " +
	"which uses your home's own forge credential for the repository's host: `open --title TITLE --body-file FILE " +
	"[--draft]` in your worktree after pushing your branch, `show --pr N`, `label add|remove --pr N LABEL`, " +
	"`comment --pr N --body-file FILE`, `review --pr N --body-file FILE [--head SHA]` for a review (" + reviewPostRule +
	"), and `ready --pr N`, which drops the draft flag and a `WIP:` or `Draft:` " +
	"title prefix once the gates the project's process requires are green (the merge stays a person's). Each prints the pull request's number and URL, and whether your " +
	"launcher watches it (`watch:`): a change of a watched pull request that needs your decision (the external " +
	"review at the head asks for changes, CI fails, both gates turn green, a merge or a close) arrives in your inbox " +
	"as an `action.needed` message that carries what you need: the review's body, each failed job with its log " +
	"excerpt, or the passed checks. It wakes you; progress alone (a label, CI starting) does not. Never wait for a review or CI with a background watch, a sleep loop " +
	"or a polling script: its end never reaches you. After `label add --pr N review-this`, end your turn. " + pullRequestNever

func commandPath(name string) string { return ".claude/commands/" + name + ".md" }

// claudeBuiltins are Claude Code's own commands, which a managed command must
// never shadow. Claude Code has no command that lists them, so the list is
// pinned here; the crew- prefix keeps every managed name off it.
var claudeBuiltins = map[string]bool{
	"add-dir": true, "agents": true, "bug": true, "clear": true, "compact": true, "config": true, "context": true,
	"cost": true, "doctor": true, "exit": true, "export": true, "help": true, "hooks": true, "ide": true,
	"init": true, "install-github-app": true, "login": true, "logout": true, "mcp": true, "memory": true,
	"model": true, "output-style": true, "permissions": true, "plugin": true, "pr-comments": true,
	"release-notes": true, "resume": true, "review": true, "rewind": true, "sandbox": true,
	"security-review": true, "skills": true, "status": true, "statusline": true, "terminal-setup": true,
	"todos": true, "upgrade": true, "usage": true, "vim": true,
}

// commandCollision names what a managed command would shadow: a built-in, or
// a command or skill of the same name at the member's user scope (under
// CLAUDE_CONFIG_DIR, else ~/.claude). "" when it shadows nothing.
func commandCollision(name string) string {
	if claudeBuiltins[name] || !strings.HasPrefix(name, "crew-") {
		return "a Claude Code built-in command"
	}
	uh, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := claudeUserDir(uh)
	for _, p := range []string{filepath.Join(dir, "commands", name+".md"), filepath.Join(dir, "skills", name)} {
		if _, err := os.Stat(p); err == nil {
			return "your own " + p
		}
	}
	return ""
}

// commandFiles are the managed command files, each with what it collides
// with, if anything.
func commandFiles() []homeFile {
	out := make([]homeFile, 0, len(crewCommands))
	for _, c := range crewCommands {
		out = append(out, homeFile{Path: commandPath(c.Name), Content: commandMD(c), Managed: true,
			Collision: commandCollision(c.Name)})
	}
	return out
}

// HasCommand reports whether home holds the managed command name.
func HasCommand(home, name string) bool {
	_, err := os.Stat(filepath.Join(home, filepath.FromSlash(commandPath(name))))
	return err == nil
}
