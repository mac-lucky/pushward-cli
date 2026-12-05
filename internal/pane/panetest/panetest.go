// Package panetest is a terminal pane for tests: it draws Claude Code's plan
// dialog and takes keys the way Claude Code does.
package panetest

import (
	"context"
	"strconv"
	"strings"
	"sync"
)

// The characters Claude Code draws the dialog with.
const (
	caret = "\u276F"
	rule  = "\u2500"
	dash  = "\u254C"
	out   = "\u23FA"
)

// Placeholder is what the feedback row says while nothing is typed in it.
const Placeholder = "Tell Claude what to change"

// PlanFile is the plan file the dialog names, as ExitPlanMode's input has it.
const PlanFile = "/home/u/.claude/plans/plan-a-one-step-steady-storm-of-519cf093.md"

// PlanText is the plan the dialog shows until SetPlan replaces it.
const PlanText = "Create an empty file plan.txt (touch plan.txt)."

// Pane shows the plan dialog of Claude Code 2.1.337, until it is answered.
// A digit answers its row, except the feedback row's, which it gives the
// focus; a digit typed while that row has the focus goes into it as text.
// Up and Down move the caret, a paste fills the focused feedback row, and
// Enter answers the row the caret is on. Answered, the dialog leaves the
// pane.
type Pane struct {
	mu       sync.Mutex
	rows     []string
	plan     string
	feedback bool
	caret    int
	typed    string
	up       bool
	screen   string
	answer   int
	text     string
	keys     []string
	drop     int
	reads    int
	onRead   func(n int, p *Pane)
	// VerifyErr is what Verify returns.
	VerifyErr error
	// OnVerify, when set, runs inside Verify before it returns.
	OnVerify func()
	// ReadErr, when set, fails every read.
	ReadErr error
}

// New draws the dialog with rows, the last of which takes feedback when
// feedback is set.
func New(rows []string, feedback bool) *Pane {
	return &Pane{rows: rows, plan: PlanText, feedback: feedback, up: true, answer: -1}
}

// Default is the dialog as Claude Code 2.1.337 draws it.
func Default() *Pane {
	return New([]string{"Yes, and use auto mode", "Yes, manually approve edits", Placeholder}, true)
}

func (p *Pane) String() string { return "test pane" }

func (p *Pane) Verify(context.Context) error {
	if p.OnVerify != nil {
		p.OnVerify()
	}
	return p.VerifyErr
}

// Drop makes the pane ignore the next n keys, as Claude Code drops a key
// that comes while it draws.
func (p *Pane) Drop(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drop = n
}

// Show replaces what the pane shows with screen; "" draws the dialog again.
func (p *Pane) Show(screen string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.screen = screen
}

// Close takes the dialog off the pane, as an answer in the terminal does.
func (p *Pane) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up = false
}

// SetPlan shows another plan above the same dialog, as a revised plan's
// dialog does, up again and unanswered.
func (p *Pane) SetPlan(plan string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.plan, p.up, p.caret, p.typed, p.answer, p.text = plan, true, 0, "", -1, ""
}

// OnRead runs f, under the pane's lock, before each read, with its number
// from 1.
func (p *Pane) OnRead(f func(n int, p *Pane)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onRead = f
}

// SetScreen is Show for an OnRead function, which holds the lock.
func (p *Pane) SetScreen(screen string) { p.screen = screen }

// Keys is every key pressed, and every paste as "paste:<text>", in order.
func (p *Pane) Keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
}

// Answered is the row the dialog was answered with, from 0, and the
// feedback sent with it; ok is false while it is unanswered.
func (p *Pane) Answered() (row int, text string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.answer, p.text, p.answer >= 0
}

// Reads is how many times the pane was read.
func (p *Pane) Reads() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads
}

func (p *Pane) Read(context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	if p.onRead != nil {
		p.onRead(p.reads, p)
	}
	if p.ReadErr != nil {
		return "", p.ReadErr
	}
	if p.screen != "" {
		return p.screen, nil
	}
	return p.draw(), nil
}

func (p *Pane) draw() string {
	lines := []string{
		out + " Updated plan",
		"",
		strings.Repeat(rule, 80),
		" Ready to code?",
		" Here is Claude's plan:",
		"",
		strings.Repeat(dash, 80),
		" " + p.plan,
		strings.Repeat(dash, 80),
		"",
		strings.Repeat(rule, 80),
	}
	if !p.up {
		return strings.Join(append(lines[:2], out+" Approved Claude's plan", "", "> "), "\n")
	}
	lines = append(lines, " Would you like to proceed?", "")
	for i, label := range p.rows {
		if p.feedback && i == len(p.rows)-1 && p.typed != "" {
			label = p.typed
		}
		mark := "   "
		if i == p.caret {
			mark = " " + caret + " "
		}
		lines = append(lines, mark+strconv.Itoa(i+1)+". "+label)
	}
	if p.feedback {
		lines = append(lines, "      shift+tab to approve with this feedback")
	}
	lines = append(lines, "", " ctrl+g to edit in VS Code \u00B7 ~/.claude/plans/plan-a-one-step-steady-storm-of-519cf093.md")
	return strings.Join(lines, "\n")
}

func (p *Pane) Key(_ context.Context, key string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append(p.keys, key)
	if !p.up || p.screen != "" {
		return nil
	}
	if p.drop > 0 {
		p.drop--
		return nil
	}
	last := len(p.rows) - 1
	onFeedback := p.feedback && p.caret == last
	switch key {
	case "up":
		p.caret = max(0, p.caret-1)
	case "down":
		p.caret = min(last, p.caret+1)
	case "enter":
		p.answer, p.up = p.caret, false
		if onFeedback {
			p.text = p.typed
		}
	default:
		n, err := strconv.Atoi(key)
		switch {
		case onFeedback:
			p.typed += key
		case err != nil || n < 1 || n > len(p.rows):
		case p.feedback && n-1 == last:
			p.caret = last
		default:
			p.caret, p.answer, p.up = n-1, n-1, false
		}
	}
	return nil
}

func (p *Pane) Paste(_ context.Context, text string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = append(p.keys, "paste:"+text)
	if !p.up || p.screen != "" {
		return nil
	}
	if p.drop > 0 {
		p.drop--
		return nil
	}
	if p.feedback && p.caret == len(p.rows)-1 {
		p.typed += text
	}
	return nil
}
