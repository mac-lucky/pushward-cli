package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mac-lucky/pushward-cli/internal/cardtext"
)

// maxQuestions is the most steps one approval card walks through.
const maxQuestions = 10

const (
	deniedMessage  = "Denied from PushWard"
	timeoutMessage = "No answer from PushWard in time"
)

// permission answers a permission prompt: Claude Code's or Codex's
// PermissionRequest.
func (r *Runner) permission(ctx context.Context, agent Agent, in Input) []byte {
	if agent == Claude {
		switch in.ToolName {
		case "AskUserQuestion":
			// Answered from PreToolUse.
			return nil
		case "ExitPlanMode":
			// The dialog is up: PreToolUse left the plan to it (planAsk). In
			// a Rex or cmux pane its choices go to the phone and the answer
			// is typed into it; otherwise it stays on the terminal, with a
			// notice while away.
			if !r.planReview(ctx, in) {
				r.dialogNotice(ctx, in, "", planWaiting)
			}
			return nil
		}
	}
	if agent == Codex && in.autoReviewed() {
		// Codex asks its hooks before its own reviewer: an answer from the
		// phone would hold up what the reviewer settles by itself.
		r.logf("%s: Codex reviews this turn's approvals itself, nothing sent", in.slug())
		return nil
	}
	if r.atDesk(ctx) {
		return nil
	}
	dialog := ""
	if agent == Claude {
		// Before anything is sent, so the permission_prompt Claude Code sends
		// 6 seconds in finds it however slow the sends are: this hook tells
		// the user itself if the prompt is left in the terminal.
		dialog = r.addDialog(in)
	}
	sum := in.summarize()
	// Allowing asks for the phone to be unlocked: on Android anyone holding a
	// locked one can only refuse, and a locked iPhone asks before any button.
	opts := []option{{id: "allow", title: "Allow", label: "Allow", style: "primary", icon: "mdi:check", unlock: true}}
	// Claude Code applies the permission update it suggested when the
	// answer is "always"; Codex fails closed on one, so it gets no such
	// option.
	var always json.RawMessage
	if agent == Claude && len(in.Suggestions) > 0 {
		always = in.Suggestions[0]
		title, label := "Always", "Always allow"
		if sessionOnly(always) {
			title, label = "This session", "Allow for this session"
		}
		opts = append(opts, option{id: "always", title: title, label: label, style: "secondary", icon: "mdi:check-all", unlock: true})
	}
	opts = append(opts, option{id: "deny", title: "Deny", label: "Deny", style: "destructive", icon: "mdi:close", destructive: true})
	// One row, the tool and what it acts on; the repo is the card's source.
	var rows []detail
	if sum.row != nil {
		rows = append(rows, *sum.row)
	}
	rd := round{question: sum.state, title: agent.Name() + " asks", body: sum.text, options: opts, rows: rows}

	a := r.newAsk(agent, in)
	replies, out := a.run(ctx, []round{rd})
	switch {
	case out == answered:
		r.answerDialog(dialog)
		return permissionDecision(replies[0].option, always)
	case out == cancelled:
		// Esc in the terminal ended the turn, and the dialog with it.
		r.answerDialog(dialog)
	case out == timedOut && r.Opts.OnTimeout == "deny":
		return permissionDenied(timeoutMessage)
	case (out == timedOut || out == handedBack && !a.returned) && r.attended(agent):
		// Left in the terminal with the user away, and nothing on the phone
		// asks any more. Claude's permission_prompt takes the file above.
		r.heldNotice(ctx, agent, in, "", waitingText)
	}
	return nil
}

// attended reports whether a person could answer in the agent's terminal:
// Claude Code runs claude -p with CLAUDE_CODE_SESSION_ATTENDED=0 and denies
// a prompt the hook leaves there itself.
func (r *Runner) attended(agent Agent) bool {
	getenv := r.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return agent != Claude || getenv("CLAUDE_CODE_SESSION_ATTENDED") != "0"
}

// sessionOnly reports whether a permission update lasts only for the
// session: its destination is "session", as for the setMode acceptEdits
// Claude Code suggests for a file edit. One written to a settings file
// (addRules to localSettings, say) lasts, and keeps "Always".
func sessionOnly(update json.RawMessage) bool {
	var u struct {
		Destination string `json:"destination"`
	}
	return json.Unmarshal(update, &u) == nil && u.Destination == "session"
}

