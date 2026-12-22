package agent

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/automation"
	"github.com/BlackVS/aicrew/internal/toolchain"
)

// The member's aimem installation lives in the agent home (decision
// D-STORE): <home>/aimem is its state root, holding hub.json with the
// member's individual credential, the team sessions and the spool. Every
// aimem process that runs for the home is pointed at it by two variables,
// carried three ways so that no process started there sees the user's own
// installation, whoever started the client:
//   - the home's managed .claude/settings.json `env`, which Claude Code
//     gives every session started in the home, with its hooks, MCP servers
//     and subprocesses;
//   - the managed .mcp.json aimem entry's `env`;
//   - the environment join, check and run give each aimem call, probe and
//     launched client, replacing any inherited value.

const (
	// StateDirEnv is aimem's state-root override.
	StateDirEnv = "AIMEM_STATE_DIR"
	// SocketEnv is aimem's local-service socket override; without it, a
	// Linux aimem would use the user's socket under XDG_RUNTIME_DIR.
	SocketEnv = "AIMEM_SOCKET"
	// aimemDirName is the installation's directory in the home.
	aimemDirName = "aimem"
	// unixSocketMax is the portable bound on a Unix socket's path (macOS
	// 104 bytes, Linux 108).
	unixSocketMax = 104
)

// absHome is the home as an absolute path.
func absHome(home string) string {
	if abs, err := filepath.Abs(home); err == nil {
		return abs
	}
	return home
}

// AimemDir is the home's aimem state root.
func AimemDir(home string) string { return filepath.Join(absHome(home), aimemDirName) }

// AimemSocket is the home's aimem socket path.
func AimemSocket(home string) string { return filepath.Join(AimemDir(home), "aimem.sock") }

// aimemVars are the two variables naming the home's installation, in a
// fixed order.
func aimemVars(home string) [][2]string {
	return [][2]string{{StateDirEnv, AimemDir(home)}, {SocketEnv, AimemSocket(home)}}
}

// aimemVarMap is aimemVars as a carrier's `env` object.
func aimemVarMap(home string) map[string]string {
	m := map[string]string{}
	for _, v := range aimemVars(home) {
		m[v[0]] = v[1]
	}
	return m
}

// HomeAimemEnv returns env with the home's two aimem variables set,
// replacing any value they had.
func HomeAimemEnv(env []string, home string) []string {
	for _, v := range aimemVars(home) {
		env = withEnv(env, v[0], v[1])
	}
	return env
}

// checkProbeEnv is the environment of a check probe: the home's installation,
// no team session, since a probe joins none and an inherited session file
// belongs to another installation, and this aicrew-agent first on PATH, as
// a launched client has it (withSelfOnPath).
func checkProbeEnv(env []string, home string) []string {
	return withSelfOnPath(withoutEnv(HomeAimemEnv(env, home), SessionEnv))
}

// claudeSettings is the home's managed .claude/settings.json: the home's
// aimem installation, the command guard (guard.go) before every Bash and
// PowerShell call, the Stop hook that wakes the member when its inbox
// changes (task 01a0d6d7-1aed) outside turns mode, and the deny rules, the
// guard's second line.
func claudeSettings(home string) string {
	hooks := map[string]any{}
	if !GuardOff(home) {
		maps.Copy(hooks, guardHooks(home))
	}
	if lockedWakeSettings(home).Mode != WakeTurns {
		maps.Copy(hooks, wakeHooks(home))
	} else {
		maps.Copy(hooks, deliverHooks(home))
	}
	doc := map[string]any{"env": aimemVarMap(home), "permissions": map[string]any{"deny": denyRules()}, "hooks": hooks}
	b, _ := json.MarshalIndent(doc, "", "  ")
	return string(b) + "\n"
}

// TurnSettingsFile is the home's managed per-turn settings, relative to the
// home: the allow list a headless turn runs under, beneath the deny rules.
// The turn loop passes it with --settings, since a project's own allow rules
// do not apply to a headless turn (docs/TURN-PROBE.md); the deny rules apply
// from both files.
const TurnSettingsFile = ".claude/turn-settings.json"

// CoordinatorTurnSettingsFile is the per-turn settings of a coordinator's
// turn: TurnSettingsFile's rules and the coordinator's own (pilot finding
// #15, 2026-10-13).
const CoordinatorTurnSettingsFile = ".claude/turn-settings-coordinator.json"

// TurnSettingsFor is the per-turn settings file of a member in role.
func TurnSettingsFor(role string) string {
	if role == "coordinator" {
		return CoordinatorTurnSettingsFile
	}
	return TurnSettingsFile
}

