package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
)

// aicrew escalations answer prints the recorded answer as JSON on standard
// output, unchanged, and the mirror to paste on the task on standard error;
// it makes one call, the answer's, and posts nothing (task 01a25b7d-12ad).
func TestEscalationsAnswerPrintsTheMirror(t *testing.T) {
	lr := serveListRoute(t)
	lr.accept = true
	lr.raise(esc("01a25b7d-0000-7000-8000-000000000001", "q"))
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"escalations", "answer", "--id", "01a25b7d-0000",
		"--decision", `go on with "A  B.csv"`, "--rationale", "The stall was the case's fault;\r\nnothing\relse\nblocks the task."}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var e opapi.Escalation
	if err := json.Unmarshal(out.Bytes(), &e); err != nil || e.Answer == nil || e.Answer.AnsweredBy != "operator:aicrew-operator" {
		t.Fatalf("standard output is not the answered escalation: %v %s", err, out.String())
	}
	want := "Paste this as a comment on task task-01a25b7d-0000-7000-8000-000000000001 (project aicrew); " +
		"aicrew does not post it:\n\n" +
		"[escalation.answer 01a25b7d-0000-7000-8000-000000000001]\n\n" +
		"Decision: go on with \"A  B.csv\"\n" +
		"Rationale: The stall was the case's fault; nothing else blocks the task.\n"
	if errb.String() != want {
		t.Fatalf("standard error:\n%s\nwant:\n%s", errb.String(), want)
	}
	if lr.answers != 1 || len(lr.queries) != 0 {
		t.Fatalf("calls: %d answers, reads %v", lr.answers, lr.queries)
	}
}