// questions answers Claude's AskUserQuestion from PreToolUse: one card walks
// through the questions, one step each.
func (r *Runner) questions(ctx context.Context, in Input) []byte {
	qs, err := in.questions()
	if err != nil || len(qs) == 0 || len(qs) > maxQuestions {
		r.logf("AskUserQuestion with %d questions is left to the terminal", len(qs))
		return nil
	}
	if r.atDesk(ctx) {
		return nil
	}
	for _, q := range qs {
		if q.MultiSelect {
			// Claude Code takes several answers to one question as their
			// labels joined with commas, but a card or a notification
			// answers one option per tap, so the terminal asks the whole
			// lot, starting with the first.
			r.logf("a question takes several answers, leaving it to the terminal")
			r.dialogNotice(ctx, in, qs[0].Question, "A question is waiting in the terminal")
			return nil
		}
	}
	answers, out := r.askQuestions(ctx, Claude, in, qs)
	switch {
	case out == answered:
		return questionsAnswered(in.ToolInput, qs, answers)
	case out == timedOut && r.Opts.OnTimeout == "deny":
		return preToolUseDenied(timeoutMessage)
	}
	return nil
}

// askQuestions asks the questions in order and returns the answer to each:
// the full label of the chosen option, or the text typed for Other.
func (r *Runner) askQuestions(ctx context.Context, agent Agent, in Input, qs []question) ([]string, outcome) {
	rounds := questionRounds(agent, qs, r.sealed())
	replies, out := r.newAsk(agent, in).run(ctx, rounds)
	if out != answered {
		return nil, out
	}
	answers := make([]string, len(replies))
	for i, rep := range replies {
		answers[i] = rounds[i].answer(rep)
	}
	return answers, answered
}

// questionRounds puts each question on the card as its text alone: a details
// row would show it on one line, cut short on the Lock Screen, and its value
// would read like an answer. In the notification an option's description
// goes on its action, under the button, and the body is the question. When
// sealed, the actions would carry the descriptions readable next to the
// encrypted text, so they stay in the body, a line each under the question,
// as they were before actions took them.
func questionRounds(agent Agent, qs []question, sealed bool) []round {
	steps := 0
	if len(qs) >= 2 {
		steps = len(qs)
	}
	rounds := make([]round, len(qs))
	for i, q := range qs {
		// Masked before and after the lines are joined: some patterns need the
		// raw rows, others (a curl -u split over lines) only match joined.
		asked := maskSecrets(oneLine(maskSecrets(q.Question)))
		rd := round{
			question: cut(asked, 256),
			other:    fmt.Sprintf("q%dother", i+1),
			steps:    steps,
		}
		if steps > 0 {
			rd.step = i + 1
		}
		rd.title = stepTitle(agent.Name()+" asks", rd.step, steps)
		lines := []string{oneLine(q.Question)}
		for j, o := range q.Options {
			label := oneLine(o.Label)
			if label == "" {
				label = fmt.Sprintf("Option %d", j+1)
			}
			opt := option{id: fmt.Sprintf("q%do%d", i+1, j+1), title: cut(maskSecrets(label), 24), label: o.Label}
			if d := oneLine(o.Description); d != "" {
				d = maskDescription(label, d)
				if sealed {
					lines = append(lines, label+": "+d)
				} else {
					opt.description = d
				}
			}
			if len(q.Options) >= 3 {
				// The card needs an icon on every option once there are
				// three; numbers read in order on its compact tiles.
				opt.icon = fmt.Sprintf("mdi:numeric-%d-circle", j+1)
			}
			rd.options = append(rd.options, opt)
		}
		if sealed {
			rd.body = cut(maskSecrets(strings.Join(lines, "\n")), bodyRunes)
		} else {
			rd.body = cutBytes(cut(asked, rd.bodyCap()), bodyBytes)
		}
		rounds[i] = rd
	}
	return rounds
}

// cutBytes is s cut at a rune boundary to at most n bytes.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// maskDescription masks an option's description with its label in front, as
// the line label: description, so a value only the label names ("Use
// existing token") is masked too, and returns the description's part, one
// line of at most 256 runes. When a match runs from the label into the
// description, the whole description is masked.
func maskDescription(label, d string) string {
	lead := maskSecrets(label) + ": "
	m, ok := strings.CutPrefix(maskSecrets(lead+d), lead)
	if !ok {
		return cardtext.Masked
	}
	return cut(oneLine(m), 256)
}

// answer is the text a reply gives the agent.
func (rd round) answer(rep reply) string {
	if rd.other != "" && rep.option == rd.other {
		if strings.TrimSpace(rep.text) == "" {
			return "Other"
		}
		return rep.text
	}
	for _, o := range rd.options {
		if o.id == rep.option {
			return o.label
		}
	}
	return ""
}

