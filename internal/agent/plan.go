package agent

// Claude Code's plan review, answered from the phone, in one of two ways.
//
// In a Rex or cmux pane the hook reads the dialog's own choices off the
// pane, asks them on the phone, and types the answer into the dialog
// (planReview): that offers every choice, such as going on in auto mode.
// Claude Code draws the dialog while its PermissionRequest hook runs and
// takes keys there meanwhile; the hook then returns nothing.
//
// In any other terminal the PreToolUse hook asks before there is a dialog
// (planAsk), and its decision approves the plan or sends it back.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/mac-lucky/pushward-cli/internal/pane"
)

const (
	// planDrawn is how long the hook waits for the plan dialog to be drawn:
	// it can start before the dialog is.
	planDrawn = 5 * time.Second
	// paneEvery is how often the pane is read while the plan waits on the
	// phone, and paneFails how many failed reads in a row give the pane up.
	paneEvery = 2 * time.Second
	paneFails = 3
	// planOther is the id of the notification's typed answer: feedback on
	// the plan.
	planOther = "other"
	// planWaiting is the notice for a plan left in the terminal.
	planWaiting = "A plan is waiting for your review in the terminal"
)

// approval is what planAsk asks: the dialog's choices a hook can give. The
// last one sends the plan back, with what the user typed.
var approval = pane.Dialog{
	Choices:  []pane.Choice{{Key: "1", Label: "Yes, approve the plan"}, {Key: "2", Label: "Tell Claude what to change"}},
	Feedback: 1,
}

const (
	planSentBack = "The user reviewed the plan on their phone and wants it changed before you start: "
	planKept     = "The user reviewed the plan on their phone and wants to keep planning. They gave no reason: ask them what to change, and do not present the plan again before they answer."
)

// planAsk answers a plan review from PreToolUse, before Claude Code draws
// its dialog. It returns nil, which leaves the plan to the dialog and to
// planReview, in a pane that runs this agent, at the desk, with notices off,
// and whenever nobody answered. So does a call that asks no person: one with
// no plan or out of plan mode, or one of an agent inside the session, whose
// lead decides.
func (r *Runner) planAsk(ctx context.Context, in Input) []byte {
	plan := in.plan()
	if strings.TrimSpace(plan.Text) == "" || in.PermissionMode != "plan" || in.AgentID != "" {
		return nil
	}
	if r.Opts.Notices == "off" || !r.attended(Claude) || r.atDesk(ctx) || r.inPane(ctx) {
		return nil
	}
	replies, out := r.newAsk(Claude, in).run(ctx, []round{planRound(plan.Text, approval)})
	if out != answered {
		return nil
	}
	switch row, text := planChoice(approval, replies[0]); {
	case row == 0:
		return encode(hookOutput{preToolUseOutput{HookEventName: "PreToolUse", PermissionDecision: "allow", UpdatedInput: in.ToolInput}})
	case row != approval.Feedback:
		return nil
	case strings.TrimSpace(text) == "":
		return preToolUseDenied(planKept)
	default:
		return preToolUseDenied(planSentBack + text)
	}
}

// inPane reports whether planReview can answer in the pane the agent runs
// in.
func (r *Runner) inPane(ctx context.Context) bool {
	if r.Opts.Pane == "off" || r.Pane == nil {
		return false
	}
	p := r.Pane()
	return p != nil && p.Verify(ctx) == nil
}

// plan reads ExitPlanMode's tool input.
func (in Input) plan() pane.Plan {
	var ti struct {
		Plan string `json:"plan"`
		File string `json:"planFilePath"`
	}
	_ = json.Unmarshal(in.ToolInput, &ti)
	return pane.Plan{Text: ti.Plan, File: ti.File}
}

