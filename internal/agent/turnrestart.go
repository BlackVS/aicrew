package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// A turn the launcher did not see end: the launcher was killed or crashed
// while the turn's mark was in state/turns.json (pull request 378 has the
// table). A turn's end writes its record to the log, then reports its cost,
// then writes the state without the mark, so a mark says nothing about the
// first two. A record in the log therefore stands, and only a turn without
// one is recorded here, with what its stream shows it cost. aicrewd counts a
// turn once by its id, so a report sent twice counts once.

// recoverTurn records the marked turn unless the log has it, counts its cost
// and reports it. The mark's end, the cost and the queued report are one
// write of the state, so a recovery that is cut short counts the turn once.
func (l *TurnLoop) recoverTurn(ctx context.Context, st *turnState) error {
	r := *st.Running
	path := filepath.Join(l.Home, filepath.FromSlash(TurnLogFile))
	if err := endLastLine(path); err != nil {
		l.Log.Warn("end the turn log's last line", "error", err.Error())
	}
	rec, logged := loggedTurn(path, r.ID)
	if !logged {
		rec = l.interruptedTurn(*st, r)
		if err := appendTurnRecord(l.Home, rec); err != nil {
			l.Log.Warn("record the interrupted turn", "error", err.Error())
		}
	}
	rec.CostUSD = countedCost(rec.CostSource, rec.CostUSD)
	l.Log.Warn("the launcher ended while a turn ran; the turn is counted now", "turn", rec.ID, "outcome", rec.Outcome,
		"cost_usd", rec.CostUSD, "cost_source", rec.CostSource, "cost_note", rec.CostNote)
	st.Running, st.RunningBudgetUSD, st.RunningNoStream = nil, 0, false
	// The attempt is the one the record names: none for a turn that opened
	// its attempt and was cut before its record.
	st.spend(dayOf(rec.StartedAt), rec.AttemptID, rec.CostUSD)
	l.queueReport(st, rec)
	if err := writeTurnState(l.Home, *st); err != nil {
		return err
	}
	l.reportTurns(ctx, st)
	if err := writeTurnState(l.Home, *st); err != nil {
		l.Log.Warn("record the turn state", "error", err.Error())
	}
	return nil
}

// interruptedTurn is the record of the marked turn r, which has none.
func (l *TurnLoop) interruptedTurn(st turnState, r TurnRecord) TurnRecord {
	r.EndedAt, r.Error = l.Now(), "the turn loop restarted while the turn ran"
	r.end(TurnInterrupted)
	if r.Role == "coordinator" && r.ChangedNothing == nil {
		// Section 5.1's condition 2: the turn did not end. Its steps
		// are unknown, so they are left out; the turn before's are
		// known when it was on the same messages.
		ids := make([]string, len(r.Causes))
		for i, c := range r.Causes {
			ids[i] = c.Message
		}
		r.ChangedNothing = &changedNothing{Why: whyNotEnded,
			StepsBefore: stepsBefore(st.Unacked, sameMessages(st.Unacked, ids))}
	}
	res := readInterrupted(filepath.Join(l.Home, filepath.FromSlash(TurnTranscriptDir), r.ID+".jsonl"), st.RunningNoStream)
	if res.CostSource == CostNotKnown {
		res.CostUSD = l.markedBudget(st)
	}
	l.priceRecord(&r, res)
	return r
}

// readInterrupted is what the stream file at path says of a turn nobody saw
// end. The client is started only after the file was created, so without
// one no call was made, unless noStream says it could not be created.
func readInterrupted(path string, noStream bool) TurnResult {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) && !noStream {
		return TurnResult{CostSource: CostNoCall}
	}
	if err != nil {
		return TurnResult{CostSource: CostNotKnown}
	}
	defer func() { _ = f.Close() }()
	in := &failReader{r: f}
	res := ReadTurnStream(in, func() {})
	switch {
	case in.err != nil:
		return TurnResult{CostSource: CostNotKnown}
	case res.CostSource == CostNoCall && res.Outcome != TurnNeedsLogin:
		// The client may have gone on after the last line copied, so a
		// stream without its first event does not show that it made no call.
		res.CostSource, res.CostNote = CostLowerBound, noUsageRead
	}
	return res
}

// failReader keeps the error, other than the end, that reading r met.
type failReader struct {
	r   io.Reader
	err error
}

func (f *failReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		f.err = err
	}
	return n, err
}

// markedBudget is the budget the marked turn was started with, or, for a
// mark without one, the budget configured now. An earlier build kept a
// budget above the ceiling as it was configured.
func (l *TurnLoop) markedBudget(st turnState) float64 {
	if st.RunningBudgetUSD > 0 {
		return min(st.RunningBudgetUSD, maxTurnBudgetUSD)
	}
	limits, err := ReadTurnLimits(l.Home)
	if err != nil {
		l.Log.Warn("the turn limits could not be read: the interrupted turn is counted at the default budget",
			"error", err.Error())
		return defaultTurnBudgetUSD
	}
	return limits.TurnBudgetUSD
}

// loggedTurn is the newest whole record of turn id in the log at path. It
// reads the whole log, and a line of any length: a coordinator's record
// names every subject of its messages, so no size bounds one. It runs only
// at a start that finds a mark.
func loggedTurn(path, id string) (rec TurnRecord, found bool) {
	f, err := os.Open(path)
	if err != nil {
		return TurnRecord{}, false
	}
	defer func() { _ = f.Close() }()
	in := bufio.NewReader(f)
	for {
		line, err := in.ReadBytes('\n')
		var r TurnRecord
		if json.Unmarshal(line, &r) == nil && r.ID == id {
			rec, found = r, true
		}
		if err != nil {
			return rec, found
		}
	}
}

// endLastLine ends the last line of the file at path when a launcher that
// was killed left it without its newline, so the next record gets a line of
// its own.
func endLastLine(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, info.Size()-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	_, err = f.Write([]byte("\n"))
	return err
}
