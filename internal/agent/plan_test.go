package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mac-lucky/pushward-cli/internal/pane"
	"github.com/mac-lucky/pushward-cli/internal/pane/panetest"
)

const planInput = `{"session_id":"sess-1","cwd":"/home/u/src/webapp","permission_mode":"plan","hook_event_name":"PermissionRequest","tool_name":"ExitPlanMode","tool_input":{"plan":"# Add the pane support\n\nRead the dialog and type the answer.\nKeep token=abcd1234efgh out of it.\n","planFilePath":"` + panetest.PlanFile + `"}}`

// planRunner is a Runner in an attended session whose agent runs in p.
func planRunner(f *fakeAPI, opts Options, p pane.Pane) *Runner {
	r, _ := newRunner(f, opts)
	r.Getenv = func(string) string { return "" }
	if p != nil {
		r.Pane = func() pane.Pane { return p }
	}
	return r
}

// planHook runs the plan's hook in a synctest bubble with during running
// beside it, and returns what it printed.
func planHook(t *testing.T, r *Runner, during func()) string {
	t.Helper()
	var out []byte
	synctest.Test(t, func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Go(func() { out = r.Hook(context.Background(), Claude, strings.NewReader(planInput)) })
		if during != nil {
			during()
		}
		wg.Wait()
	})
	return string(out)
}

// The plan goes to the phone with the dialog's own choices, and the one
// tapped on the card is typed into the dialog. The hook prints nothing.
func TestPlanReviewAnsweredOnTheCard(t *testing.T) {
	f := newFakeAPI()
	f.cardAnswer = answerCard("p1", 40*time.Second)
	p := panetest.Default()
	if out := planHook(t, planRunner(f, away(), p), nil); out != "" {
		t.Fatalf("stdout %q", out)
	}
	if got := p.Keys(); !slices.Equal(got, []string{"1"}) {
		t.Errorf("keys %q", got)
	}
	if row, _, ok := p.Answered(); !ok || row != 0 {
		t.Errorf("answered %d %v", row, ok)
	}
	steps := f.steps()
	if len(steps) != 1 {
		t.Fatalf("card updates %+v", steps)
	}
	c := steps[0]
	if c["state"] != "Add the pane support" || c["source"] != "webapp" || c["template"] != "approval" {
		t.Errorf("content %v", c)
	}
	want := `[{"authentication_required":true,"icon":"mdi:numeric-1-circle","id":"p1","title":"Yes, and use auto mode"},` +
		`{"authentication_required":true,"icon":"mdi:numeric-2-circle","id":"p2","title":"Yes, manually approve..."},` +
		`{"icon":"mdi:numeric-3-circle","id":"p3","title":"Tell Claude what to c..."}]`
	if got := mustJSON(t, c["options"]); got != want {
		t.Errorf("options\n got  %s\n want %s", got, want)
	}
	if len(f.notifs) != 0 {
		t.Errorf("notifications %+v", f.notifs)
	}
}

// In the notification the feedback row takes typed text, which goes into
// the dialog's own row and is sent with Enter.
func TestPlanReviewFeedbackFromTheNotification(t *testing.T) {
	f := newFakeAPI()
	f.notifAnswer = func(int, map[string]any) (string, string, time.Duration) {
		return "other", "Name it plan2.txt", 10 * time.Second
	}
	o := away()
	o.Via = "notification"
	p := panetest.Default()
	if out := planHook(t, planRunner(f, o, p), nil); out != "" {
		t.Fatalf("stdout %q", out)
	}
	if got := p.Keys(); !slices.Equal(got, []string{"3", "paste:Name it plan2.txt", "enter"}) {
		t.Errorf("keys %q", got)
	}
	if row, text, _ := p.Answered(); row != 2 || text != "Name it plan2.txt" {
		t.Errorf("answered %d %q", row, text)
	}
	asked := f.asked()
	if len(asked) != 1 {
		t.Fatalf("asked %+v", asked)
	}
	n := asked[0]
	if n["title"] != "Claude Code has a plan" || n["body"] != "Add the pane support\nRead the dialog and type the answer.\nKeep token=*** out of it." || n["subtitle"] != "webapp" {
		t.Errorf("notification %v", n)
	}
	want := `[{"authentication_required":true,"id":"p1","title":"Yes, and use auto mode"},` +
		`{"authentication_required":true,"id":"p2","title":"Yes, manually approve edits"},` +
		`{"id":"other","text_input":true,"text_input_placeholder":"What should change","title":"Tell Claude what to change"}]`
	if got := mustJSON(t, n["actions"]); got != want {
		t.Errorf("actions\n got  %s\n want %s", got, want)
	}
	if got := keysOf(n); got != "actions body collapse_id level subtitle thread_id title" {
		t.Errorf("notification keys %s", got)
	}
	// The retract after the answer, and nothing else.
	if len(f.notices()) != 0 {
		t.Errorf("notices %+v", f.notices())
	}
}