// planReview takes a plan review to the phone through the pane the agent
// runs in, and reports whether it did. It does nothing, and the plan gets
// the notice as before, unless the pane is on (--pane auto), notices are
// not off, a person could answer in the terminal, the pane is found and the
// user is away. Past that point it ends with the same notice whenever the
// answer cannot go into the dialog, once: a pane that does not run this
// agent in its foreground included.
func (r *Runner) planReview(ctx context.Context, in Input) bool {
	if r.Opts.Pane == "off" || r.Opts.Notices == "off" || r.Pane == nil || !r.attended(Claude) {
		return false
	}
	p := r.Pane()
	if p == nil {
		return false
	}
	slug := in.slug()
	if r.atDesk(ctx) {
		return false
	}
	start := time.Now()
	// Before the pane is checked or anything is sent, as for a permission
	// prompt: Verify can take seconds, and the permission_prompt Claude Code
	// sends 6 seconds into the dialog must find the file; this hook sends the
	// notice itself if the plan is left in the terminal.
	dialog := r.addDialog(in)
	if err := p.Verify(ctx); err != nil {
		r.logf("%s: plan: %s does not run this agent in its foreground, leaving the plan to the terminal", slug, p)
		r.leftNotice(ctx, in, dialog, "", planWaiting)
		return true
	}
	plan := in.plan()
	asked, seen, err := pane.WaitPlan(ctx, p, plan, planDrawn)
	if err != nil {
		r.logf("%s: plan: no plan dialog to read on %s, leaving it to the terminal", slug, p)
		r.leftNotice(ctx, in, dialog, "", planWaiting)
		return true
	}
	r.logf("%s: plan: read %d choices off %s", slug, len(asked.Choices), p)
	rd := planRound(plan.Text, asked)

	a := r.newAsk(Claude, in)
	a.deadline = start.Add(r.Opts.MaxWait)
	actx, stop := context.WithCancel(ctx)
	watched := make(chan paneEnd, 1)
	go func() { watched <- r.watchPlan(actx, slug, p, asked, stop) }()
	replies, out := a.run(actx, []round{rd})
	stop()
	end := <-watched

	switch {
	case out == answered:
		row, text := planChoice(asked, replies[0])
		keys := &typing{Host: p, hold: r.HoldIdle}
		err := pane.Answer(ctx, keys, asked, seen, row, text)
		keys.done()
		switch {
		case err == nil:
			r.logf("%s: plan: typed the answer into the dialog", slug)
			r.answerDialog(dialog)
		case errors.Is(err, pane.ErrGone):
			r.logf("%s: plan: answered in the terminal first, nothing typed", slug)
			r.answerDialog(dialog)
		default:
			r.logf("%s: plan: the answer could not be typed (%s), leaving it to the terminal", slug, paneFailure(err))
			r.leftNotice(ctx, in, dialog, "", planWaiting)
		}
	case end == paneGone:
		r.logf("%s: plan: answered in the terminal, took the card back", slug)
		r.answerDialog(dialog)
	case out == cancelled && end == paneStopped:
		// The hook was stopped.
		r.answerDialog(dialog)
	case out == handedBack && a.returned:
		// Back at the desk, where the dialog waits.
	default:
		// No answer in time, nothing to ask on, or the pane could not be
		// read any more.
		r.leftNotice(ctx, in, dialog, "", planWaiting)
	}
	return true
}

// typing is the pane as the answer is typed into it. From the first key it
// holds the idle time of the agent's terminal, where Claude Code reads the
// keys as a person's: an answer from the phone must not count as the user
// back at the desk for the prompts that follow.
type typing struct {
	pane.Host
	hold    IdleHold
	release func()
}

func (t *typing) Key(ctx context.Context, key string) error {
	t.start(ctx)
	return t.Host.Key(ctx, key)
}

func (t *typing) Paste(ctx context.Context, text string) error {
	t.start(ctx)
	return t.Host.Paste(ctx, text)
}

func (t *typing) start(ctx context.Context) {
	if t.hold != nil && t.release == nil {
		t.release = t.hold(ctx)
	}
}

// done puts the idle time back once the keys are in.
func (t *typing) done() {
	if t.release != nil {
		t.release()
	}
}

// paneFailure names why an answer could not be typed, for the log.
func paneFailure(err error) string {
	switch {
	case errors.Is(err, pane.ErrChanged):
		return "another dialog was up"
	case errors.Is(err, pane.ErrNotTaken):
		return "a key did not land"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err.Error()
	}
	return "the pane could not be reached"
}

