package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mac-lucky/pushward-cli/internal/api"
	"github.com/mac-lucky/pushward-cli/internal/cardtext"
	"github.com/mac-lucky/pushward-cli/internal/e2e"
)

const (
	// endedTTL deletes a run's card 15 minutes after it ends. Until then the
	// ended card stays on the Lock Screen (the server takes that window from
	// ended_ttl when dismissal_ttl is unset), and a card per run does not
	// pile up in the account.
	endedTTL = 15 * 60
	// staleTTL has PushWard end the card an hour after its last update, so
	// one whose end never arrived (the quota ran out, the network went down,
	// pushward was killed) does not run on the Lock Screen for days. A
	// command that prints nothing new for that long keeps its card through
	// keepAlive, whose updates come out of the run's budget like any other:
	// once that is spent, the card goes stale an hour after its last update,
	// still running or not.
	staleTTL = 60 * 60
	// keepAlive is the longest a running card goes without an update. It
	// leaves staleTTL ten minutes for a slow call and the server's sweep.
	keepAlive = 50 * time.Minute
	// recheck is how soon output that changed nothing worth an update is
	// looked at again.
	recheck = time.Second
	// barStep is how far a bar moves before that is worth an update: a
	// tenth of the total.
	barStep = 0.1
	// maxState is the most the server takes in a card's state or subtitle.
	maxState = 256
	// noticeLine and noticeBody bound a notification's lines and its body.
	noticeLine = 200
	noticeBody = 1000
	threadID   = "pushward-run"
)

// card drives the run's Live Activity and its notification.
type card struct {
	call Caller
	opts Options
	log  *outputLog
	warn func(what string, err error)
	// own is true for a slug made for this run, which nobody else uses.
	own bool
	// started is when the command started.
	started time.Time

	// up is true once the card may show on the devices: its start went
	// out. cut is true when its create was cut short once the command had
	// exited, and may have landed.
	up, cut bool
	// stuck stops the updates after a refusal that would come again, or a
	// 429: the quota or the rate limit, which more updates only make worse.
	stuck bool
	// spent counts the Live Activity calls made, each of which counts
	// against the quota, and updates the updates since the start.
	spent, updates int
	// last is the content sent last, at lastSent; checked is when output
	// that changed nothing worth an update was last looked at.
	last              map[string]any
	lastSent, checked time.Time

	mu sync.Mutex
	// dead stops every call: the key was refused.
	dead bool
}

// shown is text from the command as the card or a notification carries it:
// credentials masked, one line, cut to n runes.
func shown(s string, n int) string {
	return cardtext.Cut(cardtext.OneLine(cardtext.Mask(s)), n)
}

