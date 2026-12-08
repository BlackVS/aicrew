//go:build windows

package agent

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// Both refusals Windows gives an open during a replace are read again; a
// missing file or any other error is not.
func TestDocInUse(t *testing.T) {
	for err, want := range map[error]bool{
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_SHARING_VIOLATION}: true,
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_ACCESS_DENIED}:     true,
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_FILE_NOT_FOUND}:    false,
		&os.PathError{Op: "open", Path: "agent.json", Err: windows.ERROR_INVALID_NAME}:      false,
	} {
		if got := docInUse(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}

// The contract behind check's comparison read (#324, external review 1, B2,
// disposed PLAUSIBLE-RUNTIME): while a reader holds agent.json open through
// the product's own open, in this process or in another one (the member
// service beside check), a second open for reading succeeds. Only a replace
// is refused, and check holds the home lock, so no replace of the product's
// runs beside that read.
func TestAgentDocHeldOpenIsStillReadable(t *testing.T) {
	if os.Getenv("AICREW_TEST_HOLD_AGENT_DOC") != "" {
		return // the holder's own run: see holdAgentDocInChild
	}
	home := t.TempDir()
	writeAgentDoc(t, home, map[string]any{"label": "held"})
	want, _ := os.ReadFile(agentJSONPath(home))
	const reads = 1000

	f, err := openAgentJSON(home)
	if err != nil {
		t.Fatal(err)
	}
	for i := range reads {
		if got, err := os.ReadFile(agentJSONPath(home)); err != nil || string(got) != string(want) {
			t.Fatalf("held in this process, read %d: %v", i, err)
		}
	}
	f.Close()

	release := holdAgentDocInChild(t, home)
	// The hold has teeth: a replace beside it is refused.
	if err := writeAtomic(agentJSONPath(home), want); !docInUse(err) {
		release()
		t.Fatalf("a replace beside the holder: %v, want a refusal", err)
	}
	for i := range reads {
		if got, err := os.ReadFile(agentJSONPath(home)); err != nil || string(got) != string(want) {
			release()
			t.Fatalf("held by another process, read %d: %v", i, err)
		}
	}
	release()
	t.Logf("%d reads while held in this process and %d while held by another: none refused", reads, reads)
}

// holdAgentDocInChild starts this test binary again as a second process
// that opens home's agent.json through openAgentJSON and holds it open until
// release closes its standard input.
func holdAgentDocInChild(t *testing.T, home string) (release func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAgentDocHolder$")
	cmd.Env = append(os.Environ(), "AICREW_TEST_HOLD_AGENT_DOC="+home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "held" {
		stdin.Close()
		cmd.Wait()
		t.Fatalf("the holder: %q %v", line, err)
	}
	return func() {
		stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("the holder: %v", err)
		}
	}
}

// TestAgentDocHolder is the second process of holdAgentDocInChild; run on
// its own, it does nothing.
func TestAgentDocHolder(t *testing.T) {
	home := os.Getenv("AICREW_TEST_HOLD_AGENT_DOC")
	if home == "" {
		return
	}
	f, err := openAgentJSON(home)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Println("held")
	io.Copy(io.Discard, os.Stdin) // until the parent closes it
}