// paneEnd is how a watch on the pane ended.
type paneEnd int

const (
	// paneStopped: the ask ended first.
	paneStopped paneEnd = iota
	// paneGone: the dialog left the pane.
	paneGone
	// paneLost: the pane could not be read.
	paneLost
)

// watchPlan reads the pane while the plan waits on the phone. The terminal
// wins: when the dialog is off the pane on two reads in a row (answered
// there, Esc, the turn ended) it stops the ask, which takes the card and the
// notification back. So does a pane that cannot be read any more, since the
// answer could not be typed into it.
func (r *Runner) watchPlan(ctx context.Context, slug string, p pane.Host, asked pane.Dialog, stop func()) (end paneEnd) {
	defer func() {
		// A panic here would end the process with exit 2.
		if recover() != nil {
			r.logf("%s: plan: internal error while watching the pane", slug)
			end = paneLost
		}
		if end != paneStopped {
			stop()
		}
	}()
	t := time.NewTicker(paneEvery)
	defer t.Stop()
	gone, fails := 0, 0
	for {
		select {
		case <-ctx.Done():
			return paneStopped
		case <-t.C:
		}
		showing, err := pane.Showing(ctx, p, asked)
		switch {
		case ctx.Err() != nil:
			return paneStopped
		case err != nil:
			if fails++; fails >= paneFails {
				r.logf("%s: plan: the pane cannot be read, leaving the plan to the terminal", slug)
				return paneLost
			}
		case showing:
			gone, fails = 0, 0
		default:
			fails = 0
			if gone++; gone >= 2 {
				return paneGone
			}
		}
	}
}

// planRound asks the plan dialog's choices in its own words. Going ahead
// with the plan lets the agent work, so like Allow every row asks for the
// phone to be unlocked, but the one that takes feedback and one that says
// no, which keep it planning. The feedback row is a button on the card,
// which sends none, and in the notification the action that takes typed
// text.
func planRound(plan string, d pane.Dialog) round {
	state, body := planSummary(plan)
	rd := round{question: state, title: Claude.Name() + " has a plan", body: body}
	for i, c := range d.Choices {
		label := oneLine(c.Label)
		if label == "" {
			label = fmt.Sprintf("Option %d", i+1)
		}
		o := option{id: "p" + c.Key, title: cut(maskSecrets(label), 24), label: label}
		if len(d.Choices) >= 3 {
			o.icon = fmt.Sprintf("mdi:numeric-%d-circle", i+1)
		}
		o.unlock = i != d.Feedback && !refuses(label)
		rd.options = append(rd.options, o)
	}
	if d.Feedback >= 0 {
		o := rd.options[d.Feedback]
		rd.other, rd.otherFor = planOther, o.id
		rd.otherTitle = cut(oneLine(maskSecrets(o.label)), 64)
		rd.otherHint = "What should change"
	}
	return rd
}

// refuses reports whether a label starts with the word no.
func refuses(label string) bool {
	rest, ok := strings.CutPrefix(strings.ToLower(label), "no")
	return ok && (rest == "" || !unicode.IsLetter([]rune(rest)[0]))
}

// planChoice is the row a reply picks, and the feedback typed with it.
func planChoice(d pane.Dialog, rep reply) (int, string) {
	if rep.option == planOther {
		return d.Feedback, rep.text
	}
	for i, c := range d.Choices {
		if "p"+c.Key == rep.option {
			return i, ""
		}
	}
	return -1, ""
}

// planSummary is the start of the plan: its first line for the card, a
// heading's marks taken off, and its first lines for the notification,
// masked like every other text the hook sends.
func planSummary(plan string) (state, body string) {
	var lines []string
	for l := range strings.SplitSeq(plan, "\n") {
		if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#")); l != "" {
			lines = append(lines, l)
		}
		if len(lines) == 6 {
			break
		}
	}
	if len(lines) == 0 {
		return "A plan to review", "A plan is waiting for your review"
	}
	masked := maskSecrets(strings.Join(lines, "\n"))
	first, _, _ := strings.Cut(masked, "\n")
	return cut(oneLine(first), 256), cut(masked, 256)
}