// The feedback row tapped with no text keeps Claude Code planning.
func TestPlanReviewFeedbackRowWithoutText(t *testing.T) {
	f := newFakeAPI()
	f.cardAnswer = answerCard("p3", 5*time.Second)
	p := panetest.Default()
	planHook(t, planRunner(f, away(), p), nil)
	if got := p.Keys(); !slices.Equal(got, []string{"3", "enter"}) {
		t.Errorf("keys %q", got)
	}
}

// The terminal wins: a plan answered there takes the card back, and nothing
// is typed or sent after it. The permission_prompt Claude Code sends for the
// dialog meanwhile pushes nothing either.
func TestPlanReviewAnsweredInTheTerminal(t *testing.T) {
	f := newFakeAPI()
	p := panetest.Default()
	r := planRunner(f, away(), p)
	r.Dialogs = filepath.Join(t.TempDir(), "agent-dialogs")
	out := planHook(t, r, func() {
		time.Sleep(6 * time.Second)
		hookWith(f, r.Dialogs, away(), nil, permissionPrompt("sess-1"))
		time.Sleep(4 * time.Second)
		p.Close()
		time.Sleep(10 * time.Second)
	})
	if out != "" || len(p.Keys()) != 0 {
		t.Fatalf("stdout %q, keys %q", out, p.Keys())
	}
	if !f.ended() {
		t.Error("the card was left up")
	}
	if n := f.notices(); len(n) != 0 {
		t.Errorf("notices %+v", n)
	}
}

