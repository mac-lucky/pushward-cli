// Package run runs a command and shows it as a Live Activity from start to
// exit: the elapsed time, the last line of output, and how it ended, with a
// notification when it fails. Terraform's and OpenTofu's -json output,
// packer's -machine-readable output and vagrant's are read for a progress
// bar or steps and what failed.
//
// The command comes first: it starts before any call to PushWard, its exit
// code is pushward's, and a PushWard that is slow, down or refusing costs at
// most one warning and a few seconds after the command exits.
package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"sync"
	"time"

	"golang.org/x/term"
)

// Caller sends one operation of the PushWard API and returns the response
// body. The cmd package backs it with the CLI's own client.
type Caller func(ctx context.Context, op string, params map[string]string, query url.Values, body map[string]any) ([]byte, error)

// Options are pushward run's flags.
type Options struct {
	// Name and Slug name the card; DefaultName and DefaultSlug fill them.
	Name, Slug string
	// NoOutput keeps the command's output off the card and out of the
	// notification.
	NoOutput bool
	// Notify is failure, always or never.
	Notify string
	// Every is the least time between two updates of the card, the first
	// of the gaps that grow as the run goes on.
	Every time.Duration
	// MaxUpdates bounds the Live Activity calls of one run, each of which
	// counts against the quota: the create, the start, the updates and the
	// end. One is always kept back for the end.
	MaxUpdates int
	// Progress is auto, off, terraform, packer or vagrant.
	Progress string
	// Template is the card's template: auto, countdown, generic or steps.
	// CheckTemplate says whether the command can have it.
	Template string
	// Step and Steps declare the run as step Step of Steps (1 <= Step <=
	// Steps <= MaxSteps) of the card on Slug, which one run per step
	// shares; StepLabels, when set, names each of the Steps. Step is 0
	// when the run declares none.
	Step, Steps int
	StepLabels  []string
	// Raw prints a parsed stream as it is instead of its human text; nil
	// does so when stdout is not a terminal, for jq or a file.
	Raw *bool
	// CallTimeout bounds one call while the command runs, and EndWithin all
	// of them once it has exited.
	CallTimeout, EndWithin time.Duration

	// keepAlive, when set, stands in for keepAlive.
	keepAlive time.Duration
}

const (
	DefaultEvery = 30 * time.Second
	MinEvery     = 5 * time.Second
	// DefaultMaxUpdates keeps a run to a small share of the free plan's 250
	// Live Activity updates a month.
	DefaultMaxUpdates = 12
	// MinMaxUpdates is what a card needs: the create, the start and the end.
	MinMaxUpdates = 3

	defaultCallTimeout = 10 * time.Second
	defaultEndWithin   = 10 * time.Second
	// drainWait is how long output may still come once the command has
	// exited, from a process it left behind holding its stdout.
	drainWait = 2 * time.Second
	// stopGrace is what is left of pushward's waits once the command has
	// exited and a stop signal comes: enough for a call under way to land.
	stopGrace = time.Second
	// stopRace is how long an exit waits for a stop signal still on its
	// way: on a terminal, Ctrl-C or a SIGTERM to the whole process group
	// reaches the command and pushward at once, and Go hands pushward the
	// signal a moment later.
	stopRace = 100 * time.Millisecond
)

// Runner runs one command.
type Runner struct {
	// Call reaches PushWard; nil runs the command with no card, and NoCard
	// says why.
	Call   Caller
	NoCard error
	Opts   Options

	Stdin          io.Reader
	Stdout, Stderr io.Writer

	// Signals, when set, stands in for the process's stop signals.
	Signals <-chan os.Signal
	// Reached, when set, stands in for the signal witness: it reports
	// whether sig, a stop signal pushward got, reached the command too,
	// waiting up to wait to find out. pushward passes on the ones that did
	// not.
	Reached func(sig os.Signal, wait time.Duration) bool
	// OwnGroup reports whether the command runs in a process group of its
	// own, which stop signals are passed on to whole; nil does so when
	// pushward has no controlling terminal.
	OwnGroup func() bool

	// afterExit, when set, is called once the command has exited, and
	// witnessReady once the signal witness listens.
	afterExit, witnessReady func()

	warnOnce sync.Once
	// exited is how the command ended, for Die.
	exited *os.ProcessState
}

// Die has pushward die of the signal the command died of, when that was
// SIGINT, SIGTERM or SIGHUP; it is for once Run has returned and the card has
// ended. A shell running a script waits for a command Ctrl-C reached, and
// stops the script only when the command died of it: one that exits 130 has
// handled Ctrl-C, and the script goes on. Die returns when pushward lives on
// (it ignores the signal, as under nohup or in a shell's background job), and
// the exit code Run returned stands. On Windows it does nothing.
func (r *Runner) Die() {
	if r.exited != nil {
		dieOf(r.exited)
	}
}

