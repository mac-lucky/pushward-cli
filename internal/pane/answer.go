package pane

// Answering the plan dialog with keys. The pane is read again before every
// key, and a key goes in only while the pane still shows the dialog that was
// asked: an answer that comes minutes later must not land in whatever the
// pane shows by then. After each key the pane is read until it shows what
// the key did, and a key that did nothing is never followed by another.

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
)

const (
	// Settle is how long a dialog must have been on the pane before it
	// takes a key: Claude Code drops a key that comes while it draws the
	// dialog.
	Settle = time.Second
	// verifyWait is how long the pane has to show what a key did, and
	// verifyEvery how often it is read meanwhile; it redraws within a frame
	// or two.
	verifyWait  = 2 * time.Second
	verifyEvery = 50 * time.Millisecond
	// drawnEvery paces the reads while the hook waits for the dialog.
	drawnEvery = 200 * time.Millisecond
	// textMax bounds the feedback typed into the dialog.
	textMax = 2000
)

var (
	// ErrNoDialog: the pane did not show the plan dialog in time.
	ErrNoDialog = errors.New("no plan dialog on the pane")
	// ErrGone: the dialog was off the pane before any key went in.
	ErrGone = errors.New("the dialog is no longer on the pane")
	// ErrChanged: the pane showed another dialog before any key went in.
	ErrChanged = errors.New("the pane shows another dialog")
	// ErrNotTaken: a key did not do what it was pressed for.
	ErrNotTaken = errors.New("the pane did not take the answer")
)

// WaitPlan reads the pane until it shows the plan dialog, for as long as
// within: the hook can start before the dialog is drawn. It returns the
// dialog and when it was first seen.
func WaitPlan(ctx context.Context, h Host, plan Plan, within time.Duration) (Dialog, time.Time, error) {
	deadline := time.Now().Add(within)
	for {
		screen, err := h.Read(ctx)
		if err != nil {
			return Dialog{}, time.Time{}, err
		}
		if d, ok := ReadPlan(screen, plan); ok {
			return d, time.Now(), nil
		}
		if !time.Now().Before(deadline) {
			return Dialog{}, time.Time{}, ErrNoDialog
		}
		if err := sleep(ctx, drawnEvery); err != nil {
			return Dialog{}, time.Time{}, err
		}
	}
}

// Showing reports whether the pane shows the dialog asked, on one read.
func Showing(ctx context.Context, h Host, asked Dialog) (bool, error) {
	screen, err := h.Read(ctx)
	if err != nil {
		return false, err
	}
	d, ok := readDialog(screen)
	return ok && d.Same(asked), nil
}

// Answer picks row of the dialog asked, first seen at seen. On the feedback
// row it types text first, when there is any, as one paste; Enter then sends
// it, or with no text keeps the plan from going ahead. Any other row is its
// digit. It returns nil once the dialog has gone from the pane; ErrGone or
// ErrChanged when the pane no longer showed it before the first key, and
// ErrNotTaken when a key did not do what it was pressed for.
func Answer(ctx context.Context, h Host, asked Dialog, seen time.Time, row int, text string) error {
	if row < 0 || row >= len(asked.Choices) {
		return ErrNotTaken
	}
	if err := sleep(ctx, time.Until(seen.Add(Settle))); err != nil {
		return err
	}
	dr := &driver{ctx: ctx, h: h, asked: asked}
	if err := dr.check(); err != nil {
		return err
	}
	key := asked.Choices[row].Key
	if row == asked.Feedback {
		if dr.now.Caret != row {
			answered, err := dr.pressTo(key, row)
			if err != nil || answered {
				return err
			}
		}
		if text = clean(text); text != "" {
			if err := dr.paste(row, text); err != nil {
				return err
			}
		}
		key = KeyEnter
	} else if asked.Feedback >= 0 {
		// A digit typed while the feedback row has the focus goes into it as
		// text, so the caret goes up off that row first.
		if err := dr.moveOff(asked.Feedback); err != nil {
			return err
		}
	}
	if err := dr.press(key); err != nil {
		return err
	}
	return dr.awaitGone()
}

// clean makes typed text one line with no control characters: a newline or
// an escape in it would end the paste, or send it before it is all in.
func clean(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > textMax {
		text = string(r[:textMax])
	}
	return text
}

