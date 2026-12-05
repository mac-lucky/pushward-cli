package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	// out. cut is true when the command's exit cut its create short, which
	// may have landed, and early when the command exited between the create
	// and the start.
	up, cut, early bool
	// stuck stops the updates after a refusal that would come again.
	stuck    bool
	last     map[string]any
	lastSent time.Time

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
// progress parser read. Empty with --no-output.
type view struct {
	line   string
	recent []string
	p      *progress
}

func (c *card) view() view {
	if c.opts.NoOutput {
		return view{}
	}
	line, recent, p := c.log.snapshot()
	if line != "" && (len(recent) == 0 || recent[len(recent)-1] != line) {
		// The line being written, often the error a failed command ends
		// on, masked with the lines before it.
		recent = append(recent, line)
	}
	masked := maskLines(recent)
	switch {
	case p != nil:
		line = p.line
	case line != "":
		line = lastOf(masked)
	}
	return view{line: shown(line, maxState), recent: masked, p: p}
}

func (v view) bar() bool { return v.p != nil && v.p.total > 0 }

func (v view) count(done int) string {
	return fmt.Sprintf("%d of %d %s", done, v.p.total, v.p.unit)
}

// running is the card's content while the command runs. A plain run is a
// timer counting up: the device draws the elapsed time from the start the
// server stamps, so no update is spent on it. Once a parser knows how many
// resources a run applies, the card turns generic, the template with a bar;
// it has no clock.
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
	if v.bar() {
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

// run starts the card, keeps it up to date until the command exits, then
// ends it and sends the notification. live is cancelled when the command
// exits: a start or an update still under way then is cut short, so the end
// has the whole of its budget (EndWithin) and goes out after it, not after a
// call that no longer matters. calls carries the end and the notification.
func (c *card) run(calls, live context.Context, exited <-chan outcome) {
	c.up = c.begin(calls, live)
	var timer *time.Timer
	var tick <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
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
		select {
		case o := <-exited:
			c.finish(calls, o)
			return
		case <-c.log.changed:
			if !c.up || c.stuck || tick != nil || live.Err() != nil {
				continue
			}
			// At most one update per interval, with what the card shows
			// when it goes out, never one per line.
			if wait := c.opts.Every - time.Since(c.lastSent); wait > 0 {
				timer = time.NewTimer(wait)
				tick = timer.C
				continue
			}
			c.update(live)
		case <-tick:
			tick = nil
			if live.Err() == nil {
				c.update(live)
			}
		}
	}
}

// begin creates the card and shows it, and reports whether it may be up. A
// call the command's exit cut short (live) may still have landed: finish
// deletes a card of this run's own that may have been created, and ends one
// whose start may have gone out. A command that exited between the two gets
// no start.
func (c *card) begin(calls, live context.Context) bool {
	create := map[string]any{"slug": c.opts.Slug, "name": c.opts.Name, "ended_ttl": endedTTL}
	if err := c.send(live, "createActivity", nil, create); err != nil {
		if cutShort(live, err) {
			c.cut = true
			return false
		}
		c.refused("no Live Activity for this run", err)
		return false
	}
	if live.Err() != nil {
		c.early = true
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
	err := c.send(live, "updateActivity", c.params(), map[string]any{"state": "ongoing", "content": first})
	if isStatus(err, http.StatusUnprocessableEntity) && first["start_date"] != nil {
		err = c.send(live, "updateActivity", c.params(), map[string]any{"state": "ongoing", "content": content})
	}
	if err != nil {
		if cutShort(live, err) {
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

func (c *card) update(ctx context.Context) {
	content := c.running()
	if sameJSON(content, c.last) {
		return
	}
	c.lastSent = time.Now()
	if err := c.send(ctx, "updateActivity", c.params(), map[string]any{"content": content}); err != nil {
		if cutShort(ctx, err) {
			// The end covers it.
			return
		}
		c.refused("the Live Activity stopped updating", err)
		if isStatus(err, http.StatusNotFound) {
			c.up = false
		}
		c.stuck = !transient(err)
		return
	}
	c.last = content
}

// finish ends the card and sends the notification, side by side.
func (c *card) finish(ctx context.Context, o outcome) {
	v := c.view()
	if c.isDead() {
		return
	}
	var wg sync.WaitGroup
	switch {
	case c.up, c.early && !c.own:
		// A --slug card that never started may still show an earlier run's
		// card, which this run's end replaces.
		wg.Go(func() {
			if err := c.send(ctx, "updateActivity", c.params(), map[string]any{"state": "ended", "content": c.final(o, v)}); err != nil {
				c.refused("the Live Activity did not end", err)
			}
		})
	case c.early, c.cut:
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
// colour, and in the subtitle what failed or the last line.
func (c *card) final(o outcome, v view) map[string]any {
	text, icon, color := o.style()
	content := map[string]any{"state": text, "icon": icon, "accent_color": color}
	sub := ""
	if !o.success() && v.p != nil && len(v.p.failures) > 0 {
		sub = v.p.failures[0]
	}
	if v.bar() {
		done := v.p.done
		if o.success() {
			done = v.p.total
		}
		content["template"] = "generic"
		content["progress"] = min(float64(done)/float64(v.p.total), 1)
		content["start_date"] = nil
		if sub == "" {
			sub = v.count(done)
		}
	} else {
		content["template"] = "countdown"
		if sub == "" {
			sub = v.line
		}
	}
	content["subtitle"] = nil
	if sub = shown(sub, maxState); sub != "" {
		content["subtitle"] = sub
	}
	return content
}

func (c *card) wantsNotice(o outcome) bool {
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