// warn tells the user, once per run, that PushWard is out of the picture.
// It never shows the key or the card's text.
func (r *Runner) warn(what string, err error) {
	r.warnOnce.Do(func() {
		fmt.Fprintf(r.Stderr, "pushward: %s (%s)\n", what, reason(err))
	})
}

// outcome is how the command ended.
type outcome struct {
	code int
	// signal names the signal the command died of.
	signal string
	// stopped is true when pushward was told to stop (Ctrl-C, Ctrl-\,
	// SIGTERM, SIGHUP) and passed it on.
	stopped bool
	took    time.Duration
}

func (o outcome) success() bool { return o.code == 0 && !o.stopped && o.signal == "" }

// failed reports whether the outcome is worth a failure notification: a
// command that failed on its own. A stop the user asked for is not, nor a
// reader of its output going away (SIGPIPE, as in pushward run ... | head).
func (o outcome) failed() bool {
	return !o.success() && !o.stopped && o.signal != "SIGPIPE"
}

// style is the outcome's text, icon and colour on the card.
func (o outcome) style() (text, icon, color string) {
	switch {
	case o.success():
		return "Done", "checkmark.circle.fill", "green"
	case o.signal != "":
		return "Stopped (" + o.signal + ")", "stop.circle.fill", "#8E8E93"
	case o.stopped:
		return "Stopped", "stop.circle.fill", "#8E8E93"
	}
	return fmt.Sprintf("Failed (exit %d)", o.code), "xmark.circle.fill", "red"
}

// lasted is text with how long the run took: "Done in 4m12s", "Failed (exit
// 1) after 4m12s".
func (o outcome) lasted(text string) string {
	took := o.took.Round(time.Second).String()
	if o.success() {
		return text + " in " + took
	}
	return text + " after " + took
}

func (o Options) withDefaults() Options {
	if o.Every <= 0 {
		o.Every = DefaultEvery
	}
	if o.MaxUpdates <= 0 {
		o.MaxUpdates = DefaultMaxUpdates
	}
	o.MaxUpdates = max(o.MaxUpdates, MinMaxUpdates)
	if o.CallTimeout <= 0 {
		o.CallTimeout = defaultCallTimeout
	}
	if o.EndWithin <= 0 {
		o.EndWithin = defaultEndWithin
	}
	if o.Notify == "" {
		o.Notify = "failure"
	}
	if o.Progress == "" {
		o.Progress = "auto"
	}
	if o.Template == "" {
		o.Template = "auto"
	}
	return o
}

// pipe is one output of the command being read.
type pipe struct {
	r *os.File
	s *stream
}