// driver presses keys into one pane for one dialog.
type driver struct {
	ctx   context.Context
	h     Host
	asked Dialog
	// now is the dialog as last read, while it was still the one asked.
	now Dialog
}

// read reads the pane, and reports whether it shows the dialog asked.
func (dr *driver) read() (showing, other bool, err error) {
	screen, err := dr.h.Read(dr.ctx)
	if err != nil {
		return false, false, err
	}
	d, ok := readDialog(screen)
	if ok && d.Same(dr.asked) {
		d.Feedback = dr.asked.Feedback
		dr.now = d
		return true, false, nil
	}
	return false, ok, nil
}

// checkReads is how many reads check gives a pane that seems to have moved
// on: one frame read while the terminal redraws can look like anything.
const checkReads = 3

// check reads the pane before a key: it must show the dialog asked.
func (dr *driver) check() error {
	for n := 1; ; n++ {
		showing, other, err := dr.read()
		switch {
		case err != nil:
			return err
		case showing:
			return nil
		case n < checkReads:
		case other:
			return ErrChanged
		default:
			return ErrGone
		}
		if err := sleep(dr.ctx, verifyEvery); err != nil {
			return err
		}
	}
}

// press reads the pane and, while it shows the dialog asked, sends one key.
func (dr *driver) press(key string) error {
	if err := dr.check(); err != nil {
		return err
	}
	return dr.h.Key(dr.ctx, key)
}

// await reads the pane until it shows the dialog asked in the state done
// wants.
func (dr *driver) await(done func(Dialog) bool) error {
	deadline := time.Now().Add(verifyWait)
	for {
		showing, _, err := dr.read()
		if err != nil {
			return err
		}
		if showing && done(dr.now) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return ErrNotTaken
		}
		if err := sleep(dr.ctx, verifyEvery); err != nil {
			return err
		}
	}
}

// pressTo presses a row's digit to put the caret on it. A row whose digit
// answers the dialog takes it off the pane instead, and then nothing more
// may be pressed: answered reports that.
func (dr *driver) pressTo(key string, row int) (answered bool, err error) {
	if err := dr.press(key); err != nil {
		return false, err
	}
	deadline := time.Now().Add(verifyWait)
	gone := 0
	for {
		showing, _, err := dr.read()
		switch {
		case err != nil:
			return false, err
		case showing && dr.now.Caret == row:
			return false, nil
		case showing:
			gone = 0
		default:
			if gone++; gone >= 2 {
				return true, nil
			}
		}
		if !time.Now().Before(deadline) {
			return false, ErrNotTaken
		}
		if err := sleep(dr.ctx, verifyEvery); err != nil {
			return false, err
		}
	}
}

// moveOff moves the caret up off row, one key at a time, each of which must
// move it.
func (dr *driver) moveOff(row int) error {
	for range len(dr.asked.Choices) {
		if dr.now.Caret != row {
			return nil
		}
		before := dr.now.Caret
		if err := dr.press(KeyUp); err != nil {
			return err
		}
		if err := dr.await(func(d Dialog) bool { return d.Caret != before }); err != nil {
			return err
		}
	}
	if dr.now.Caret != row {
		return nil
	}
	return ErrNotTaken
}

// paste types text into the feedback row, which has the focus, and waits
// for the row to show it: Enter on a row that does not would send no
// feedback at all.
func (dr *driver) paste(row int, text string) error {
	if err := dr.check(); err != nil {
		return err
	}
	if err := dr.h.Paste(dr.ctx, text); err != nil {
		return err
	}
	return dr.await(func(d Dialog) bool { return d.Caret == row && shows(d.Choices[row].Label, text) })
}

// awaitGone reads the pane until the dialog is off it, on two reads in a
// row, so a frame read mid-redraw does not pass for an answer. Still there
// when the time is up, the key was dropped.
func (dr *driver) awaitGone() error {
	deadline := time.Now().Add(verifyWait)
	gone := 0
	for {
		showing, _, err := dr.read()
		if err != nil {
			return err
		}
		if showing {
			gone = 0
		} else if gone++; gone >= 2 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return ErrNotTaken
		}
		if err := sleep(dr.ctx, verifyEvery); err != nil {
			return err
		}
	}
}

// sleep waits d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
