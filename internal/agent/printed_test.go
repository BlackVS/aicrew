package agent

import (
	"runtime"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/shelltest"
)

// printableHomes is the closed table: every printable ASCII character inside
// a home and once at its start. On Windows it leaves out the double quote,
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
	return homes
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
		serveErr := ServeHome(t.Context(), &Engine{Cfg: Config{Home: h}}, "claude", nil)
		rows = append(rows,
			shelltest.Row{Name: "StartCommand", Msg: StartCommand(h, []string{"claude"}),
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
			shelltest.Row{Name: "ServeHome outside turns mode", Msg: errText(serveErr),
				Line: "aicrew-agent join --home " + q + " --wake turns",
				Args: []string{"join", "--home", h, "--wake", "turns"}},
		)
		// StartCommand of a turns home starts its service.
		if got := StartCommand(turns, nil); got != "aicrew-agent service start --home "+ShellArg(turns) {
			t.Errorf("StartCommand in turns mode = %q", got)
		}
	}
	shelltest.Check(t, rows)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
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