// Run runs argv and returns the exit code to leave with: the command's, 128
// plus the signal for one that died of a signal, 127 for a command that does
// not exist and 126 for one that cannot run.
func (r *Runner) Run(ctx context.Context, argv []string) int {
	o := r.Opts.withDefaults()
	r.exited = nil
	log := newOutputLog()
	log.parse = chooseParser(o.Progress, argv, os.LookupEnv)
	if o.Name == "" {
		o.Name = DefaultName(argv)
	}
	own := o.Slug == ""
	if own {
		o.Slug = DefaultSlug(argv)
	}
	c := &card{call: r.Call, opts: o, log: log, warn: r.warn, own: own, started: time.Now()}
	if r.Call == nil && r.NoCard != nil {
		r.warn("no Live Activity for this run", r.NoCard)
	}

	sigs := r.Signals
	if sigs == nil {
		// A signal pushward was started with ignored (nohup's SIGHUP, the
		// SIGINT of a shell's background job) stays ignored, so the command
		// inherits that as it would without pushward between: Go stops
		// ignoring a signal it is asked to deliver.
		inheritIgnored()
		var pass []os.Signal
		for _, s := range stopSignals {
			if !signal.Ignored(s) {
				pass = append(pass, s)
			}
		}
		// Notify with no signals would deliver every signal.
		if len(pass) > 0 {
			ch := make(chan os.Signal, 4)
			signal.Notify(ch, pass...)
			defer signal.Stop(ch)
			sigs = ch
		}
	}
	defer quietPipe()()

	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- running the user's command is the point
	cmd.Stdin = r.Stdin
	inGroup := ownGroup
	if r.OwnGroup != nil {
		inGroup = r.OwnGroup
	}
	group := inGroup()
	if group {
		defer isolate(cmd)()
	}
	// Only a stdin that is not a file is copied by a goroutine, which may
	// block on a read past the command's exit.
	cmd.WaitDelay = time.Second
	raw := terminal(r.Stdout) == nil
	if o.Raw != nil {
		raw = *o.Raw
	}
	out := newStream(log, r.Stdout, log.parse, raw)
	errOut := newStream(log, r.Stderr, nil, false)
	var pipes []pipe
	var theirs []*os.File
	stopResize := func() {}
	defer func() {
		stopResize()
		// Our ends of the output, the pumps done with them; the resizer
		// used the terminal's until now.
		for _, p := range pipes {
			_ = p.r.Close()
		}
	}()
	closeAll := func() {
		for _, f := range theirs {
			_ = f.Close()
		}
		for _, p := range pipes {
			_ = p.r.Close()
		}
	}
	var window, master *os.File
	if t := terminal(r.Stdout); t != nil {
		// A terminal gets a terminal: colours, line buffering and progress
		// bars stay as they are without pushward between. stdin stays the
		// real one, so prompts read it as before.
		if m, tty, err := openPTY(t); err == nil {
			window, master = t, m
			cmd.Stdout = tty
			if terminal(r.Stderr) != nil {
				cmd.Stderr = tty
			}
			theirs = append(theirs, tty)
			pipes = append(pipes, pipe{m, out})
		}
	}
	for _, p := range []struct {
		set *io.Writer
		s   *stream
	}{{&cmd.Stdout, out}, {&cmd.Stderr, errOut}} {
		if *p.set != nil {
			continue
		}
		pr, pw, err := os.Pipe()
		if err != nil {
			closeAll()
			fmt.Fprintf(r.Stderr, "pushward: %v\n", err)
			return 1
		}
		*p.set = pw
		theirs = append(theirs, pw)
		pipes = append(pipes, pipe{pr, p.s})
	}

	c.started = time.Now()
	err := cmd.Start()
	for _, f := range theirs {
		_ = f.Close()
	}
	calls, cancelCalls := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCalls()
	after := afterExit{sigs: sigs}
	if err != nil {
		theirs = nil
		closeAll()
		code, msg := startFailure(err)
		fmt.Fprintf(r.Stderr, "pushward: %s: %s\n", argv[0], msg)
		log.mu.Lock()
		log.finished(argv[0] + ": " + msg)
		log.mu.Unlock()
		if r.Call != nil {
			// Nothing ran, so there is no card, but a failure still tells.
			sent := make(chan struct{})
			go func() {
				defer close(sent)
				c.finish(calls, outcome{code: code})
			}()
			after.end(sent, cancelCalls, o.EndWithin)
		}
		return code
	}
	if master != nil {
		stopResize = watchSize(window, master, cmd.Process)
	}

	exited := make(chan outcome, 1)
	cardDone := make(chan struct{})
	live, stopLive := context.WithCancel(calls)
	defer stopLive()
	begun, stopBegin := context.WithCancel(calls)
	defer stopBegin()
	if r.Call != nil {
		go func() {
			defer close(cardDone)
			c.run(calls, begun, live, exited)
		}()
	} else {
		close(cardDone)
	}

	var wg sync.WaitGroup
	for _, p := range pipes {
		wg.Go(func() { pump(p.s, p.r) })
	}
	drained := make(chan struct{})
	go func() {
		wg.Wait()
		close(drained)
	}()
	waited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waited)
	}()

	t := &target{p: cmd.Process, own: group, reached: r.Reached}
	if t.reached == nil {
		if sigs != nil {
			pg := 0
			if group {
				pg = cmd.Process.Pid
			}
			t.w = startWitness(pg, r.witnessReady)
			defer t.w.close()
		}
		t.reached = func(sig os.Signal, wait time.Duration) bool {
			if yes, known := t.w.reached(sig, time.Now(), wait); known {
				return yes
			}
			return delivered(group, sig)
		}
	}
	stopped := false
	done := ctx.Done()
wait:
	for {
		select {
		case sig := <-sigs:
			stopped = true
			t.forward(sig)
		case <-done:
			done = nil
			stopped = true
			t.send(terminate)
		case <-waited:
			break wait
		}
	}
	// An update still under way is no use now, and a create or a start
	// gets a little longer: the end goes next.
	stopLive()
	beginWithin := o.EndWithin / 2
	defer time.AfterFunc(beginWithin, stopBegin).Stop()
	if r.afterExit != nil {
		r.afterExit()
	}
	code, sig := 1, ""
	var died os.Signal
	if ps := cmd.ProcessState; ps != nil {
		code, sig = exitStatus(ps)
		died = deathSignal(ps)
		r.exited = ps
	}
	race := stopRace
	if r.Call == nil {
		// Only the card cares whether the command was stopped.
		race = 0
	}
	stopped = stoppedWithExit(stopped, sigs, died, t.reached, race)
	if !after.wait(drained, drainWait) {
		// Something the command started still holds its output: stop
		// reading it.
		for _, p := range pipes {
			_ = p.r.Close()
		}
	}

	exited <- outcome{code: code, signal: sig, stopped: stopped, took: time.Since(c.started)}
	after.end(cardDone, cancelCalls, beginWithin+o.EndWithin)
	return code
}