// turnSettings is the content of the per-turn settings, the coordinator's
// when coordinator is set. A file passed with --settings anchors a rule's
// leading "/" at its own directory, .claude/, not at the home as the home's
// .claude/settings.json does (measured with Claude Code 2.1.296), so its
// path rules are anchored with "./" at the turn's working directory, the
// home.
func turnSettings(home string, coordinator bool) string {
	return turnSettingsWith(turnAllow(home, coordinator))
}

// turnSettingsWith is per-turn settings with the allow list allow and the
// deny rules anchored at the home.
func turnSettingsWith(allow []string) string {
	deny := denyRules()
	for i, r := range deny {
		deny[i] = homeAnchored(r)
	}
	b, _ := json.MarshalIndent(map[string]any{"permissions": map[string]any{"allow": allow, "deny": deny}}, "", "  ")
	return string(b) + "\n"
}

// WorkerToolchainSettingsFile is a worker's per-turn settings when the
// operator selected a toolchain for one of its team's projects (pilot
// finding #18): TurnSettingsFile's rules and the selected lists'. The turn
// loop writes it before each of the worker's turns, from the team record
// the session's start wrote (state/team.json). It is not a managed file; a
// worker whose team selects no toolchain runs with TurnSettingsFile.
const WorkerToolchainSettingsFile = "state/turn-settings-worker.json"

// teamToolchains are the toolchains the home's team record selects for its
// projects, each once in the record's order, and the names this build does
// not know, which a newer aicrewd may send.
func teamToolchains(home string) (names, unknown []string, err error) {
	rec, ok, err := LoadTeam(home)
	if err != nil || !ok {
		return nil, nil, err
	}
	for _, p := range rec.Projects {
		switch {
		case p.Toolchain == "" || slices.Contains(names, p.Toolchain) || slices.Contains(unknown, p.Toolchain):
		case toolchain.Valid(p.Toolchain):
			names = append(names, p.Toolchain)
		default:
			unknown = append(unknown, p.Toolchain)
		}
	}
	return names, unknown, nil
}

// workerToolchainSettings is WorkerToolchainSettingsFile's content: the
// common allow list, then the named toolchains' rules.
func workerToolchainSettings(home string, names []string) (string, error) {
	allow, err := servedTurnAllow(home)
	if err != nil {
		return "", err
	}
	for _, n := range names {
		for _, r := range toolchain.Rules(n) {
			if !slices.Contains(allow, r) {
				allow = append(allow, r)
			}
		}
	}
	return turnSettingsWith(allow), nil
}

// aimemReadTools are the aimem MCP tools every member's turn may call: the
// reads of the board and its documents. In dontAsk mode an MCP tool without
// an allow rule is denied, which kept the pilot's coordinator from reading
// the READY task it was to offer (finding #15).
var aimemReadTools = []string{"get_task", "list_tasks", "get_task_comment", "list_task_comments", "get_task_history",
	"get_epic", "list_epics", "list_docs", "read_doc", "get_design_doc", "process_context", "project_repository",
	"writing_rule", "list_task_reviews"}

// reviewRecordTool is the aimem MCP tool every member's turn may call to
// record a review on a task (ROLES.md, "Internal reviews"): the hub stamps
// the writer, and a record by the attempt's worker never counts.
const reviewRecordTool = "mcp__aimem__add_task_review"

// messageTools are the aimem MCP tools every member's turn may call to
// answer a hub message and to write where a direction admits it (task R5):
// a write that is neither a reply nor under a right is refused by the hub
// as to a name that is not registered.
var messageTools = []string{"mcp__aimem__send", "mcp__aimem__find"}

// coordinatorTurnAllow is what only a coordinator's turn may do besides:
// mirror an escalation with add_task_comment, triage with triage_task (ROLES.md,
// the coordinator's rules), and the aimem reads /crew-offer names.
var coordinatorTurnAllow = []string{"mcp__aimem__add_task_comment", "mcp__aimem__triage_task",
	"Bash(aimem process show*)", "Bash(aimem project show*)"}

// homeAnchored rewrites a Read or Edit rule anchored with "/" at the
// settings' project into one anchored with "./" at the working directory.
func homeAnchored(rule string) string {
	for _, tool := range []string{"Read(", "Edit("} {
		if strings.HasPrefix(rule, tool+"/") && !strings.HasPrefix(rule, tool+"//") {
			return tool + "./" + strings.TrimPrefix(rule, tool+"/")
		}
	}
	return rule
}

