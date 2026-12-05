package pane_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mac-lucky/pushward-cli/internal/pane"
	"github.com/mac-lucky/pushward-cli/internal/pane/panetest"
)

var testPlan = pane.Plan{Text: panetest.PlanText, File: panetest.PlanFile}

// waitPlan reads the dialog off p as the hook does.
func waitPlan(t *testing.T, p *panetest.Pane) (pane.Dialog, time.Time) {
	t.Helper()
	d, seen, err := pane.WaitPlan(context.Background(), p, testPlan, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return d, seen
}

func TestAnswerPicksARowByItsDigit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		if err := pane.Answer(context.Background(), p, d, seen, 1, ""); err != nil {
			t.Fatal(err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"2"}) {
			t.Errorf("keys %q", got)
		}
		if row, _, ok := p.Answered(); !ok || row != 1 {
			t.Errorf("answered %d %v", row, ok)
		}
	})
}

// Feedback goes into the last row: its digit gives it the focus, the text
// goes in as one paste, and Enter sends it.
func TestAnswerTypesFeedback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		if err := pane.Answer(context.Background(), p, d, seen, d.Feedback, "Name the\nfile plan2.txt \x1b[201~ instead"); err != nil {
			t.Fatal(err)
		}
		// One line, and no escape that could end the paste early.
		want := []string{"3", "paste:Name the file plan2.txt [201~ instead", "enter"}
		if got := p.Keys(); !slices.Equal(got, want) {
			t.Errorf("keys %q, want %q", got, want)
		}
		if row, text, ok := p.Answered(); !ok || row != 2 || text != "Name the file plan2.txt [201~ instead" {
			t.Errorf("answered %d %q %v", row, text, ok)
		}
	})
}

// Without text the feedback row sends none: Claude Code keeps planning.
func TestAnswerFeedbackRowWithoutText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		if err := pane.Answer(context.Background(), p, d, seen, d.Feedback, "  "); err != nil {
			t.Fatal(err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"3", "enter"}) {
			t.Errorf("keys %q", got)
		}
	})
}

// With the caret on the feedback row a digit would be typed into it, so the
// caret moves up off it first.
func TestAnswerMovesTheCaretOffTheFeedbackRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		_ = p.Key(context.Background(), "3")
		d, seen := waitPlan(t, p)
		if d.Caret != 2 {
			t.Fatalf("caret %d", d.Caret)
		}
		if err := pane.Answer(context.Background(), p, d, seen, 0, ""); err != nil {
			t.Fatal(err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"3", "up", "1"}) {
			t.Errorf("keys %q", got)
		}
		if row, _, _ := p.Answered(); row != 0 {
			t.Errorf("answered %d", row)
		}
	})
}

// A dialog with no feedback row: the digit alone answers.
func TestAnswerWithoutAFeedbackRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.New([]string{"Yes, and auto-accept edits", "Yes, and manually approve edits", "No, keep planning"}, false)
		d, seen := waitPlan(t, p)
		if d.Feedback != -1 {
			t.Fatalf("feedback row %d", d.Feedback)
		}
		if err := pane.Answer(context.Background(), p, d, seen, 2, ""); err != nil {
			t.Fatal(err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"3"}) {
			t.Errorf("keys %q", got)
		}
	})
}

// No key goes in until the dialog has been up for Settle: Claude Code drops
// one that comes while it draws.
func TestAnswerWaitsForTheDialogToSettle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		done := make(chan error, 1)
		go func() { done <- pane.Answer(context.Background(), p, d, seen, 0, "") }()
		time.Sleep(pane.Settle - time.Millisecond)
		synctest.Wait()
		if got := p.Keys(); len(got) != 0 {
			t.Errorf("pressed %q before the dialog settled", got)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"1"}) {
			t.Errorf("keys %q", got)
		}
	})
}

