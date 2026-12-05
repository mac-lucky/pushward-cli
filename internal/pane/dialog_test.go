package pane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The screens in testdata are Claude Code's dialogs as Rex captured them.

func screen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const capturedPlan = "Create an empty file plan.txt in /tmp/demo (e.g. touch plan.txt).\nVerify with ls -l plan.txt (size 0).\n"

var capturedFile = "/home/u/.claude/plans/plan-a-one-step-steady-storm-of-519cf093.md"

func labels(d Dialog) []string {
	var out []string
	for _, c := range d.Choices {
		out = append(out, c.Key+". "+c.Label)
	}
	return out
}

func TestReadPlanReadsTheDialogsOwnChoices(t *testing.T) {
	for _, c := range []struct {
		file     string
		question string
		labels   []string
		caret    int
		feedback int
	}{
		{"plan-2.1.337.txt", "Would you like to proceed?",
			[]string{"1. Yes, and use auto mode", "2. Yes, manually approve edits", "3. Tell Claude what to change"}, 0, 2},
		{"plan-2.1.337-feedback-row.txt", "Would you like to proceed?",
			[]string{"1. Yes, and use auto mode", "2. Yes, manually approve edits", "3. Tell Claude what to change"}, 2, 2},
		{"plan-2.1.337-feedback-typed.txt", "Would you like to proceed?",
			[]string{"1. Yes, and use auto mode", "2. Yes, manually approve edits", "3. Name the file plan2.txt instead"}, 2, 2},
		{"plan-clear-context.txt", "Claude has written up a plan and is ready to execute. Would you like to proceed?",
			[]string{"1. Yes, clear context (6% used) and use auto mode", "2. Yes, and use auto mode", "3. Yes, manually approve edits", "4. Tell Claude what to change"}, 0, 3},
		// No feedback row: the last row only says no.
		{"plan-keep-planning.txt", "Claude has written up a plan and is ready to execute. Would you like to proceed?",
			[]string{"1. Yes, and auto-accept edits", "2. Yes, and manually approve edits", "3. No, keep planning"}, 0, -1},
		// A plan longer than the screen: known by its file under the rows.
		{"plan-long.txt", "Would you like to proceed?",
			[]string{"1. Yes, and use auto mode", "2. Yes, manually approve edits", "3. Tell Claude what to change"}, 0, 2},
	} {
		t.Run(c.file, func(t *testing.T) {
			d, ok := ReadPlan(screen(t, c.file), Plan{Text: capturedPlan, File: capturedFile})
			if !ok {
				t.Fatal("no plan dialog")
			}
			if got := labels(d); !slices.Equal(got, c.labels) {
				t.Errorf("choices %q", got)
			}
			if d.Question != c.question || d.Caret != c.caret || d.Feedback != c.feedback {
				t.Errorf("question %q caret %d feedback %d", d.Question, d.Caret, d.Feedback)
			}
		})
	}
}

// A long plan pushes the dialog's title off the screen read; the plan's file
// under the rows, or the end of its text above them, still marks it.
func TestReadPlanKnowsALongPlanByItsFileOrItsEnd(t *testing.T) {
	long := screen(t, "plan-long.txt")
	if _, ok := ReadPlan(long, Plan{}); ok {
		t.Fatal("a long plan with nothing to know it by passed")
	}
	if _, ok := ReadPlan(long, Plan{File: capturedFile}); !ok {
		t.Error("not known by its file")
	}
	if _, ok := ReadPlan(long, Plan{Text: "# Move the build\n\n**Done** when the pipeline is `green` on main.\n\n```\n"}); !ok {
		t.Error("not known by the end of its text")
	}
	if _, ok := ReadPlan(long, Plan{Text: "# Move the build\n\nDone when the tests pass.\n"}); ok {
		t.Error("known by another plan's end")
	}
}

// Any other dialog is not the plan's: a tool's permission dialog (which
// always has a bare Yes, whatever its command says about plans), a question,
// or the pane after the plan went.
func TestReadPlanTakesNoOtherDialog(t *testing.T) {
	for _, file := range []string{"bash-dialog.txt", "question-dialog.txt", "after-plan.txt"} {
		if d, ok := ReadPlan(screen(t, file), Plan{Text: capturedPlan, File: capturedFile}); ok {
			t.Errorf("%s read as a plan: %q", file, labels(d))
		}
	}
	// A numbered list without a caret is the agent's reply, not a dialog.
	if _, ok := ReadPlan("Plan:\n1. Yes, do it\n2. Yes, later\n", Plan{}); ok {
		t.Error("a list read as a dialog")
	}
}

// The dialog stays the same while the caret moves and while feedback is
// typed into its last row; another dialog is not.
func TestSameDialog(t *testing.T) {
	plan := Plan{Text: capturedPlan, File: capturedFile}
	asked, _ := ReadPlan(screen(t, "plan-2.1.337.txt"), plan)
	for _, file := range []string{"plan-2.1.337.txt", "plan-2.1.337-feedback-row.txt", "plan-2.1.337-feedback-typed.txt"} {
		d, ok := readDialog(screen(t, file))
		if !ok || !d.Same(asked) {
			t.Errorf("%s is not the same dialog", file)
		}
	}
	for _, file := range []string{"bash-dialog.txt", "plan-clear-context.txt", "plan-keep-planning.txt"} {
		if d, ok := readDialog(screen(t, file)); ok && d.Same(asked) {
			t.Errorf("%s passed for the plan asked", file)
		}
	}
	// A revised plan is drawn with the same dialog, its own text above it.
	revised := strings.Replace(screen(t, "plan-2.1.337-feedback-typed.txt"), "plan.txt (size 0)", "plan2.txt (size 0)", 1)
	if d, ok := readDialog(revised); !ok || d.Same(asked) {
		t.Errorf("a revised plan passed for the plan asked (read %v)", ok)
	}
}

// A plan whose own end is not drawn above the rows is told apart by what is
// drawn there.
func TestSameDialogWithoutThePlansEnd(t *testing.T) {
	long := screen(t, "plan-long.txt")
	asked, ok := ReadPlan(long, Plan{File: capturedFile})
	if !ok {
		t.Fatal("no plan dialog")
	}
	if d, ok := readDialog(long); !ok || !d.Same(asked) {
		t.Error("the same screen is not the same dialog")
	}
	revised := strings.Replace(long, "Done when the pipeline is green on main.", "Done when the pipeline is green on a branch.", 1)
	if d, ok := readDialog(revised); !ok || d.Same(asked) {
		t.Errorf("a revised plan passed for the plan asked (read %v)", ok)
	}
}
