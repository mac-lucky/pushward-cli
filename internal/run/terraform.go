package run

import (
	"encoding/json"
	"fmt"
	"strings"
)

// parser reads the machine-readable output of a tool on its stdout.
type parser interface {
	// candidate reports whether a line that starts with b, what came of it
	// so far (at least a byte, no newline), can be one of the format's
	// lines. Any other line goes through as it comes, so a prompt without a
	// newline still shows.
	candidate(b []byte) bool
	// line reads one line without its line ending and returns the text to
	// print in its place (empty to print nothing), or false for a line that
	// is not in the format.
	line(b []byte) ([]byte, bool)
	// progress is what the card shows, nil until a line was in the format.
	progress() *progress
}

// progress is what a parser read from the stream.
type progress struct {
	// line is what is happening now. With fromLog the card shows the latest
	// line printed instead, as it does without a parser.
	line    string
	fromLog bool
	// done out of total; a bar when total is above 0.
	done, total int
	unit        string
	// phase is the step of a tool's fixed steps the run is in, from 1:
	// terraform's Plan and Apply, packer's Build, Provision and Export. 0
	// for a tool without them.
	phase int
	// failures name what failed, most telling first: the resources or
	// builds, then the errors.
	failures []string
}

// counts is p without the text it read: what a steps card shows with
// --no-output.
func (p *progress) counts() *progress {
	if p == nil {
		return nil
	}
	return &progress{done: p.done, total: p.total, unit: p.unit, phase: p.phase}
}

// count is the count line, "4 of 6 resources".
func (p *progress) count(done int) string {
	return fmt.Sprintf("%d of %d %s", done, p.total, p.unit)
}

const (
	// maxNames bounds the resources, builds and errors a parser keeps.
	maxNames = 20
	// maxNameLen bounds one of them.
	maxNameLen = 512
)

// addName appends s to names unless it is there already or names is full.
func addName(names []string, s string) []string {
	s = strings.TrimSpace(s)
	if len(s) > maxNameLen {
		s = s[:maxNameLen]
	}
	for _, n := range names {
		if n == s {
			return names
		}
	}
	if s == "" || len(names) >= maxNames {
		return names
	}
	return append(names, s)
}

// terraform reads the machine-readable UI that terraform and tofu print with
// -json: one JSON object per line, each with its human text in @message.
type terraform struct {
	seen bool
	// planned counts the planned changes, the total when the plan's summary
	// is missing; summary is the total the summary gave, -1 before it.
	planned, summary int
	// done counts the changes applied. Reads of data sources are left out,
	// as they are of the plan's total: terraform reads during the plan, and
	// again while applying for a data source that waits on a resource.
	done int
	// applying is true once a change is being applied. Until then there is
	// no bar: terraform plan -json has a total too, and nothing to apply.
	// applied is true once an apply's summary came, also of one that had
	// nothing to apply.
	applying, applied bool
	// planEnded is true once a plan's summary has come. A planned change or
	// a plan's summary after that, or after a change was applied, starts the
	// plan of the next run (a script that applies more than once), and the
	// counts start over. An apply of a saved plan plans nothing, so it keeps
	// the total of the plan run before it.
	planEnded bool
	// running holds the message of each resource being applied, by
	// address, and order the addresses in the order they last spoke.
	running map[string]string
	order   []string
	last    string
	errored []string
	errors  []string
}

func newTerraform() *terraform {
	return &terraform{summary: -1, running: map[string]string{}}
}

type tfEvent struct {
	Message *string `json:"@message"`
	Type    string  `json:"type"`
	Changes *struct {
		Add       int    `json:"add"`
		Change    int    `json:"change"`
		Remove    int    `json:"remove"`
		Operation string `json:"operation"`
	} `json:"changes"`
	Change *struct {
		Action string `json:"action"`
	} `json:"change"`
	Hook *struct {
		Resource struct {
			Addr string `json:"addr"`
		} `json:"resource"`
		Action string `json:"action"`
	} `json:"hook"`
	Diagnostic *struct {
		Severity string `json:"severity"`
		Summary  string `json:"summary"`
		Detail   string `json:"detail"`
		Address  string `json:"address"`
	} `json:"diagnostic"`
}

func (t *terraform) candidate(b []byte) bool { return b[0] == '{' }