// The pane is read again before the first key: a dialog gone or another one
// up gets no key.
func TestAnswerRereadsBeforeTheFirstKey(t *testing.T) {
	bash, err := os.ReadFile(filepath.Join("testdata", "bash-dialog.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		change func(*panetest.Pane)
		want   error
	}{
		{"gone", (*panetest.Pane).Close, pane.ErrGone},
		{"changed", func(p *panetest.Pane) { p.Show(string(bash)) }, pane.ErrChanged},
		// The same dialog under a revised plan is another dialog.
		{"revised plan", func(p *panetest.Pane) { p.SetPlan("Create an empty file plan2.txt (touch plan2.txt).") }, pane.ErrChanged},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := panetest.Default()
				d, seen := waitPlan(t, p)
				c.change(p)
				if err := pane.Answer(context.Background(), p, d, seen, 0, ""); !errors.Is(err, c.want) {
					t.Fatalf("err %v, want %v", err, c.want)
				}
				if got := p.Keys(); len(got) != 0 {
					t.Errorf("pressed %q", got)
				}
			})
		})
	}
}

// A key the pane drops leaves the dialog up: that is ErrNotTaken, and no
// second key follows.
func TestAnswerReportsAKeyThatDidNotLand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		p.Drop(1)
		if err := pane.Answer(context.Background(), p, d, seen, 0, ""); !errors.Is(err, pane.ErrNotTaken) {
			t.Fatalf("err %v", err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"1"}) {
			t.Errorf("keys %q", got)
		}
	})
	// The feedback row's digit dropped: no paste and no Enter follow it.
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		p.Drop(1)
		if err := pane.Answer(context.Background(), p, d, seen, d.Feedback, "more tests"); !errors.Is(err, pane.ErrNotTaken) {
			t.Fatalf("err %v", err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"3"}) {
			t.Errorf("keys %q", got)
		}
	})
	// A paste that did not land is not sent with Enter.
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		d, seen := waitPlan(t, p)
		_ = p.Key(context.Background(), "3")
		p.Drop(1)
		if err := pane.Answer(context.Background(), p, d, seen, d.Feedback, "more tests"); !errors.Is(err, pane.ErrNotTaken) {
			t.Fatalf("err %v", err)
		}
		if got := p.Keys(); !slices.Equal(got, []string{"3", "paste:more tests"}) {
			t.Errorf("keys %q", got)
		}
	})
}

// A revised plan's dialog reads as the dialog asked by none of the rereads:
// the watch on the pane and the check before each key.
func TestShowingTellsARevisedPlanApart(t *testing.T) {
	ctx := context.Background()
	for _, plan := range []pane.Plan{testPlan, {File: panetest.PlanFile}} {
		p := panetest.Default()
		d, _, err := pane.WaitPlan(ctx, p, plan, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := pane.Showing(ctx, p, d); !ok || err != nil {
			t.Fatalf("plan %q: not showing the dialog asked (%v)", plan.Text, err)
		}
		p.SetPlan("Create an empty file plan2.txt (touch plan2.txt).")
		if ok, _ := pane.Showing(ctx, p, d); ok {
			t.Errorf("plan %q: a revised plan passed for the one asked", plan.Text)
		}
	}
}

// WaitPlan reads until the dialog is drawn, and gives up after its time.
func TestWaitPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panetest.Default()
		p.OnRead(func(n int, p *panetest.Pane) {
			if n == 1 {
				p.SetScreen("> working")
			} else {
				p.SetScreen("")
			}
		})
		start := time.Now()
		_, seen, err := pane.WaitPlan(context.Background(), p, testPlan, 5*time.Second)
		if err != nil || seen.Sub(start) <= 0 {
			t.Fatalf("seen after %s, %v", seen.Sub(start), err)
		}
		p.OnRead(nil)
		p.Close()
		if _, _, err := pane.WaitPlan(context.Background(), p, testPlan, 5*time.Second); !errors.Is(err, pane.ErrNoDialog) {
			t.Errorf("err %v", err)
		}
		if time.Since(start) < 5*time.Second {
			t.Errorf("gave up after %s", time.Since(start))
		}
	})
}
