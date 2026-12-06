package run

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	// MaxSteps is the most steps a card takes, and MaxStepLabel the most
	// characters of a step's label: PushWard refuses a card past them.
	MaxSteps     = 64
	MaxStepLabel = 32
)

// templates are the templates --template takes. auto picks what reads best
// for the tool: terraform's bar, a steps card for two vagrant machines or
// more, declared steps, and the timer for everything else.
var templates = []string{"auto", "countdown", "generic", "steps"}

// CheckTemplate reports a template the run cannot draw for argv, read as
// o.Progress has it, before the command starts: a bar needs a count, and
// steps need a tool with steps of its own or the ones --step declares.
func CheckTemplate(o Options, argv []string) error {
	o = o.withDefaults()
	if !slices.Contains(templates, o.Template) {
		return fmt.Errorf("--template: want auto, countdown, generic or steps, got %q", o.Template)
	}
	if o.Step > 0 {
		if o.Template == "countdown" || o.Template == "generic" {
			return fmt.Errorf("--template %s: --step declares a steps card; use auto or steps", o.Template)
		}
		return nil
	}
	t := toolOf(o.Progress, argv)
	what := baseName(argv[0])
	switch low := strings.ToLower(what); {
	case o.Progress == "off":
		what = "a run with --progress off"
	case low == "terraform" || low == "tofu":
		what += " without -json"
	case low == "packer":
		what += " without -machine-readable"
	}
	switch {
	case o.Template == "generic" && t == toolPacker:
		return errors.New("--template generic: packer gives no count; use auto, countdown or steps")
	case o.Template == "generic" && t == toolPlain:
		return fmt.Errorf("--template generic: %s gives no count; use auto or countdown", what)
	case o.Template == "steps" && t == toolPlain:
		return fmt.Errorf("--template steps: %s has no steps of its own; declare them with --step N/M and --slug", what)
	}
	return nil
}

// tool is what the card reads the output as.
func (c *card) tool() toolKind {
	switch c.log.parse.(type) {
	case *terraform:
		return toolTerraform
	case *packer:
		return toolPacker
	case *vagrant:
		return toolVagrant
	}
	return toolPlain
}

// shape is the template the card draws now: the one --template asks for once
// the parser knows what it needs (the plan's total for a bar, the machines
// for vagrant's steps), and the timer until then. auto is the bar for
// terraform and steps for vagrant; declared steps are always steps.
func (c *card) shape(v view) string {
	if c.opts.Step > 0 {
		return "steps"
	}
	t := c.opts.Template
	if t == "auto" || t == "" {
		switch c.tool() {
		case toolTerraform:
			t = "generic"
		case toolVagrant:
			t = "steps"
		}
	}
	switch t {
	case "generic":
		if v.bar() {
			return "generic"
		}
	case "steps":
		if _, ok := c.steps(v); ok {
			return "steps"
		}
	}
	return "countdown"
}

// stepsAt is where a steps card is at a moment.
type stepsAt struct {
	total, current int
	labels         []string
	weights        []float64
	// fill is how full the current step is, which a card with weights
	// draws; below 0 for none.
	fill float64
	// sub is the count line, "4 of 6 resources".
	sub string
}

var (
	terraformSteps = []string{"Plan", "Apply"}
	packerSteps    = []string{"Build", "Provision", "Export"}
)

// steps is where the run is as a steps card, and false when it is none yet:
// the steps --step declares, terraform's Plan and Apply (Apply filled with
// the resources applied), packer's Build, Provision and Export, or one
// unlabelled step per vagrant machine once vagrant has named two or more.
// The machines go unlabelled: the line names the machine, and the Android
// card shows the line only when the steps have no labels.
func (c *card) steps(v view) (stepsAt, bool) {
	if c.opts.Step > 0 {
		return stepsAt{total: c.opts.Steps, current: c.opts.Step, labels: c.opts.StepLabels, fill: -1}, true
	}
	n := v.n
	switch c.tool() {
	case toolTerraform:
		s := stepsAt{total: 2, current: 1, labels: terraformSteps, weights: []float64{1, 1}, fill: -1}
		if n != nil && n.phase == 2 {
			s.current = 2
			if n.total > 0 {
				s.fill = min(float64(n.done)/float64(n.total), 1)
				s.sub = n.count(n.done)
			}
		}
		return s, true
	case toolPacker:
		s := stepsAt{total: 3, current: 1, labels: packerSteps, fill: -1}
		if n != nil {
			s.current = max(n.phase, 1)
		}
		return s, true
	case toolVagrant:
		if n == nil || n.total < 2 {
			return stepsAt{}, false
		}
		return stepsAt{total: n.total, current: min(n.done+1, n.total), sub: n.count(n.done), fill: -1}, true
	}
	return stepsAt{}, false
}