func (t *terraform) line(b []byte) ([]byte, bool) {
	var ev tfEvent
	if json.Unmarshal(b, &ev) != nil || ev.Type == "" || ev.Message == nil {
		return nil, false
	}
	t.seen = true
	msg := *ev.Message
	t.last = msg
	addr, change := "", false
	if ev.Hook != nil {
		addr, change = ev.Hook.Resource.Addr, ev.Hook.Action != "read"
	}
	switch ev.Type {
	case "apply_start", "apply_complete", "apply_errored":
		t.applying = t.applying || change
	case "provision_start":
		t.applying = true
	}
	switch ev.Type {
	case "planned_change":
		t.nextPlan()
		if ev.Change != nil {
			switch ev.Change.Action {
			case "create", "update", "delete":
				t.planned++
			case "replace":
				// Applied as a delete and a create.
				t.planned += 2
			}
		}
	case "change_summary":
		switch c := ev.Changes; {
		case c == nil:
		case c.Operation == "plan":
			t.nextPlan()
			t.summary = c.Add + c.Change + c.Remove
			t.planEnded = true
		default:
			// "Apply complete!" or "Destroy complete!"
			t.applied = true
		}
	case "apply_start", "apply_progress",
		"provision_start", "provision_progress", "provision_complete", "provision_errored":
		t.speak(addr, msg)
	case "apply_complete":
		if change {
			t.done++
		}
		t.quiet(addr)
	case "apply_errored":
		t.errored = addName(t.errored, addr)
		t.quiet(addr)
	case "diagnostic":
		if d := ev.Diagnostic; d != nil && d.Severity == "error" {
			s := d.Summary
			if d.Address != "" {
				s = d.Address + ": " + s
			}
			if first, _, _ := strings.Cut(strings.TrimSpace(d.Detail), "\n"); first != "" {
				s += ": " + first
			}
			t.errors = addName(t.errors, s)
		}
	}
	out := []byte(msg + "\n")
	if d := ev.Diagnostic; d != nil {
		if detail := strings.TrimSpace(d.Detail); detail != "" {
			out = append(out, detail+"\n"...)
		}
	}
	return out, true
}

// nextPlan starts the counts over when a plan comes after one that ended or
// after an apply. What failed stays: the notification names it for the whole
// run.
func (t *terraform) nextPlan() {
	if !t.planEnded && !t.applying && !t.applied {
		return
	}
	t.planned, t.summary, t.done = 0, -1, 0
	t.applying, t.applied, t.planEnded = false, false, false
	clear(t.running)
	t.order = t.order[:0]
}

// speak records what a resource being applied said last.
func (t *terraform) speak(addr, msg string) {
	if addr == "" {
		return
	}
	if _, ok := t.running[addr]; !ok && len(t.running) >= maxNames*10 {
		return
	}
	t.running[addr] = msg
	t.order = append(removeAddr(t.order, addr), addr)
}

func (t *terraform) quiet(addr string) {
	delete(t.running, addr)
	t.order = removeAddr(t.order, addr)
}

func removeAddr(order []string, addr string) []string {
	for i, a := range order {
		if a == addr {
			return append(order[:i], order[i+1:]...)
		}
	}
	return order
}

func (t *terraform) progress() *progress {
	if !t.seen {
		return nil
	}
	p := &progress{line: t.last, unit: "resources", phase: 1}
	// While resources are being applied, the card names the one that spoke
	// last, not a resource that just finished next to it.
	if n := len(t.order); n > 0 {
		p.line = t.running[t.order[n-1]]
	}
	if t.applied {
		p.phase = 2
	}
	if t.applying {
		p.phase = 2
		p.total = t.summary
		if p.total < 0 {
			p.total = t.planned
		}
		p.done = min(t.done, p.total)
	}
	if len(t.errored) > 0 {
		p.failures = append(p.failures, "Errored: "+strings.Join(t.errored, ", "))
	}
	p.failures = append(p.failures, t.errors...)
	return p
}

// tfJSON reports whether args turn on terraform's machine-readable UI.
func tfJSON(args []string) bool {
	for _, a := range args {
		if a == "-json" || a == "--json" {
			return true
		}
	}
	return false
}

// trimPrefixes drops the first of prefixes that s starts with.
func trimPrefixes(s string, prefixes ...string) string {
	for _, p := range prefixes {
		if t, ok := strings.CutPrefix(s, p); ok {
			return t
		}
	}
	return s
}

// firstLine is the first non-blank line of s.
func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			return t
		}
	}
	return ""
}