// The hook outputs. Claude Code and Codex read the same PermissionRequest
// shape; only Claude Code takes updatedPermissions.

type hookOutput struct {
	HookSpecificOutput any `json:"hookSpecificOutput"`
}

type permissionOutput struct {
	HookEventName string   `json:"hookEventName"`
	Decision      decision `json:"decision"`
}

type decision struct {
	Behavior           string            `json:"behavior"`
	UpdatedPermissions []json.RawMessage `json:"updatedPermissions,omitempty"`
	Message            string            `json:"message,omitempty"`
}

type preToolUseOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
	UpdatedInput             any    `json:"updatedInput,omitempty"`
}

func permissionDecision(option string, always json.RawMessage) []byte {
	switch option {
	case "allow":
		return encode(hookOutput{permissionOutput{"PermissionRequest", decision{Behavior: "allow"}}})
	case "always":
		if len(always) == 0 {
			return nil
		}
		return encode(hookOutput{permissionOutput{"PermissionRequest", decision{Behavior: "allow", UpdatedPermissions: []json.RawMessage{always}}}})
	case "deny":
		return permissionDenied(deniedMessage)
	}
	return nil
}

func permissionDenied(message string) []byte {
	return encode(hookOutput{permissionOutput{"PermissionRequest", decision{Behavior: "deny", Message: message}}})
}

func preToolUseDenied(reason string) []byte {
	return encode(hookOutput{preToolUseOutput{HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: reason}})
}

// questionsAnswered allows AskUserQuestion with the answers filled in:
// Claude Code shows no dialog then. The tool input goes back as it came,
// questions included, with answers keyed by each question's text.
func questionsAnswered(toolInput json.RawMessage, qs []question, answers []string) []byte {
	input, err := parseObject(toolInput)
	if err != nil {
		return nil
	}
	m := make(map[string]string, len(qs))
	for i, q := range qs {
		m[q.Question] = answers[i]
	}
	raw, err := marshal(m)
	if err != nil {
		return nil
	}
	input.set("answers", raw)
	return encode(hookOutput{preToolUseOutput{HookEventName: "PreToolUse", PermissionDecision: "allow", UpdatedInput: input}})
}

// ErrNoAnswer is a test card nobody answered in time.
var ErrNoAnswer = errors.New("no answer in time")

// SampleQuestions are what pushward agent test asks.
var SampleQuestions = []struct {
	Question, Header string
	Options          []questionOption
}{
	{"Which database should the demo use?", "Database", []questionOption{
		{"Postgres", "A server next to the app"},
		{"SQLite", "One file, nothing to run"},
		{"MySQL", "What production runs"},
	}},
	{"Run the migrations now?", "Migrations", []questionOption{
		{"Yes", "Before the demo starts"},
		{"Not yet", "Leave the schema as it is"},
	}},
	{"How should the release go out?", "Release", []questionOption{
		{"Tag and push", "Publish it right away"},
		{"Draft only", "Write the notes, publish nothing"},
		{"Skip it", "No release this time"},
	}},
}

// Answer is one question of a test and the answer it got.
type Answer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// Test asks SampleQuestions the way a Claude Code question is asked, and
// returns the answers. cwd names the card's source.
func (r *Runner) Test(ctx context.Context, cwd string) ([]Answer, error) {
	if err := r.CheckKey(ctx); err != nil {
		return nil, err
	}
	qs := make([]question, len(SampleQuestions))
	for i, s := range SampleQuestions {
		qs[i] = question{Question: s.Question, Header: s.Header, Options: s.Options}
	}
	toolInput, err := json.Marshal(map[string]any{"questions": qs})
	if err != nil {
		return nil, err
	}
	// A session of its own each run, so a test never meets the last one's
	// card.
	in := Input{SessionID: fmt.Sprintf("test-%d", time.Now().UnixNano()), Cwd: cwd, Event: "PreToolUse", ToolName: "AskUserQuestion", ToolInput: toolInput}
	answers, out := r.askQuestions(ctx, Claude, in, qs)
	switch out {
	case answered:
		res := make([]Answer, len(qs))
		for i, q := range qs {
			res[i] = Answer{q.Question, answers[i]}
		}
		return res, nil
	case timedOut:
		return nil, ErrNoAnswer
	case cancelled:
		return nil, ctx.Err()
	}
	return nil, errors.New("neither a card nor a notification could be sent")
}
