package agent

import (
	"os"
	"strings"
	"testing"
)

// promptBrief is the brief of a turn's prompt; a prompt that is not one
// fails the test.
func promptBrief(t *testing.T, p string) string {
	t.Helper()
	b, ok := BriefOfTurnPrompt(p)
	if !ok {
		t.Fatalf("not a turn's prompt:\n%s", p)
	}
	return b
}

// The turn's prompt and the managed /crew-turn file cannot drift: the
// prompt is the file's text after its frontmatter, as the client expands
// the command, with the brief in place of $ARGUMENTS, and the brief is in
// it once.
func TestTurnPromptIsTheCommandsText(t *testing.T) {
	// The file join writes (TestJoinWritesTheCommands reads it back).
	var file string
	for _, f := range commandFiles() {
		if f.Path == commandPath("crew-turn") {
			file = f.Content
		}
	}
	_, body, ok := strings.Cut(strings.TrimPrefix(file, "---\n"), "\n---\n\n")
	if !ok || strings.Count(body, "$ARGUMENTS") != 1 {
		t.Fatalf("the command file's frontmatter or placeholder:\n%s", file)
	}
	const brief = "Attempt att-1: running/working.\n\n## Who and where\n\n- Role: worker; $ARGUMENTS stays text.\n"
	p := TurnPrompt(brief)
	if want := strings.Replace(body, "$ARGUMENTS", brief, 1); p != want {
		t.Fatalf("the prompt is not the command's text with the brief:\n%s\nwant\n%s", p, want)
	}
	if strings.Count(p, "Attempt att-1: running/working.") != 1 || strings.HasPrefix(p, "/") {
		t.Fatalf("the prompt holds the brief more than once, or is a command:\n%s", p)
	}
	if got, ok := BriefOfTurnPrompt(p); !ok || got != brief {
		t.Fatalf("the brief read back: %q, %v", got, ok)
	}
	for _, other := range []string{"/crew-turn " + brief, brief, ""} {
		if _, ok := BriefOfTurnPrompt(other); ok {
			t.Errorf("%q read as a turn's prompt", other)
		}
	}
}

// TestWriteTurnCommand writes this tree's /crew-turn command file to
// AICREW_TURN_COMMAND_OUT, for scripts/brief-copies-probe.sh's
// PROBE_TURN_COMMAND; without the variable it does nothing.
func TestWriteTurnCommand(t *testing.T) {
	out := os.Getenv("AICREW_TURN_COMMAND_OUT")
	if out == "" {
		t.Skip("AICREW_TURN_COMMAND_OUT is not set")
	}
	for _, f := range commandFiles() {
		if f.Path == commandPath("crew-turn") {
			if err := os.WriteFile(out, []byte(f.Content), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("no crew-turn command")
}
