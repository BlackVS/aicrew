package main

import (
	"bytes"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
)

// The answer's word gives the exit status, and the printed answer names the
// attempt, the pull request and H once, then each gate on its own line.
func TestGateAnswerPrinted(t *testing.T) {
	for word, want := range map[string]int{opapi.GateMerge: 0, opapi.GateFail: 3, opapi.GatePerson: 3, opapi.GateUnknown: 4, "": 4, "Merge": 4} {
		if got := gateExit(word); got != want {
			t.Errorf("%q: exit %d, want %d", word, got, want)
		}
	}
	var b bytes.Buffer
	printGate(&b, opapi.GateAnswer{AttemptID: "att-1", Repository: "team/app", Number: 7, Answer: opapi.GatePerson,
		Gates: []opapi.GateResult{{Gate: "G1 identity", Value: "pass", Text: "usable"}, {Gate: "G13 no stop", Value: "person", Text: "stopped"}}})
	want := "attempt att-1: pull request 7 in team/app at a head not read\nanswer: person\n  G1 identity: pass: usable\n  G13 no stop: person: stopped\n"
	if b.String() != want {
		t.Fatalf("%q\n want %q", b.String(), want)
	}
}