// Another dialog up when the answer comes gets no key, and the plan gets the
// notice it would have had.
func TestPlanReviewChangedDialog(t *testing.T) {
	bash, err := os.ReadFile(filepath.Join("..", "pane", "testdata", "bash-dialog.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeAPI()
	f.cardAnswer = answerCard("p1", 3*time.Second)
	p := panetest.Default()
	planHook(t, planRunner(f, away(), p), func() {
		time.Sleep(2500 * time.Millisecond)
		p.Show(string(bash))
	})
	if got := p.Keys(); len(got) != 0 {
		t.Errorf("keys %q", got)
	}
	assertPlanNotice(t, f)
}

// A key the dialog does not take is not pressed again: the plan gets its
// notice, once.
func TestPlanReviewKeyNotTaken(t *testing.T) {
	f := newFakeAPI()
	f.cardAnswer = answerCard("p2", 3*time.Second)
	p := panetest.Default()
	p.Drop(1)
	planHook(t, planRunner(f, away(), p), nil)
	if got := p.Keys(); !slices.Equal(got, []string{"2"}) {
		t.Errorf("keys %q", got)
	}
	assertPlanNotice(t, f)
}

// No answer within --max-wait: the card goes and the plan gets its notice.
func TestPlanReviewTimesOut(t *testing.T) {
	f := newFakeAPI()
	o := away()
	o.MaxWait = time.Minute
	p := panetest.Default()
	planHook(t, planRunner(f, o, p), nil)
	if len(p.Keys()) != 0 || !f.ended() {
		t.Errorf("keys %q, ended %v", p.Keys(), f.ended())
	}
	assertPlanNotice(t, f)
}

// No dialog drawn on the pane in time: nothing goes to the phone but the
// notice.
func TestPlanReviewNoDialog(t *testing.T) {
	f := newFakeAPI()
	p := panetest.Default()
	p.Show("> working")
	planHook(t, planRunner(f, away(), p), nil)
	if f.act != nil || len(f.asked()) != 0 || len(p.Keys()) != 0 {
		t.Errorf("card %v, asked %d, keys %q", f.act != nil, len(f.asked()), p.Keys())
	}
	assertPlanNotice(t, f)
}

// A pane that stops answering while the plan waits gives the plan back to
// the terminal, with its notice.
func TestPlanReviewPaneLost(t *testing.T) {
	f := newFakeAPI()
	p := panetest.Default()
	planHook(t, planRunner(f, away(), p), func() {
		time.Sleep(3 * time.Second)
		p.OnRead(func(_ int, p *panetest.Pane) { p.ReadErr = errors.New("rex: exit status 1") })
		time.Sleep(10 * time.Second)
	})
	if !f.ended() || len(p.Keys()) != 0 {
		t.Errorf("ended %v, keys %q", f.ended(), p.Keys())
	}
	assertPlanNotice(t, f)
}

// A revised plan drawn with the same dialog is not the plan the phone asked
// about: an answer for the first one types nothing into it, and the watch on
// the pane takes the card back.
func TestPlanReviewRevisedPlan(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer time.Duration
		notice bool
	}{
		// The answer comes before the watch reads the pane twice.
		{"answered first", 3 * time.Second, true},
		{"watched first", 20 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeAPI()
			f.cardAnswer = answerCard("p1", c.answer)
			p := panetest.Default()
			planHook(t, planRunner(f, away(), p), func() {
				time.Sleep(2500 * time.Millisecond)
				p.SetPlan("Create an empty file plan2.txt (touch plan2.txt).")
			})
			if got := p.Keys(); len(got) != 0 {
				t.Errorf("keys %q", got)
			}
			if c.notice {
				assertPlanNotice(t, f)
				return
			}
			if !f.ended() {
				t.Error("the card was left up")
			}
			if n := f.notices(); len(n) != 0 {
				t.Errorf("notices %+v", n)
			}
		})
	}
}

// The plan answered in the terminal a moment before the phone's answer
// comes, before the watch on the pane saw it go: nothing is typed and
// nothing is sent.
func TestPlanReviewAnsweredInTheTerminalAsThePhoneAnswers(t *testing.T) {
	f := newFakeAPI()
	f.cardAnswer = answerCard("p1", 5*time.Second)
	p := panetest.Default()
	r, logs := newRunner(f, away())
	r.Getenv = func(string) string { return "" }
	r.Pane = func() pane.Pane { return p }
	planHook(t, r, func() {
		time.Sleep(4500 * time.Millisecond)
		p.Close()
	})
	if got := p.Keys(); len(got) != 0 {
		t.Errorf("keys %q", got)
	}
	if n := f.notices(); len(n) != 0 {
		t.Errorf("notices %+v", n)
	}
	if !strings.Contains(logs.String(), "answered in the terminal first, nothing typed") {
		t.Errorf("log:\n%s", logs)
	}
}

// keyedPane is a pane whose terminal records when it last read a key, as a
// terminal's access time does: every key and paste typed into it moves it.
type keyedPane struct {
	*panetest.Pane
	mu    sync.Mutex
	input time.Time
}

func (p *keyedPane) Key(ctx context.Context, key string) error {
	p.touch()
	return p.Pane.Key(ctx, key)
}

func (p *keyedPane) Paste(ctx context.Context, text string) error {
	p.touch()
	return p.Pane.Paste(ctx, text)
}

func (p *keyedPane) touch() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.input = time.Now()
}

// idle reads the terminal; never used, it was used long ago.
func (p *keyedPane) idle(context.Context) (time.Duration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.input.IsZero() {
		return time.Hour, nil
	}
	return time.Since(p.input), nil
}

func (p *keyedPane) hold(context.Context) func() {
	p.mu.Lock()
	defer p.mu.Unlock()
	was := p.input
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.input = was
	}
}

