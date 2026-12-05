package pane

// Reading Claude Code's plan dialog off a pane. The dialog is a numbered list
// with a caret on one row, drawn last; the choices are read as drawn, so the
// phone offers what this Claude Code version offers, in its words.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Choice is one row of a dialog: its key and its label as drawn.
type Choice struct {
	Key   string
	Label string
}

// Dialog is a numbered dialog as a pane draws it.
type Dialog struct {
	// Question is the paragraph right above the rows, its whitespace
	// collapsed.
	Question string
	// Choices are the rows, keyed 1, 2, 3 and on.
	Choices []Choice
	// Caret is the row the selection caret is on.
	Caret int
	// Feedback is the row that takes typed feedback, -1 for none.
	Feedback int

	// above is the text drawn above the rows, letters and digits only, and
	// mark the part of it a later read must still show to be this dialog:
	// the end of the plan it was read for.
	above, mark string
}

// Plan is what the hook knows of the plan: the ExitPlanMode tool input.
type Plan struct {
	Text string
	// File is the plan's file, which the dialog names under its rows.
	File string
}

const (
	space    = `[\s\p{Zs}\x{feff}]`
	nonSpace = `[^\s\p{Zs}\x{feff}]`
)

var (
	// A row: the caret on one of them, a digit, a dot, and the label, which
	// is empty while the feedback row has the focus and nothing in it.
	choiceLine = regexp.MustCompile(`^` + space + `*([>\x{276F}]` + space + `*)?([1-9])\.(?:` + space + `+(` + nonSpace + `.*?))?` + space + `*$`)
	// A rule across the pane: the dialog's edge, or the dashes around the
	// plan.
	ruleLine = regexp.MustCompile(`^[\x{2500}\x{2501}\x{254C}]{8,}$`)
	// The agent's own output, which ends what lies above the dialog.
	agentLine = regexp.MustCompile(`^` + space + `*[\x{23FA}\x{23BF}]`)
)

// aboveLines is how far above its rows the dialog's own text is looked at,
// and belowLines how far below them its footer.
const (
	aboveLines = 30
	belowLines = 4
)

// readDialog reads the dialog a pane shows, if it shows one.
func readDialog(screen string) (Dialog, bool) {
	d, _, _, ok := scanDialog(strings.Split(screen, "\n"))
	return d, ok
}

// scanDialog reads the last numbered run that starts at 1, counts up and has
// the caret on one of its rows, and the lines its first and last rows are
// on. A numbered list in the agent's reply, or in the plan, comes before it
// and has no caret.
func scanDialog(lines []string) (Dialog, int, int, bool) {
	var run []Choice
	first, last, caret := -1, -1, -1
	for i, line := range lines {
		m := choiceLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := m[2]
		switch {
		case key == "1":
			run, first, caret = nil, i, -1
		case len(run) == 0 || key != strconv.Itoa(len(run)+1):
			continue
		}
		if m[1] != "" {
			caret = len(run)
		}
		run = append(run, Choice{Key: key, Label: strings.TrimSpace(m[3])})
		last = i
	}
	if len(run) < 2 || caret < 0 {
		return Dialog{}, 0, 0, false
	}
	d := Dialog{Question: question(lines, first), Choices: run, Caret: caret, Feedback: -1, above: alnum(textAbove(lines, first))}
	return d, first, last, true
}

// textAbove is what the dialog draws above its first row: as far up as
// aboveLines, and no further than the agent's own output.
func textAbove(lines []string, first int) string {
	top := max(0, first-aboveLines)
	for i := first - 1; i >= top; i-- {
		if agentLine.MatchString(lines[i]) {
			top = i + 1
			break
		}
	}
	return strings.Join(lines[top:first], "\n")
}

// question is the paragraph right above the first row, as one line.
func question(lines []string, first int) string {
	i := first - 1
	for i >= 0 && strings.TrimSpace(lines[i]) == "" {
		i--
	}
	end := i + 1
	for i >= 0 && strings.TrimSpace(lines[i]) != "" && !isRule(lines[i]) {
		i--
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.Join(lines[i+1:end], " "), "\u2502", " ")), " ")
}

