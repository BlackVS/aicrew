package agent

import (
	"context"
	"net"
	"strings"
	"time"
)

// HubNameReport is check's view of the home's hub name (task R5, table d):
// what the last ensure recorded, the key file's state, and the home's deny
// rule, all read in the home, and whether its local aimem service
// answers. check calls neither aicrewd nor the hub for it, and it never blocks: a member without a name still works.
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
	// Service is the home's local aimem service (homeservice.go).
	Service *HomeServiceReport `json:"service,omitempty"`
	// Lines are the report as check prints it: one line of each part.
	Lines []string `json:"lines"`
}

// The hub name's states in check's report.
const (
	HubNameNamed      = "named"
	HubNameNone       = "none"
	HubNamePending    = "pending"
	HubNameUnreadable = "unreadable"
)

// HomeServiceReport is check's view of the home's local aimem service.
type HomeServiceReport struct {
	State      string `json:"state"`
	Version    string `json:"version,omitempty"`
	Reason     string `json:"reason,omitempty"`
	NextAction string `json:"next_action,omitempty"`
}

// The local service's states in check's report.
const (
	HomeServiceAnswering    = "answering"
	HomeServiceNotAnswering = "not_answering"
	HomeServiceNotRunning   = "not_running" // the member does not run, so its service does not
	HomeServiceNotExpected  = "not_expected"
)

// hubNameSection is hubNameReport with the local service's line.
func hubNameSection(ctx context.Context, home, aimem string) *HubNameReport {
	r := hubNameReport(home)
	s := homeServiceReport(ctx, home, aimem)
	r.Service = &s
	line := "local aimem service: " + strings.ReplaceAll(s.State, "_", " ")
	if s.Version != "" {
		line += " (" + s.Version + ")"
	}
	if s.Reason != "" {
		line += ": " + s.Reason
	}
	if s.NextAction != "" {
		line += "; " + s.NextAction
	}
	r.Lines = append(r.Lines, oneLine(line, 2*maxRecordText))
	return r
}

// homeServiceReport asks the home's socket as the launcher does. It starts
// and stops nothing, and it never blocks.
func homeServiceReport(ctx context.Context, home, aimem string) HomeServiceReport {
	if lockedWakeSettings(home).Mode != WakeTurns {
		return HomeServiceReport{State: HomeServiceNotExpected, Reason: "only `aicrew-agent serve` runs it, and this home is not in turns mode"}
	}
	if !serviceExpected(home) {
		return HomeServiceReport{State: HomeServiceNotExpected, Reason: "this home has no bound hub name"}
	}
	v := probeHomeService(ctx, home)
	switch v.state {
	case serviceAnswering:
		return HomeServiceReport{State: HomeServiceAnswering, Version: v.version}
	case serviceUnusable:
		return HomeServiceReport{State: HomeServiceNotAnswering, Reason: v.reason, NextAction: v.step}
	}
	if _, b := serviceBlocked(ctx, home, aimem); b.reason != "" {
		return HomeServiceReport{State: HomeServiceNotAnswering, Reason: b.reason, NextAction: b.step}
	}
	if !launcherServes(ctx, home) {
		return HomeServiceReport{State: HomeServiceNotRunning, Reason: "the member does not run, and its start brings the service"}
	}
	return HomeServiceReport{State: HomeServiceNotAnswering, Reason: v.reason,
		NextAction: "the member's launcher starts it again, and its log has the reason"}
}

// launcherServes reports whether a launcher holds the home's step channel.
func launcherServes(ctx context.Context, home string) bool {
	ctx, cancel := context.WithTimeout(ctx, serviceProbeTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", StepSocket(home))
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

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
	at := rec.At.UTC()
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
	if rec.BoundAt != nil {
		bound := rec.BoundAt.UTC()
		r.BoundAt = &bound
	}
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