// Where the desk check reads the agent's terminal (Linux, a Mac over SSH),
// the keys typed from the phone are not the user back at the desk: the next
// prompt still goes to the phone.
func TestPlanReviewTypingLeavesTheUserAway(t *testing.T) {
	f := newFakeAPI()
	f.notifAnswer = func(int, map[string]any) (string, string, time.Duration) {
		return "other", "Name it plan2.txt", 10 * time.Second
	}
	o := DefaultOptions()
	o.Via = "notification"
	p := &keyedPane{Pane: panetest.Default()}
	r := planRunner(f, o, p)
	r.Idle, r.HoldIdle = p.idle, p.hold
	synctest.Test(t, func(t *testing.T) {
		r.Hook(context.Background(), Claude, strings.NewReader(planInput))
		if got := p.Keys(); len(got) != 3 {
			t.Fatalf("keys %q", got)
		}
		time.Sleep(40 * time.Second)
		if r.atDesk(context.Background()) {
			t.Error("the answer typed from the phone counts as the user at the desk")
		}
	})
}

// Every row that goes ahead with the plan asks for the phone to be
// unlocked, whatever its words; the feedback row and a row that says no do
// not.
func TestPlanRoundUnlock(t *testing.T) {
	for _, c := range []struct {
		labels   []string
		feedback int
		want     []bool
	}{
		{[]string{"Yes, and use auto mode", "Yes, manually approve edits", "Tell Claude what to change"}, 2, []bool{true, true, false}},
		{[]string{"Approve and use auto mode", "Go ahead, approving edits", "No, keep planning"}, -1, []bool{true, true, false}},
		{[]string{"Yes", "Nothing to change, go ahead", "No"}, -1, []bool{true, true, false}},
	} {
		d := pane.Dialog{Feedback: c.feedback}
		for i, l := range c.labels {
			d.Choices = append(d.Choices, pane.Choice{Key: strconv.Itoa(i + 1), Label: l})
		}
		rd := planRound("# A plan", d)
		var got []bool
		for _, o := range rd.options {
			got = append(got, o.unlock)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%q: unlock %v, want %v", c.labels, got, c.want)
		}
	}
}

// assertPlanNotice checks the plan got the notice it gets without a pane,
// and no other.
func assertPlanNotice(t *testing.T, f *fakeAPI) {
	t.Helper()
	n := f.notices()
	if len(n) != 1 || n[0]["title"] != "Claude Code needs you" || n[0]["body"] != planWaiting {
		t.Errorf("notices %+v", n)
	}
}

// The dialog file is in place before the pane is checked, which can take
// seconds: the permission_prompt Claude Code sends 6 seconds into the dialog
// must find it, or it pushes a notice of its own beside the plan's.
func TestPlanReviewDialogFileBeforeVerify(t *testing.T) {
	p := panetest.Default()
	p.VerifyErr = errors.New("another foreground")
	dialogs := filepath.Join(t.TempDir(), "agent-dialogs")
	files := -1
	p.OnVerify = func() {
		entries, _ := os.ReadDir(dialogs)
		files = len(entries)
	}
	f := newFakeAPI()
	r := planRunner(f, away(), p)
	r.Dialogs = dialogs
	planHook(t, r, nil)
	if files != 1 {
		t.Errorf("%d dialog files while the pane was checked, want 1", files)
	}
	assertPlanNotice(t, f)
	if entries, _ := os.ReadDir(dialogs); len(entries) != 1 {
		t.Errorf("%d dialog files after the notice, want 1 left for permission_prompt", len(entries))
	}
}