// baseTurnAllow is what every member's turn may do without asking, beyond
// the commands the client itself judges read-only: read, search and list
// files in the home and its worktrees, edit its worktrees and its handoff
// (all anchored at the home with "./"; the deny rules keep creds/ and the
// hub file out), run git, run aicrew-agent by name or by the path of the
// one writing the settings, and call aimem's read tools. A coordinator's
// turn also has coordinatorTurnAllow.
func baseTurnAllow(coordinator bool) []string {
	rules := []string{"Read(./**)", "Grep(./**)", "Glob(./**)", "Edit(./worktrees/**)", "Edit(./docs/HANDOFF.md)",
		"Bash(git *)", "Bash(aicrew-agent *)"}
	if self := filepath.ToSlash(selfExecutable()); self != "aicrew-agent" {
		rules = append(rules, "Bash("+self+" *)")
	}
	for _, t := range aimemReadTools {
		rules = append(rules, "mcp__aimem__"+t)
	}
	rules = append(rules, reviewRecordTool)
	rules = append(rules, messageTools...)
	if coordinator {
		rules = append(rules, coordinatorTurnAllow...)
	}
	return rules
}

// turnAllow is the base allow list and the home's own additions, agent.json's
// turns.allow, which name the project's build and test commands. An addition
// that is not a narrow rule (TurnRuleProblem) is left out, and check names it.
func turnAllow(home string, coordinator bool) []string {
	return turnAllowWith(coordinator, ReadTurnAllow(home))
}

// servedTurnAllow is turnAllow for the running service: a document that
// could not be read, or is missing, is an error, never the base list alone.
func servedTurnAllow(home string) ([]string, error) {
	doc, err := readJoinedDoc(home)
	if err != nil {
		return nil, err
	}
	return turnAllowWith(false, doc.turnAllow()), nil
}