func isRule(line string) bool { return ruleLine.MatchString(strings.TrimSpace(line)) }

// ReadPlan reads the plan dialog off a pane's text. It reports false for any
// other dialog, and for none.
//
// A plan dialog is known by its rows (some start with "Yes", none is a bare
// "Yes" as in every tool's permission dialog, none is a question's free-text
// row) and by one of three marks: the plan's file named under the rows, the
// end of the plan's text above them, or the word "plan" there. Its last row
// takes typed feedback when its label says neither yes nor no ("Tell Claude
// what to change").
func ReadPlan(screen string, plan Plan) (Dialog, bool) {
	lines := strings.Split(screen, "\n")
	d, first, last, ok := scanDialog(lines)
	if !ok || !planRows(d.Choices) {
		return Dialog{}, false
	}
	above := textAbove(lines, first)
	below := strings.Join(lines[last+1:min(len(lines), last+1+belowLines)], "\n")
	end := planEnd(plan.Text)
	endShown := end != "" && strings.Contains(d.above, end)
	if !planFileShown(below, plan.File) && !endShown && !strings.Contains(strings.ToLower(above+" "+d.Question), "plan") {
		return Dialog{}, false
	}
	if l := strings.ToLower(d.Choices[len(d.Choices)-1].Label); !strings.HasPrefix(l, "yes") && !strings.HasPrefix(l, "no") {
		d.Feedback = len(d.Choices) - 1
	}
	// Every plan dialog has the same words and rows, so a revised plan's
	// would pass for this one: the plan's own end, or failing that the end
	// of what is drawn above the rows, tells them apart.
	d.mark = end
	if !endShown {
		r := []rune(d.above)
		d.mark = string(r[max(0, len(r)-markLen):])
	}
	return d, true
}

// planRows reports whether rows can be a plan dialog's.
func planRows(choices []Choice) bool {
	yes := false
	for _, c := range choices {
		l := strings.ToLower(c.Label)
		switch {
		case l == "yes":
			return false
		case strings.HasPrefix(l, "type something"), strings.HasPrefix(l, "chat about this"):
			return false
		case strings.HasPrefix(l, "yes"):
			yes = true
		}
	}
	return yes
}

// planFileShown reports whether the plan's file name is in text, which may
// have wrapped it.
func planFileShown(text, file string) bool {
	name := alnum(filepath.Base(file))
	return len(name) >= 8 && strings.Contains(alnum(text), name)
}

// planEnd is the end of the plan's last line of any length (a code fence or
// a table rule has none) as markdown is drawn, letters and digits only, so
// it is found however the line was wrapped; "" for none.
func planEnd(plan string) string {
	lines := strings.Split(plan, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if end := []rune(alnum(lines[i])); len(end) >= 8 {
			return string(end[max(0, len(end)-40):])
		}
	}
	return ""
}

// markLen is how much of the end of the text above the rows marks a plan
// whose own end is not drawn there.
const markLen = 80

// alnum is s with only its letters and digits.
func alnum(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}

// squash drops all whitespace, so a line the terminal wrapped still matches.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }

// Same reports whether d is still the dialog that asked was: the same
// question and rows, below the same plan. The feedback row's label is left
// out, since typing into it changes it, and so is the caret.
func (d Dialog) Same(asked Dialog) bool {
	if squash(d.Question) != squash(asked.Question) || len(d.Choices) != len(asked.Choices) {
		return false
	}
	if !strings.Contains(d.above, asked.mark) {
		return false
	}
	for i, c := range d.Choices {
		a := asked.Choices[i]
		if c.Key != a.Key || i != asked.Feedback && squash(c.Label) != squash(a.Label) {
			return false
		}
	}
	return true
}

// shows reports whether a row's label is text typed into it: the row shows
// as much of the text as fits.
func shows(label, text string) bool {
	l := squash(label)
	return l != "" && strings.HasPrefix(squash(text), l)
}