// At the desk, with --pane off or notices off, in no pane or one that does
// not run this agent, and in a session nobody attends, the plan takes the
// path it took before: the same requests, nothing read off the pane.
func TestPlanReviewLeftAsBefore(t *testing.T) {
	notVerified := panetest.Default()
	notVerified.VerifyErr = errors.New("another foreground")
	for _, c := range []struct {
		name   string
		opts   func(*Options)
		pane   *panetest.Pane
		noPane bool
		env    map[string]string
		calls  int
	}{
		{name: "at the desk", opts: func(o *Options) { o.Desk = "desk" }, calls: 0},
		{name: "--pane off", opts: func(o *Options) { o.Pane = "off" }, calls: 1},
		{name: "--notices off", opts: func(o *Options) { o.Notices = "off" }, calls: 0},
		{name: "no pane", noPane: true, calls: 1},
		{name: "not verified", pane: notVerified, calls: 1},
		{name: "unattended", env: map[string]string{"CLAUDE_CODE_SESSION_ATTENDED": "0"}, calls: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := away()
			if c.opts != nil {
				c.opts(&o)
			}
			p := c.pane
			if p == nil {
				p = panetest.Default()
			}
			f := newFakeAPI()
			r := planRunner(f, o, p)
			if c.noPane {
				r.Pane = func() pane.Pane { return nil }
			}
			if c.env != nil {
				r.Getenv = func(k string) string { return c.env[k] }
			}
			planHook(t, r, nil)
			if len(f.calls) != c.calls {
				t.Errorf("%d requests, want %d: %+v", len(f.calls), c.calls, f.calls)
			}
			if c.calls == 1 {
				assertPlanNotice(t, f)
			}
			if len(p.Keys()) != 0 || p.Reads() != 0 {
				t.Errorf("keys %q, %d reads", p.Keys(), p.Reads())
			}
		})
	}
}

// planBefore is the plan's PreToolUse input, before there is a dialog.
var planBefore = strings.Replace(planInput, `"hook_event_name":"PermissionRequest"`, `"hook_event_name":"PreToolUse"`, 1)

// hookOn runs one Claude Code hook on r in a synctest bubble.
func hookOn(t *testing.T, r *Runner, in string) (out string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		out = string(r.Hook(context.Background(), Claude, strings.NewReader(in)))
	})
	return out
}

// Outside a pane the plan is asked before Claude Code draws its dialog, and
// approving it lets the call go on with the input as it came.
func TestPlanApprovedWithNoPane(t *testing.T) {
	f := newFakeAPI()
	f.cardAnswer = answerCard("p1", 40*time.Second)
	in, err := readInput(strings.NewReader(planBefore))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":` + string(in.ToolInput) + `}}` + "\n"
	if out := hookOn(t, planRunner(f, away(), nil), planBefore); out != want {
		t.Fatalf("stdout\n got  %s\n want %s", out, want)
	}
	steps := f.steps()
	if len(steps) != 1 || steps[0]["state"] != "Add the pane support" {
		t.Fatalf("card updates %+v", steps)
	}
	// Approving asks for an unlock; sending it back is one tap.
	wantOpts := `[{"authentication_required":true,"id":"p1","title":"Yes, approve the plan"},{"id":"p2","title":"Tell Claude what to c..."}]`
	if got := mustJSON(t, steps[0]["options"]); got != wantOpts {
		t.Errorf("options\n got  %s\n want %s", got, wantOpts)
	}
	if len(f.notifs) != 0 {
		t.Errorf("notifications %+v", f.notifs)
	}
}

// Sent back, the plan is refused with what the user typed, or with word that
// they typed nothing.
func TestPlanSentBackWithNoPane(t *testing.T) {
	f := newFakeAPI()
	f.notifAnswer = func(int, map[string]any) (string, string, time.Duration) {
		return "other", "Name it plan2.txt", 10 * time.Second
	}
	o := away()
	o.Via = "notification"
	if out, want := hookOn(t, planRunner(f, o, nil), planBefore), string(preToolUseDenied(planSentBack+"Name it plan2.txt")); out != want {
		t.Errorf("stdout\n got  %s\n want %s", out, want)
	}
	f = newFakeAPI()
	f.cardAnswer = answerCard("p2", 10*time.Second)
	if out, want := hookOn(t, planRunner(f, away(), nil), planBefore), string(preToolUseDenied(planKept)); out != want {
		t.Errorf("stdout\n got  %s\n want %s", out, want)
	}
}