func turnAllowWith(coordinator bool, additions []string) []string {
	rules := baseTurnAllow(coordinator)
	for _, r := range additions {
		if r = homeAnchored(r); TurnRuleProblem(r) == "" && !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	return rules
}

// TurnAllowList is the allow list a workflow script's run() is checked
// against (docs/DESIGN-TURNS.md, 9.1 and 10.3): the Bash rules of the
// home's worker turn, with the named toolchains', under the turn's deny
// rules. It is the turn's own list, never widened for a script.
func TurnAllowList(home string, toolchains []string) (automation.AllowList, error) {
	allow, deny, err := turnAllowRules(home, toolchains)
	if err != nil {
		return automation.AllowList{}, err
	}
	return automation.NewAllowList(allow, deny), nil
}

// ReadTurnAllow is agent.json's turns.allow, as written. Its readers hold
// the home lock and have read agent.json themselves (lockedWakeSettings).
func ReadTurnAllow(home string) []string {
	doc, ok, err := readAgentDoc(home)
	if err != nil || !ok {
		return nil
	}
	return doc.turnAllow()
}

// turnAllow is turns.allow of agent.json d, as written.
func (d agentDoc) turnAllow() []string {
	doc := d
	var t struct {
		Allow []string `json:"allow"`
	}
	if raw, ok := doc.top["turns"]; ok {
		_ = json.Unmarshal(raw, &t)
	}
	return t.Allow
}

// turnRuleShape is one Claude Code permission rule: a tool and a pattern.
var turnRuleShape = regexp.MustCompile(`^(Bash|Edit|Read|WebFetch)\(([^()\r\n]{1,200})\)$`)

// TurnRuleProblem says why an addition to the allow list is refused, or ""
// when it is a narrow rule: a tool with a pattern that names something, never
// a whole tool ("Bash", "Bash(*)") and never PowerShell, whose allow rules
// admit nothing narrower than the whole tool (docs/TURN-PROBE.md).
func TurnRuleProblem(rule string) string {
	m := turnRuleShape.FindStringSubmatch(rule)
	if m == nil {
		return "not a Bash, Edit, Read or WebFetch rule with a pattern"
	}
	if strings.Trim(m[2], "*/. :") == "" {
		return "a pattern that admits the whole tool"
	}
	return ""
}

// denyPatterns are what a member's shell commands never name: the home's
// credential files and aimem's hub file, git's global and system
// configuration, and TLS verification switches. Nothing in a member's role
// needs them: aicrew-agent and aimem read the credentials, and aicrew-agent
// writes every git setting a clone needs into that clone.
var denyPatterns = []string{
	"*creds/*", `*creds\*`, "*aimem/hub.json*", `*aimem\hub.json*`,
	// The hub names' key files (task R5): as hub.json's, a pattern of the
	// command's text, not a boundary.
	"*aimem/names/*", `*aimem\names\*`,
	"*config --global*", "*config --system*",
	"*sslVerify*", "*sslverify*", "*GIT_SSL_NO_VERIFY*",
}

// denySkillsPatterns catch a plain shell write to the skill directories
// (task 01a25bcd-7f52): only spellings with no read meaning, a redirect or a
// PowerShell write before .claude/skills, since a deny pattern matches text
// anywhere in the command. They are a first line against a mistaken write,
// not a boundary: the host's setup keeps the directories unwritable by the
// member's user. They also refuse a line with a redirect earlier in it and
// a read of a skill's file after it, which the documents name.
var denySkillsPatterns = map[string][]string{
	"Bash": {"*>*.claude/skills/*", `*>*.claude\skills\*`},
	"PowerShell": {"*>*.claude/skills/*", `*>*.claude\skills\*`, "*Set-Content*.claude*skills*",
		"*Out-File*.claude*skills*", "*Add-Content*.claude*skills*"},
}

// denyRules is the managed permissions.deny list (task 01a1171d-c51c), in
// Claude Code's rule syntax: Read and Edit rules anchored at the home (a
// leading "/" is relative to the settings' project), and each pattern for
// the Bash and PowerShell tools, where "*" matches any text. Claude Code
// refuses a denied call whatever the model decides and whatever the
// permission mode; it stops an accidental violation through these tools,
// not a determined bypass through another command.
func denyRules() []string {
	rules := []string{"Read(/creds/**)", "Edit(/creds/**)", "Read(/aimem/hub.json)", "Edit(/aimem/hub.json)",
		NameKeyDenyRead, NameKeyDenyEdit, "Edit(/.claude/skills/**)", "Edit(~/.claude/skills/**)"}
	for _, tool := range []string{"Bash", "PowerShell"} {
		for _, p := range append(slices.Clone(denyPatterns), denySkillsPatterns[tool]...) {
			rules = append(rules, tool+"("+p+")")
		}
	}
	return rules
}

// selfExecutable is the aicrew-agent the hook runs: the one writing the
// settings. Tests replace it.
var selfExecutable = func() string {
	p, err := os.Executable()
	if err != nil {
		return "aicrew-agent"
	}
	return p
}

// guardHooks is the settings' PreToolUse hook: `aicrew-agent guard` for
// this home before every Bash and PowerShell call. Its timeout is short:
// the guard reads one payload and answers.
func guardHooks(home string) map[string]any {
	command := fmt.Sprintf(`"%s" guard --home "%s"`, filepath.ToSlash(selfExecutable()), filepath.ToSlash(home))
	return map[string]any{"PreToolUse": []any{map[string]any{"matcher": "Bash|PowerShell", "hooks": []any{
		map[string]any{"type": "command", "command": command, "timeout": 10}}}}}
}

// GuardOff reports whether the home's agent.json turns the command guard
// off ("guard": {"off": true}): the operator's switch for one member, read
// when the managed settings are written.
func GuardOff(home string) bool {
	doc, ok, err := readAgentDoc(home)
	if err != nil || !ok {
		return false
	}
	var g struct {
		Off bool `json:"off"`
	}
	raw, ok := doc.top["guard"]
	return ok && json.Unmarshal(raw, &g) == nil && g.Off
}

// deliverEvents are the points at which a turn takes its messages: aimem's
// own Claude wiring's (aimem internal/wiring/wiring.go).
var deliverEvents = []string{"SessionStart", "UserPromptSubmit", "Stop", "SessionEnd"}

// deliverHooks are the entries that deliver a turns home's messages to its
// turns: `aimem deliver` with the home's aimem, at each of deliverEvents
// (task R5, table c). aimem's team path delivers the home's bound hub name
// only, and prints nothing without one. `|| true` keeps every exit at 0,
// so that an aimem before `deliver` (usage on stderr, exit 2) never refuses
// a Stop; a refusal comes only from aimem's own answer on stdout. Claude
// Code runs hooks through sh on every platform, so the path is quoted for
// sh on every platform too, in single quotes, which leave every character
// of it as it is: inside double quotes sh expands a $ or a backtick, and
// `|| true` hides that the path was then not found. A run home has none:
// its wait-inbox Stop hook would be a second Stop hook beside it.
func deliverHooks(home string) map[string]any {
	command := shQuote(filepath.ToSlash(homeAimemCommand(home))) + " deliver || true"
	out := map[string]any{}
	for _, ev := range deliverEvents {
		out[ev] = []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 10}}}}
	}
	return out
}

// homeAimemCommand is the aimem agent.json records for the home, else
// "aimem" from the PATH, as LoadConfig reads it.
func homeAimemCommand(home string) string {
	if doc, ok, err := readAgentDoc(home); err == nil && ok {
		if c := str(doc.aicrew, "aimem_command"); c != "" {
			return c
		}
	}
	return "aimem"
}

// wakeHooks is the settings' Stop hook: a Stop hook running
// `aicrew-agent wait-inbox` for this home, with a timeout a minute past the
// home's wait, so the hook ends on its own before Claude Code ends it.
func wakeHooks(home string) map[string]any {
	ws := lockedWakeSettings(home)
	command := fmt.Sprintf(`"%s" wait-inbox --home "%s"`, filepath.ToSlash(selfExecutable()), filepath.ToSlash(home))
	return map[string]any{"Stop": []any{map[string]any{"hooks": []any{map[string]any{
		"type": "command", "command": command, "timeout": int(ws.Wait/time.Second) + 60}}}}}
}
