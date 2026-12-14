package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"

	"github.com/BlackVS/aicrew/internal/opapi"
)

// aicrew gate: the hub's gate check of an attempt's pull request (aicrew
// task 01a2607b-34f3), through aicrewd's operator API, with the operator
// credential or an architect credential in the token file. aicrewd reads
// every gate itself; this command only prints its answer.

const gateUsage = `usage:
  aicrew gate [--json] ATTEMPT_ID
exit status: 0 merge, 3 fail or person, 4 unknown, 1 a refusal or failure, 2 a usage error
` + connUsage

// The exit statuses of aicrew gate beyond 0, 1 and 2.
const (
	gateExitNo      = 3
	gateExitUnknown = 4
)

// runGate is aicrew gate.
func runGate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("aicrew gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cn := addConn(fs)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || fs.Arg(0) == "" {
		fmt.Fprint(stderr, gateUsage)
		return 2
	}
	cl, ok := cn.connect(stderr)
	if !ok {
		return 1
	}
	var a opapi.GateAnswer
	if err := cl.Get(ctx, opapi.GatePath, url.Values{"attempt": {fs.Arg(0)}}, &a); err != nil {
		return failed(stderr, err)
	}
	if *asJSON {
		out := json.NewEncoder(stdout)
		out.SetIndent("", "  ")
		_ = out.Encode(a)
	} else {
		printGate(stdout, a)
	}
	return gateExit(a.Answer)
}

// printGate prints the answer: the attempt, the pull request and H once,
// the answer's word, then each gate's value and sentence on its own line.
func printGate(w io.Writer, a opapi.GateAnswer) {
	head := a.Head
	if head == "" {
		head = "a head not read"
	}
	fmt.Fprintf(w, "attempt %s: pull request %d in %s at %s\nanswer: %s\n", a.AttemptID, a.Number, a.Repository, head, a.Answer)
	for _, g := range a.Gates {
		fmt.Fprintf(w, "  %s: %s: %s\n", g.Gate, g.Value, g.Text)
	}
}

// gateExit is the exit status for an answer: 0 merge, 3 fail or person,
// 4 unknown and any word this client does not know.
func gateExit(answer string) int {
	switch answer {
	case opapi.GateMerge:
		return 0
	case opapi.GateFail, opapi.GatePerson:
		return gateExitNo
	}
	return gateExitUnknown
}
