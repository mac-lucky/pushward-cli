package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// turnContext marks a rollout line that says how a turn runs. Quotes inside a
// message are escaped, so no text of the session looks like it.
var turnContext = []byte(`"type":"turn_context"`)

// autoReviewed reports whether Codex sends this turn's approvals to its own
// reviewer, the default for many sessions since Codex 0.180. The hook's input
// does not say so, but the session's rollout file does: the last
// turn_context with this turn's id. The reviewer decides only under the
// on-request and granular approval policies; under any other one Codex asks
// the user although it names a reviewer. Anything else (no file, no such turn,
// a Codex that writes no reviewer) counts as no, and the phone is asked.
func (in Input) autoReviewed() bool {
	if in.Transcript == "" || in.TurnID == "" {
		return false
	}
	f, err := os.Open(in.Transcript) // #nosec G304 -- the session file Codex names in the hook's input
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	reviewed := false
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadSlice('\n')
		if bytes.Contains(line, turnContext) {
			var item struct {
				Type    string `json:"type"`
				Payload struct {
					TurnID   string          `json:"turn_id"`
					Reviewer string          `json:"approvals_reviewer"`
					Policy   json.RawMessage `json:"approval_policy"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &item) == nil && item.Type == "turn_context" && item.Payload.TurnID == in.TurnID {
				p := item.Payload
				// guardian_subagent is its older name. Granular is an object.
				reviewed = (p.Reviewer == "auto_review" || p.Reviewer == "guardian_subagent") &&
					(string(p.Policy) == `"on-request"` || bytes.HasPrefix(p.Policy, []byte(`{"granular"`)))
			}
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			// The rest of a line longer than the buffer, which a turn_context
			// never is.
		case errors.Is(err, io.EOF):
			return reviewed
		case err != nil:
			return false
		}
	}
}