// A plan whose dialog can be answered in its pane is left to it, and so is
// one nobody is asked about here. Nothing is sent and nothing decided.
func TestPlanLeftToItsDialog(t *testing.T) {
	edit := func(old, with string) string {
		in := strings.Replace(planBefore, old, with, 1)
		if in == planBefore {
			t.Fatalf("no %q to edit", old)
		}
		return in
	}
	for name, c := range map[string]struct {
		in   string
		opts func(*Options)
		pane pane.Pane
		env  string
	}{
		"a pane that runs the agent": {pane: panetest.Default()},
		"at the desk":                {opts: func(o *Options) { o.Desk = "desk" }},
		"notices off":                {opts: func(o *Options) { o.Notices = "off" }},
		"nobody attends":             {env: "0"},
		"not in plan mode":           {in: edit(`"permission_mode":"plan"`, `"permission_mode":"auto"`)},
		"a teammate's":               {in: edit(`"cwd":`, `"agent_id":"a1","cwd":`)},
		"no plan":                    {in: `{"session_id":"s","permission_mode":"plan","hook_event_name":"PreToolUse","tool_name":"ExitPlanMode","tool_input":{}}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI()
			f.cardAnswer = answerCard("p1", time.Second)
			o := away()
			if c.opts != nil {
				c.opts(&o)
			}
			r := planRunner(f, o, c.pane)
			r.Getenv = func(string) string { return c.env }
			in := c.in
			if in == "" {
				in = planBefore
			}
			if out := hookOn(t, r, in); out != "" || len(f.calls) != 0 {
				t.Errorf("stdout %q, calls %+v", out, f.calls)
			}
		})
	}
}

// A pane that does not run this agent (tmux or ssh in it) and one left alone
// with --pane off are asked as anywhere else.
func TestPlanAskedWhenThePaneIsNoUse(t *testing.T) {
	for name, set := range map[string]func(*Runner, *panetest.Pane){
		"another program in front": func(_ *Runner, p *panetest.Pane) { p.VerifyErr = errors.New("not the agent") },
		"--pane off":               func(r *Runner, _ *panetest.Pane) { r.Opts.Pane = "off" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI()
			f.cardAnswer = answerCard("p1", time.Second)
			p := panetest.Default()
			r := planRunner(f, away(), p)
			set(r, p)
			if out := hookOn(t, r, planBefore); !strings.Contains(out, `"permissionDecision":"allow"`) {
				t.Errorf("stdout %q", out)
			}
			if k := p.Keys(); len(k) != 0 {
				t.Errorf("keys %q", k)
			}
		})
	}
}

// With no answer in time the hook decides nothing, --on-timeout deny
// included: the dialog comes up, and its own hook sends the notice.
func TestPlanUnansweredGoesToItsDialog(t *testing.T) {
	f := newFakeAPI()
	o := away()
	o.OnTimeout = "deny"
	r := planRunner(f, o, nil)
	if out := hookOn(t, r, planBefore); out != "" {
		t.Errorf("stdout %q", out)
	}
	if n := len(f.notices()); n != 0 {
		t.Errorf("%d notices before the dialog", n)
	}
	if out := hookOn(t, r, planInput); out != "" {
		t.Errorf("stdout %q", out)
	}
	if n := f.notices(); len(n) != 1 || n[0]["body"] != planWaiting {
		t.Errorf("notices %+v", n)
	}
}

// Coming back to the computer takes the plan off the phone and leaves it to
// the dialog, and so does Claude Code ending the hook.
func TestPlanHandedBack(t *testing.T) {
	for name, back := range map[string]bool{"back at the desk": true, "the hook is ended": false} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAPI()
			o := away()
			if back {
				o.Desk = "auto"
			}
			r := planRunner(f, o, nil)
			var out string
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if back {
					r.Idle = func(context.Context) (time.Duration, error) {
						if time.Since(start) < 30*time.Second {
							return time.Hour, nil
						}
						return 0, nil
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if !back {
					time.AfterFunc(30*time.Second, cancel)
				}
				out = string(r.Hook(ctx, Claude, strings.NewReader(planBefore)))
				if took := time.Since(start); took > time.Minute {
					t.Errorf("handed back after %s", took)
				}
			})
			if out != "" || !f.ended() || len(f.notices()) != 0 {
				t.Errorf("stdout %q, card ended %v, notices %+v", out, f.ended(), f.notices())
			}
		})
	}
}