// maskLines masks lines as one text, so a rule that needs more than one line
// (a key's BEGIN line and its body, "Password:" and the next line) sees them
// together, and returns the lines that are not blank.
func maskLines(lines []string) []string {
	var out []string
	for l := range strings.SplitSeq(cardtext.Mask(strings.Join(lines, "\n")), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func lastOf(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return lines[len(lines)-1]
}

// view is what the card shows of the output: the latest line, the last few
// lines (the finished ones, then the one still being written) and what a
// progress parser read. With --no-output only n, the parser's counts with no
// text, which a steps card moves through; there is no bar then.
type view struct {
	line   string
	recent []string
	p      *progress
	n      *progress
}

func (c *card) view() view {
	line, recent, p := c.log.snapshot()
	if c.opts.NoOutput {
		return view{n: p.counts()}
	}
	if line != "" && (len(recent) == 0 || recent[len(recent)-1] != line) {
		// The line being written, often the error a failed command ends
		// on, masked with the lines before it.
		recent = append(recent, line)
	}
	masked := maskLines(recent)
	switch {
	case p != nil && !p.fromLog:
		line = p.line
	case line != "":
		line = lastOf(masked)
	}
	return view{line: shown(line, maxState), recent: masked, p: p, n: p.counts()}
}

func (v view) bar() bool { return v.p != nil && v.p.total > 0 }

func (v view) count(done int) string { return v.p.count(done) }

// running is the card's content while the command runs. A plain run is a
// timer counting up: the device draws the elapsed time from the start the
// server stamps, so no update is spent on it. Once a parser knows how many
// resources a run applies, the card turns generic, the template with a bar;
// it has no clock. A steps card (shape) has none either.
//
// The server merges an update into what the card had, so what an earlier run
// on the same --slug left (its colour, its last line as the subtitle) is
// cleared with a null.
func (c *card) running() map[string]any {
	v := c.view()
	state := v.line
	if state == "" {
		state = "Running"
	}
	switch c.shape(v) {
	case "steps":
		return c.runningSteps(v, state)
	case "generic":
		return map[string]any{
			"template":     "generic",
			"progress":     min(float64(v.p.done)/float64(v.p.total), 1),
			"state":        state,
			"subtitle":     v.count(v.p.done),
			"icon":         "terminal",
			"accent_color": nil,
			// The timer's start, which a generic card does not show.
			"start_date": nil,
		}
	}
	return map[string]any{
		"template":     "countdown",
		"direction":    "up",
		"state":        state,
		"icon":         "terminal",
		"show_ruler":   false,
		"accent_color": nil,
		"subtitle":     nil,
	}
}

func (c *card) params() map[string]string { return map[string]string{"slug": c.opts.Slug} }

// send runs one call with the per-call budget.
func (c *card) send(ctx context.Context, op string, params map[string]string, body map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	_, err := c.call(ctx, op, params, nil, body)
	return err
}

// growth is how the gap before each update after the start grows, in
// --every: at the default 30s, 1m, 2m, 5m, 10m, 20m, 40m, then keepAlive.
var growth = []time.Duration{1, 2, 4, 10, 20, 40, 80, 100}

// gap is the least time from the update before to the n-th update after the
// start, counting from 0.
func (c *card) gap(n int) time.Duration {
	return min(growth[min(n, len(growth)-1)]*c.opts.Every, c.keepAlive())
}

func (c *card) keepAlive() time.Duration {
	if c.opts.keepAlive > 0 {
		return c.opts.keepAlive
	}
	return keepAlive
}

// spend takes one Live Activity call from the run's budget, keeping keep
// calls back, and reports whether there was one to take.
func (c *card) spend(keep int) bool {
	if c.spent+keep >= c.opts.MaxUpdates {
		return false
	}
	c.spent++
	return true
}

// run starts the card, keeps it up to date until the command exits, then
// ends it and sends the notification. live is cancelled when the command
// exits, and cuts short an update still under way, which no longer matters.
// begun carries the create and the start: a command that exits before they
// are through still gets its card, ended at once, unless PushWard keeps them
// waiting past half of EndWithin after the exit. The end and the
// notification then have EndWithin of their own, whatever came before them.
//
// The updates in between keep to the run's budget (MaxUpdates), with one
// call kept back for the end: one goes out only when what the card shows has
// changed, never one per line, and further apart as the run goes on (gap).
// A card that has shown the same for keepAlive gets one all the same, so
// PushWard does not end it as stale while the command runs.
func (c *card) run(calls, begun, live context.Context, exited <-chan outcome) {
	c.up = c.begin(calls, begun)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	// pending is set when the output changed since the last look.
	pending := false
	for {
		// The exit comes first: select picks at random among the cases
		// ready, and an update that was waiting is no use once the command
		// has exited.
		select {
		case o := <-exited:
			c.finish(calls, o)
			return
		default:
		}
		var wake <-chan time.Time
		if at, ok := c.next(live, pending); ok {
			timer.Reset(time.Until(at))
			wake = timer.C
		}
		select {
		case o := <-exited:
			c.finish(calls, o)
			return
		case <-c.log.changed:
			pending = true
		case <-wake:
			pending = c.due(live, pending)
		}
		timer.Stop()
	}
}

// next is when the card is due a look: once the gap since the last update
// has passed for output that changed (pending), or keepAlive after the last
// update. ok is false when no update may go out.
func (c *card) next(live context.Context, pending bool) (at time.Time, ok bool) {
	if !c.up || c.stuck || live.Err() != nil || c.spent+2 > c.opts.MaxUpdates {
		return time.Time{}, false
	}
	at = c.lastSent.Add(c.keepAlive())
	if pending {
		soon := c.lastSent.Add(c.gap(c.updates))
		if again := c.checked.Add(recheck); again.After(soon) {
			soon = again
		}
		if soon.Before(at) {
			at = soon
		}
	}
	return at, true
}

// due sends the update next said was due, if it is worth one, and returns
// whether output is still waiting for a look.
func (c *card) due(live context.Context, pending bool) bool {
	now := time.Now()
	content := c.running()
	if now.Before(c.lastSent.Add(c.keepAlive())) {
		if !pending || now.Before(c.lastSent.Add(c.gap(c.updates))) {
			return pending
		}
		if !worthSending(content, c.last) {
			c.checked = now
			return false
		}
	}
	c.update(live, content)
	return false
}

// worthSending reports whether next differs from last in a way worth an
// update. On the plain card any change is: it shows the latest line, and so
// do steps cards while no step fills. On a bar a change of template is, a
// move of a tenth of the total or more, and reaching the end; the resource it
// names changes all the time, and waits for the bar. Terraform's steps card,
// the one with weights, fills its Apply step like that bar, and a change of
// step is worth an update too; while it plans, it shows the latest line.
func worthSending(next, last map[string]any) bool {
	if last == nil || next["template"] != last["template"] {
		return true
	}
	switch {
	case next["template"] == "steps" && next["step_weights"] != nil && next["progress"] != nil:
		if next["current_step"] != last["current_step"] {
			return true
		}
	case next["template"] != "generic":
		return !sameJSON(next, last)
	}
	p, _ := next["progress"].(float64)
	q, _ := last["progress"].(float64)
	return math.Abs(p-q) >= barStep-1e-9 || (p >= 1) != (q >= 1)
}

// begin creates the card and shows it, and reports whether it may be up. A
// call cut short once the command has exited (begun) may still have landed:
// finish deletes a card of this run's own that may have been created, and
// ends one whose start may have gone out.
func (c *card) begin(calls, begun context.Context) bool {
	create := map[string]any{"slug": c.opts.Slug, "name": c.opts.Name, "ended_ttl": endedTTL, "stale_ttl": staleTTL}
	if !c.spend(2) {
		return false
	}
	if err := c.send(begun, "createActivity", nil, create); err != nil {
		if cutShort(begun, err) {
			c.cut = true
			return false
		}
		c.refused("no Live Activity for this run", err)
		return false
	}
	content := c.running()
	// The clock counts from the command's start, also on a reused slug whose
	// card is still up from an earlier run. The server refuses a start more
	// than 5 minutes ahead of its own clock; the card then counts from the
	// server's now.
	first := maps.Clone(content)
	if first["template"] == "countdown" {
		first["start_date"] = c.started.Unix()
	}
	c.spend(1)
	err := c.send(begun, "updateActivity", c.params(), map[string]any{"state": "ongoing", "content": first})
	if isStatus(err, http.StatusUnprocessableEntity) && first["start_date"] != nil && c.spend(1) {
		err = c.send(begun, "updateActivity", c.params(), map[string]any{"state": "ongoing", "content": content})
	}
	if err != nil {
		if cutShort(begun, err) {
			return true
		}
		c.refused("no Live Activity for this run", err)
		c.dropOwn(calls)
		return false
	}
	c.last, c.lastSent = content, time.Now()
	return true
}

// dropOwn deletes a card made for this run that never showed: it would stay
// on the account until deleted. A delete does not count against the quota,
// and its failure is nothing the user can act on.
func (c *card) dropOwn(ctx context.Context) {
	if c.own && !c.isDead() {
		_ = c.send(ctx, "deleteActivity", c.params(), nil)
	}
}

// update sends content as the card's, from the budget, keeping the end's
// call back.
func (c *card) update(ctx context.Context, content map[string]any) {
	if !c.spend(1) {
		return
	}
	c.updates++
	c.lastSent = time.Now()
	if err := c.send(ctx, "updateActivity", c.params(), map[string]any{"content": content}); err != nil {
		if cutShort(ctx, err) {
			// The end covers it.
			return
		}
		c.refused("the Live Activity stopped updating", err)
		switch {
		case isStatus(err, http.StatusNotFound):
			c.up = false
		case isStatus(err, http.StatusTooManyRequests):
			c.stuck = true
		}
		c.stuck = c.stuck || !transient(err)
		return
	}
	c.last = content
}

// finish ends the card and sends the notification, side by side, within
// EndWithin.
func (c *card) finish(ctx context.Context, o outcome) {
	v := c.view()
	if c.isDead() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, c.opts.EndWithin)
	defer cancel()
	var wg sync.WaitGroup
	switch {
	case c.up && c.spend(0):
		body, what := map[string]any{"state": "ended", "content": c.final(o, v)}, "the Live Activity did not end"
		if c.between(o) {
			body, what = map[string]any{"content": c.stepDone(v)}, "the Live Activity stopped updating"
		}
		wg.Go(func() {
			if err := c.send(ctx, "updateActivity", c.params(), body); err != nil {
				c.refused(what, err)
			}
		})
	case c.cut:
		wg.Go(func() { c.dropOwn(ctx) })
	}
	if c.wantsNotice(o) {
		wg.Go(func() {
			if err := c.send(ctx, "createNotification", nil, c.notice(o, v)); err != nil {
				c.refused("the notification did not go out", err)
			}
		})
	}
	wg.Wait()
}

// final is the card's last content: the outcome in its state, icon and
// colour, and in the subtitle what failed or the last line. A plain run that
// worked keeps its timer, which stops at how long the run took and draws a
// check. Any other end is the generic card, which every app draws with the
// outcome's icon and colour and the subtitle: an ended timer draws a green
// check and "Ended" on iOS, and no subtitle, whatever the outcome. The bar
// stays as far as the run got, a card that had none ends full, and with no
// timer the state says how long the run took. A steps card ends as a steps
// card (endSteps).
func (c *card) final(o outcome, v view) map[string]any {
	text, icon, color := o.style()
	sub := ""
	if !o.success() && v.p != nil && len(v.p.failures) > 0 {
		sub = v.p.failures[0]
	}
	shape := c.shape(v)
	if shape == "steps" {
		return c.endSteps(o, v, sub)
	}
	content := map[string]any{"state": text, "icon": icon, "accent_color": color}
	switch {
	case shape == "generic":
		done := v.p.done
		if o.success() {
			done = v.p.total
		}
		content["progress"] = min(float64(done)/float64(v.p.total), 1)
		if sub == "" {
			sub = v.count(done)
		}
	case o.success():
		content["template"] = "countdown"
	default:
		content["progress"] = 1
	}
	if content["template"] == nil {
		content["template"] = "generic"
		content["start_date"] = nil
		content["state"] = o.lasted(text)
	}
	if sub == "" {
		sub = v.line
	}
	content["subtitle"] = nil
	if sub = shown(sub, maxState); sub != "" {
		content["subtitle"] = sub
	}
	return content
}

// wantsNotice reports whether the run's end sends a notification: none for a
// declared step with more to come, which ends nothing.
func (c *card) wantsNotice(o outcome) bool {
	if c.between(o) {
		return false
	}
	switch c.opts.Notify {
	case "always":
		return true
	case "never":
		return false
	}
	return o.failed()
}

// notice is the notification for the outcome: the command and how it ended
// in the title, what failed and the last lines of output in the body.
func (c *card) notice(o outcome, v view) map[string]any {
	text, _, _ := o.style()
	var lines []string
	add := func(s string) {
		if s = shown(s, noticeLine); s != "" && !contains(lines, s) {
			lines = append(lines, s)
		}
	}
	if !o.success() && v.p != nil {
		for i, f := range v.p.failures {
			if i == 4 {
				break
			}
			add(f)
		}
	}
	for _, l := range v.recent {
		add(l)
	}
	title := cardtext.Cut(c.opts.Name+": "+text, maxState)
	body := sealable(title, cardtext.Cut(strings.Join(lines, "\n"), noticeBody))
	if body == "" {
		body = "Ran for " + o.took.Round(time.Second).String() + "."
	}
	n := map[string]any{
		"title":     title,
		"body":      body,
		"level":     "active",
		"thread_id": threadID,
	}
	if len(c.opts.Slug) <= 64 {
		n["collapse_id"] = c.opts.Slug
	}
	return n
}

// sealable cuts body further, when it has to, to what an encryption key can
// seal next to title. noticeBody counts characters, and long lines of
// non-ASCII text take up to four bytes each: past e2e.MaxPlaintext bytes the
// notification would not go out at all.
func sealable(title, body string) string {
	fits := func(n int) bool { return e2e.Message{Title: title, Body: cardtext.Cut(body, n)}.Fits() }
	n := utf8.RuneCountInString(body)
	if fits(n) {
		return body
	}
	// The first cut that does not fit; the one before it is the longest
	// that does.
	if k := sort.Search(n, func(k int) bool { return !fits(k) }); k > 0 {
		return cardtext.Cut(body, k-1)
	}
	return ""
}

// refused records a call that failed: the user hears of the first one, and a
// refused key (401) stops every call after it. A 403 does not: it refuses one
// thing the key may not do, a key that sends notifications but has no
// activity permission, or none for this slug.
func (c *card) refused(what string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if isStatus(err, http.StatusUnauthorized) {
		c.dead = true
	}
	c.warn(what, err)
}

func (c *card) isDead() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dead
}

