package agent

import (
	"time"
)

// HubNameReport is check's view of the home's hub name (task R5, table d):
// what the last ensure recorded, the key file's state, and the home's deny
// rule, all read in the home. check calls neither aicrewd nor the hub for
// it, and it never blocks: a member without a name still works.
type HubNameReport struct {
	// State is named (a name was ensured), none (a definitive refusal),
	// pending (no record yet, or a refusal the next start retries) or
	// unreadable (the record cannot be read).
	State   string `json:"state"`
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
	// Key is the key step's recorded outcome, KeyFile the file's state now.
	Key     string `json:"key,omitempty"`
	KeyFile string `json:"key_file,omitempty"`
	// DenyRule is the home's deny rule for the key files, as read now.
	DenyRule string `json:"deny_rule,omitempty"`
	// BoundAt is when the last binding step succeeded: what aicrew did, not
	// what aimem holds.
	BoundAt    *time.Time `json:"bound_at,omitempty"`
	Code       string     `json:"code,omitempty"`
	NextAction string     `json:"next_action,omitempty"`
	// RecordedAt is the record's time.
	RecordedAt *time.Time `json:"recorded_at,omitempty"`
	// Line is the report as check prints it: one line of each part.
	Lines []string `json:"lines"`
}

// The hub name's states in check's report.
const (
	HubNameNamed      = "named"
	HubNameNone       = "none"
	HubNamePending    = "pending"
	HubNameUnreadable = "unreadable"
)

// hubNameReport reads the home's hub name for check.
func hubNameReport(home string) *HubNameReport {
	rec, ok, err := LoadHubNameRecord(home)
	switch {
	case err != nil:
		return &HubNameReport{State: HubNameUnreadable, Lines: []string{oneLine(err.Error(), maxRecordText)}}
	case !ok:
		return &HubNameReport{State: HubNamePending,
			Lines: []string{"no hub name yet: the member's next start or `aicrew-agent join` ensures it"}}
	}
	at := rec.At
	r := &HubNameReport{RecordedAt: &at, Code: rec.Code, NextAction: rec.NextAction}
	if rec.Name == "" {
		r.State = HubNamePending
		lead := "no hub name yet"
		tail := "; the next start or resume tries again"
		if isDefinitive(rec.Code) {
			r.State, lead, tail = HubNameNone, "no hub name", ""
		}
		line := lead + ": " + rec.Code
		if rec.NextAction != "" {
			line += " (" + rec.NextAction + ")"
		}
		r.Lines = []string{oneLine(line+tail, 2*maxRecordText)}
		return r
	}
	r.State, r.Name, r.Address, r.Key = HubNameNamed, rec.Name, rec.Address, rec.Key
	r.BoundAt = rec.BoundAt
	r.Lines = []string{rec.Address + " (recorded " + rec.At.UTC().Format(time.RFC3339) + ")"}
	r.DenyRule, _ = denyRuleState(home)
	k := NameKeyFile(home, rec.Name)
	if validHubName.MatchString(rec.Name) {
		switch r.KeyFile = keyFileState(k); r.KeyFile {
		case statePresent:
			r.Lines = append(r.Lines, "key file present")
		case stateAbsent:
			r.Lines = append(r.Lines, "no key file")
		default:
			r.Lines = append(r.Lines, "the key file "+k+" is not a regular file")
		}
	}
	switch rec.Key {
	case keyWaiting:
		r.Lines = append(r.Lines, oneLine("at the last ensure the key waited: "+rec.KeyDetail, maxRecordText))
	case keyFailed:
		r.Lines = append(r.Lines, oneLine("the last key step failed: "+rec.KeyDetail, maxRecordText))
	case keyNotClient:
		r.Lines = append(r.Lines, "no key or binding: the home's deny rules do not bind this client's tools")
	}
	switch {
	case rec.BoundAt != nil:
		r.Lines = append(r.Lines, "the last binding step succeeded at "+rec.BoundAt.UTC().Format(time.RFC3339))
	case rec.BindError != "":
		r.Lines = append(r.Lines, oneLine("the last binding step failed: "+rec.BindError, maxRecordText))
	}
	return r
}

// isDefinitive reports the refusals after which the member goes on without
// a name (nameUnavailable).
func isDefinitive(code string) bool {
	for _, c := range nameUnavailable {
		if c == code {
			return true
		}
	}
	return false
}