// stoppedWithExit reports whether the command's exit counts as a stop, given
// whether pushward was told to stop while it ran (stopped) and the signal the
// command died of (died). Ctrl-C reaches the command and pushward at once, and
// the command may be gone before pushward hears of it: so a command that died
// of a stop signal sent to its group (the terminal's Ctrl-C or Ctrl-\) is
// stopped, and any other exit waits up to race for a stop still on its way. A
// stop that came with the exit is the one that ended the command, not a
// second one, so it is taken from sigs.
func stoppedWithExit(stopped bool, sigs <-chan os.Signal, died os.Signal, reached func(os.Signal, time.Duration) bool, race time.Duration) bool {
	if !stopped && died != nil && slices.Contains(stopSignals, died) && reached(died, race) {
		stopped = true
	}
	if !stopped && sigs != nil && race > 0 {
		t := time.NewTimer(race)
		select {
		case <-sigs:
			stopped = true
		case <-t.C:
		}
		t.Stop()
	}
	for {
		select {
		case <-sigs:
			stopped = true
		default:
			return stopped
		}
	}
}

// afterExit bounds pushward's own waits once the command has exited or failed
// to start: the last of its output, the card's end, the notification. A stop
// signal then (a second Ctrl-C to get the shell back) leaves them stopGrace in
// all, not the rest of their time.
type afterExit struct {
	sigs <-chan os.Signal
	// stopBy is when a stop signal ends the waits; zero before one.
	stopBy time.Time
}

// wait waits for done at most d and reports whether it closed.
func (a *afterExit) wait(done <-chan struct{}, d time.Duration) bool {
	by := time.Now().Add(d)
	for {
		if !a.stopBy.IsZero() && a.stopBy.Before(by) {
			by = a.stopBy
		}
		t := time.NewTimer(time.Until(by))
		select {
		case <-done:
			t.Stop()
			return true
		case <-t.C:
			return false
		case <-a.sigs:
			t.Stop()
			if a.stopBy.IsZero() {
				a.stopBy = time.Now().Add(stopGrace)
			}
		}
	}
}

// end waits for the calls behind done for at most d, then cancels them.
func (a *afterExit) end(done <-chan struct{}, cancel context.CancelFunc, d time.Duration) {
	if a.wait(done, d) {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
	}
}

// target is the command as stop signals reach it.
type target struct {
	p *os.Process
	// own is true when the command leads a process group of its own, which
	// signals go to whole, the witness included.
	own bool
	// w is the signal witness, nil without one.
	w       *witness
	reached func(sig os.Signal, wait time.Duration) bool
}

// send sends sig to the command, and to every process in its group when the
// group is its own.
func (t *target) send(sig os.Signal) {
	if t.own {
		t.w.sending(sig)
	}
	send(t.p, t.own, sig)
}

// forward passes on a stop signal pushward got, unless it reached the command
// as well: a second one could cut its cleanup short. It waits up to
// witnessWindow for the witness to say.
func (t *target) forward(sig os.Signal) {
	if !t.reached(sig, witnessWindow) {
		t.send(sig)
	}
}

// pump copies one output of the command into its stream until it ends. When
// the stream's reader goes away, pump stops reading, so the command gets
// EPIPE on its next write, as it would without pushward between.
func pump(s *stream, f *os.File) {
	buf := make([]byte, 32<<10)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := s.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return
			}
		}
		if err != nil {
			break
		}
	}
	s.flush()
}

// terminal returns w when it is a terminal.
func terminal(w io.Writer) *os.File {
	f, ok := w.(*os.File)
	if ok && term.IsTerminal(int(f.Fd())) { // #nosec G115 -- a file descriptor fits in int
		return f
	}
	return nil
}

// startFailure is the exit code and message for a command that did not
// start, as a shell has them.
func startFailure(err error) (int, string) {
	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return 127, "command not found"
	case errors.Is(err, fs.ErrPermission):
		return 126, "permission denied"
	}
	return 126, err.Error()
}