func contains(list []string, s string) bool {
	for _, l := range list {
		if l == s {
			return true
		}
	}
	return false
}

func sameJSON(a, b map[string]any) bool {
	if a == nil || b == nil {
		return false
	}
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// cutShort reports whether err is a call cancelled by the command's exit
// (live), which may still have landed.
func cutShort(live context.Context, err error) bool {
	return live.Err() != nil && errors.Is(err, context.Canceled)
}

func isStatus(err error, status int) bool {
	var ae *api.Error
	return errors.As(err, &ae) && ae.Status == status
}

// transient reports whether a failed update may go through later. An answer
// from PushWard is judged as the client judges it (the server, or the rate
// limit but not the monthly quota); no answer at all, the network or a
// timeout, may come next time.
func transient(err error) bool {
	var ae *api.Error
	return !errors.As(err, &ae) || api.Transient(err)
}

// reason says why a call failed, without the key or the card's text.
func reason(err error) string {
	var ae *api.Error
	var te *api.TransportError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusUnauthorized:
		return fmt.Sprintf("PushWard refused the key: %d", ae.Status)
	case errors.As(err, &ae):
		s := fmt.Sprintf("PushWard answered %d", ae.Status)
		if ae.Code != "" {
			s += " " + ae.Code
		}
		return s
	case errors.As(err, &te):
		return "PushWard is unreachable"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "PushWard did not answer in time"
	}
	return err.Error()
}