// label is the label of step i, or none when it has none.
func (s stepsAt) label(i int, none string) string {
	if i >= 1 && i <= len(s.labels) {
		if l := strings.TrimSpace(s.labels[i-1]); l != "" {
			return l
		}
	}
	return none
}

// stepsCard is the content of a steps card at s. The server merges it into
// what the card had, so what a timer or an earlier card on the same --slug
// left is cleared with a null: per-step arrays of another length would have
// the card refused.
func stepsCard(s stepsAt, state, sub string) map[string]any {
	content := map[string]any{
		"template":     "steps",
		"total_steps":  s.total,
		"current_step": s.current,
		"step_labels":  nil,
		"step_weights": nil,
		"step_rows":    nil,
		"step_colors":  nil,
		"progress":     nil,
		"state":        state,
		"subtitle":     nil,
		"icon":         "terminal",
		"accent_color": nil,
		// A steps card has no clock.
		"start_date": nil,
		"direction":  nil,
		"show_ruler": nil,
	}
	if len(s.labels) > 0 {
		content["step_labels"] = s.labels
	}
	if len(s.weights) > 0 {
		content["step_weights"] = s.weights
	}
	if s.fill >= 0 {
		content["progress"] = s.fill
	}
	if sub = shown(sub, maxState); sub != "" {
		content["subtitle"] = sub
	}
	return content
}

// runningSteps is a steps card while the command runs: the latest line as
// its state, or with --no-output the step's label.
func (c *card) runningSteps(v view, state string) map[string]any {
	s, _ := c.steps(v)
	if c.opts.NoOutput {
		state = s.label(s.current, state)
	}
	return stepsCard(s, state, s.sub)
}

// endSteps is a steps card's last content. A run that worked fills every
// step, with how long it took ("Done" alone for a declared step: one run
// sees only its own) and the count line or the last line; a terraform run
// that only planned ends at Plan, with Apply left empty. A failed or stopped
// one stays at the step it ended in, with what failed or the last line. A
// step that never filled is drawn whole in the outcome's colour on a card
// with weights.
func (c *card) endSteps(o outcome, v view, sub string) map[string]any {
	text, icon, color := o.style()
	s, _ := c.steps(v)
	state := o.lasted(text)
	switch {
	case o.success():
		s.current, s.fill = s.total, 1
		n := v.n
		switch {
		case c.opts.Step > 0:
			state = text
		case c.tool() == toolTerraform && (n == nil || n.phase < 2):
			s.current = 1
		case n != nil && n.total > 0:
			sub = n.count(n.total)
		}
	case len(s.weights) > 0 && s.fill < 0:
		s.fill = 1
	}
	if sub == "" {
		sub = v.line
	}
	content := stepsCard(s, state, sub)
	content["icon"], content["accent_color"] = icon, color
	return content
}

// between reports whether the run ends a declared step with more to come:
// its card stays up, at that step done, for the next run on the slug.
func (c *card) between(o outcome) bool {
	return c.opts.Step > 0 && c.opts.Step < c.opts.Steps && o.success()
}

// stepDone is what a run leaves on the card when it ends a declared step
// with more to come: the step done, "Build done", with the last line. The
// card is not ended; the next step's run picks it up, and PushWard ends it
// as stale an hour on when none comes.
func (c *card) stepDone(v view) map[string]any {
	s, _ := c.steps(v)
	s.fill = 1
	return stepsCard(s, s.label(s.current, fmt.Sprintf("Step %d", s.current))+" done", v.line)
}
