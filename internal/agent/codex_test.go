package agent

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Codex asks its hooks before its own reviewer, so a turn that has one is
// left to it. The rollout file says which: its last word on this turn.
func TestCodexLeftToItsReviewer(t *testing.T) {
	turn := func(id, reviewer string) string {
		return `{"timestamp":"2026-12-29T01:00:00Z","type":"turn_context","payload":{"turn_id":"` + id + `","approval_policy":"on-request","approvals_reviewer":"` + reviewer + `"}}`
	}
	said := `{"type":"response_item","payload":{"text":"\"type\":\"turn_context\",\"turn_id\":\"turn-1\",\"approvals_reviewer\":\"auto_review\"}"}}`
	for name, c := range map[string]struct {
		rollout []string
		silent  bool
	}{
		"reviewed":                   {[]string{turn("turn-0", "user"), turn("turn-1", "auto_review")}, true},
		"by its older name":          {[]string{turn("turn-1", "guardian_subagent")}, true},
		"after a line of 3 MB":       {[]string{strings.Repeat("x", 3<<20), turn("turn-1", "auto_review")}, true},
		"asks the user":              {[]string{turn("turn-0", "auto_review"), turn("turn-1", "user")}, false},
		"changed during the turn":    {[]string{turn("turn-1", "auto_review"), turn("turn-1", "user")}, false},
		"another turn's reviewer":    {[]string{turn("turn-0", "auto_review")}, false},
		"no reviewer written":        {[]string{`{"type":"turn_context","payload":{"turn_id":"turn-1"}}`}, false},
		"only quoted in the session": {[]string{said}, false},
		"granular":                   {[]string{strings.Replace(turn("turn-1", "auto_review"), `"on-request"`, `{"granular":{"sandbox_approval":true,"rules":true,"mcp_elicitations":true}}`, 1)}, true},
		"untrusted, so Codex asks":   {[]string{strings.Replace(turn("turn-1", "auto_review"), `"on-request"`, `"untrusted"`, 1)}, false},
		"a line still being written": {[]string{turn("turn-1", "auto_review"), turn("turn-1", "user")[:90]}, true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(c.rollout, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			in := strings.Replace(codexPermission, `"transcript_path":null`, `"transcript_path":`+strconv.Quote(path), 1)
			f := newFakeAPI()
			f.cardAnswer = answerCard("allow", time.Second)
			out, logs := run(t, f, away(), nil, Codex, in)
			if silent := out == "" && len(f.calls) == 0; silent != c.silent {
				t.Errorf("stdout %q, %d calls\n%s", out, len(f.calls), logs)
			}
		})
	}
	// A file that is not there says nothing, so the phone is asked.
	f := newFakeAPI()
	f.cardAnswer = answerCard("allow", time.Second)
	in := strings.Replace(codexPermission, `"transcript_path":null`, `"transcript_path":"/nowhere/rollout.jsonl"`, 1)
	if out, _ := run(t, f, away(), nil, Codex, in); out != allowOut {
		t.Errorf("stdout %q", out)
	}
}
