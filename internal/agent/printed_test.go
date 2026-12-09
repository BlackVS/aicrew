package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/shelltest"
)

// printableHomes is the closed table: every printable ASCII character inside
// a home and once at its start, and every delimiter PowerShell documents
// beyond ASCII. On Windows it leaves out the double quote,
// which a Windows file name cannot hold, and which Windows PowerShell 5.1
// drops from a native program's argument even inside single quotes.
func printableHomes() []string {
	base := "/srv/m"
	if runtime.GOOS == "windows" {
		base = `C:\m`
	}
	var homes []string
	for c := byte(0x20); c <= 0x7e; c++ {
		if c == '"' && runtime.GOOS == "windows" {
			continue
		}
		homes = append(homes, base+string(c)+"x", string(c)+"m")
	}
	// The characters outside ASCII that PowerShell reads as delimiters: the
	// typographic single and double quotes, the dashes, and one space of
	// each class it splits a word at (U+0085, Zs, Zl, Zp). Each inside a
	// word, at the start of the home, at the start of a component, and in a
	// home that also holds an ordinary space.
	sep := string(filepath.Separator)
	for _, r := range psQuotes[1:] + "\u201c\u201d\u201e" + "\u2013\u2014\u2015" + "\u0085\u00a0\u3000\u2028\u2029" {
		homes = append(homes, base+string(r)+"x", string(r)+"m", base+sep+string(r)+"x", base+" "+string(r)+"x")
	}
	// Windows PowerShell 5.1 splits a bare word that starts with a hyphen
	// at a dot: -m.x arrives as -m and .x.
	return append(homes, "-m.x")
}

// Every home a printed command can name, as ShellArg quotes it, comes back
// from the shell of the platform it is printed on as one argument, unchanged
// (01a251f7-15f2).
func TestShellArgParsesBack(t *testing.T) {
	var rows []shelltest.Row
	for _, h := range printableHomes() {
		line := "aicrew-agent --home " + ShellArg(h)
		rows = append(rows, shelltest.Row{Name: h, Msg: line, Line: line, Args: []string{"--home", h}})
	}
	shelltest.Check(t, rows)
}

// Every message of this package that prints a command with a home, for a
// home with a space and one with a single quote: the message holds the line,
// and the line, run as printed, gives aicrew-agent the home as one argument.
func TestPrintedCommandsParseBack(t *testing.T) {
	var rows []shelltest.Row
	for _, h := range shelltest.Homes() {
		q := ShellArg(h)
		turns := t.TempDir()
		writeAgentDoc(t, turns, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
		rows = append(rows,
			shelltest.Row{Name: "StartCommand", Msg: must(StartCommand(h, []string{"claude"})),
				Line: "aicrew-agent run --client claude --home " + q,
				Args: []string{"run", "--client", "claude", "--home", h}},
			shelltest.Row{Name: "ServiceCommand", Msg: ServiceCommand(h),
				Line: "aicrew-agent service install --home " + q,
				Args: []string{"service", "install", "--home", h}},
			shelltest.Row{Name: "joinRerun (check's reruns, the skills' rerun)", Msg: joinRerun(h),
				Line: "aicrew-agent join --home " + q, Args: []string{"join", "--home", h}},
			shelltest.Row{Name: "approvalNotice", Msg: approvalNotice(h),
				Line: "aicrew-agent run --client claude --home " + q,
				Args: []string{"run", "--client", "claude", "--home", h}},
		)
		// StartCommand of a turns home starts its service.
		if got := must(StartCommand(turns, nil)); got != "aicrew-agent service start --home "+ShellArg(turns) {
			t.Errorf("StartCommand in turns mode = %q", got)
		}
	}
	shelltest.Check(t, rows)
}

// Each of the installation check's five messages that print the join rerun,
// as the checker emits it in its state, for each of the tested homes: the
// message holds the line, and the line parses back (01a251f7-15f2).
func TestCheckInstallationLinesParseBack(t *testing.T) {
	root := t.TempDir()
	var rows []shelltest.Row
	for _, h := range shelltest.Homes() {
		rel := strings.TrimLeft(strings.TrimPrefix(h, filepath.VolumeName(h)), `/\`)
		// A stop-hook home without join's settings: the carrier, the Stop
		// hook, the guard and the deny rules.
		stopHook := filepath.Join(root, "stop-hook", rel)
		turns := filepath.Join(root, "turns", rel)
		for _, d := range []string{stopHook, filepath.Join(turns, ".claude")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writeAgentDoc(t, stopHook, map[string]any{"wake": map[string]any{"mode": WakeStopHook}})
		c := &checker{o: CheckOptions{Home: stopHook}}
		c.checkCarrier(".claude/settings.json", func(doc map[string]json.RawMessage) json.RawMessage { return doc["env"] })
		c.checkWakeHook()
		c.checkGuardHook()
		c.checkDenyRules()
		emitted := append(append([]string{}, c.blockers...), c.rep.Notices...)
		// A turns home whose settings hold a Stop hook.
		writeAgentDoc(t, turns, map[string]any{"wake": map[string]any{"mode": WakeTurns}})
		if err := os.WriteFile(filepath.Join(turns, ".claude", "settings.json"), []byte(`{"hooks": {"Stop": []}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		ct := &checker{o: CheckOptions{Home: turns}}
		ct.checkWakeHook()
		for _, st := range []struct{ name, sub, home string }{
			{"the carrier", "does not set", stopHook},
			{"no Stop hook", "does not hold the wake-up's Stop hook", stopHook},
			{"no guard hook", "command guard's PreToolUse hook", stopHook},
			{"missing deny rules", "managed deny rules", stopHook},
			{"a Stop hook in turns mode", "holds a Stop hook", turns},
		} {
			msgs := emitted
			if st.home == turns {
				msgs = ct.rep.Notices
			}
			msg := ""
			for _, m := range msgs {
				if strings.Contains(m, st.sub) {
					msg = m
				}
			}
			if msg == "" {
				t.Fatalf("%s (%s): no message among %q", st.name, h, msgs)
			}
			line, args := "aicrew-agent join --home "+ShellArg(st.home), []string{"join", "--home", st.home}
			rows = append(rows, shelltest.Row{Name: st.name + " (" + h + ")", Msg: msg, Line: line, Args: args})
		}
	}
	shelltest.Check(t, rows)
}

// The lines that are not pasted whole name the subcommand and the home apart,
// and compose no --home with the path.
func TestCredentialLinesNameTheHomeApart(t *testing.T) {
	for _, h := range shelltest.Homes() {
		_, _, err := forgeTokenFor(h, agentDoc{}, "forge.example")
		if err == nil {
			t.Fatal("no error for a home without a credential")
		}
		msg := err.Error()
		if !strings.Contains(msg, "`aicrew-agent join --cred forge.example=FILE` for the home "+h) ||
			strings.Contains(strings.ReplaceAll(msg, h, ""), "--home") {
			t.Errorf("forgeTokenFor: %s", msg)
		}
	}
}
