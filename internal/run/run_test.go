package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/mac-lucky/pushward-cli/internal/api"
	"github.com/mac-lucky/pushward-cli/internal/cardtext"
	"github.com/mac-lucky/pushward-cli/internal/e2e"
)

// apiCall is one call the fake PushWard got.
type apiCall struct {
	op     string
	params map[string]string
	body   map[string]any
}

// fakeAPI answers every call with reply, or an empty object, after the
// delay its kind has (kind), cut short by the call's context unless deaf.
// marks, when set, is touched once the first call of kind markOn arrives.
type fakeAPI struct {
	mu     sync.Mutex
	calls  []apiCall
	reply  func(ctx context.Context, op string) error
	delay  map[string]time.Duration
	deaf   bool
	markOn string
	marks  string
}

// untilMarked is a script that prints a line every 50 ms until the fake's
// marks file exists (at most 15 s), so a run lasts until the call it waits
// for went out however slow the machine is.
func untilMarked(f *fakeAPI) string {
	return fmt.Sprintf(`n=0; while [ ! -e '%s' ] && [ $n -lt 300 ]; do n=$((n+1)); echo "step $n"; sleep 0.05; done; `, f.marks)
}

// markWhen makes f touch a file in t's temp dir on the first call of kind k.
func markWhen(t *testing.T, f *fakeAPI, k string) {
	f.markOn, f.marks = k, filepath.Join(t.TempDir(), "marked")
}

// kind names a call for fakeAPI.delay: its op, or for updateActivity start,
// end or update.
func kind(op string, body map[string]any) string {
	if op != "updateActivity" {
		return op
	}
	switch body["state"] {
	case "ongoing":
		return "start"
	case "ended":
		return "end"
	}
	return "update"
}

func (f *fakeAPI) call(ctx context.Context, op string, params map[string]string, _ url.Values, body map[string]any) ([]byte, error) {
	var copied map[string]any
	if body != nil {
		b, _ := json.Marshal(body)
		_ = json.Unmarshal(b, &copied)
	}
	f.mu.Lock()
	f.calls = append(f.calls, apiCall{op, params, copied})
	f.mu.Unlock()
	if f.marks != "" && kind(op, body) == f.markOn {
		_ = os.WriteFile(f.marks, nil, 0o600)
	}
	if d := f.delay[kind(op, body)]; d > 0 {
		t := time.NewTimer(d)
		if f.deaf {
			<-t.C
		} else {
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				return nil, &api.TransportError{Method: "X", Path: "/", Err: ctx.Err()}
			}
		}
	}
	if f.reply != nil {
		if err := f.reply(ctx, op); err != nil {
			return nil, err
		}
	}
	return []byte(`{}`), nil
}

func (f *fakeAPI) sent(op string) []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []apiCall
	for _, c := range f.calls {
		if c.op == op {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeAPI) all() []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apiCall(nil), f.calls...)
}

// syncBuffer is a bytes.Buffer the pumps and the test can share; wrote, when
// set, gets every write.
type syncBuffer struct {
	mu    sync.Mutex
	b     bytes.Buffer
	wrote chan<- string
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wrote != nil {
		s.wrote <- string(p)
	}
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func needShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("these tests run sh")
	}
}

type ran struct {
	code           int
	stdout, stderr *syncBuffer
}

// notReached stands in for a witness that never got the signal pushward got,
// which pushward then passes on.
func notReached(os.Signal, time.Duration) bool { return false }

// runWith runs argv with a fake PushWard (nil for none) and opts.
func runWith(t *testing.T, f *fakeAPI, opts Options, adjust func(*Runner), argv ...string) ran {
	t.Helper()
	out, errb := &syncBuffer{}, &syncBuffer{}
	r := &Runner{Opts: opts, Stdin: strings.NewReader(""), Stdout: out, Stderr: errb, Reached: notReached}
	if f != nil {
		r.Call = f.call
	} else {
		r.NoCard = errors.New("no API key")
	}
	if adjust != nil {
		adjust(r)
	}
	code := r.Run(context.Background(), argv)
	return ran{code, out, errb}
}

func content(c apiCall) map[string]any {
	m, _ := c.body["content"].(map[string]any)
	return m
}

// outcomeOf is an ended card's state without how long the run took, which
// the generic card adds.
func outcomeOf(end map[string]any) string {
	s, _ := end["state"].(string)
	if i := strings.LastIndex(s, " after "); i >= 0 {
		return s[:i]
	}
	if i := strings.LastIndex(s, " in "); i >= 0 {
		return s[:i]
	}
	return s
}

func TestExitCodes(t *testing.T) {
	needShell(t)
	for name, tc := range map[string]struct {
		argv []string
		want int
	}{
		"success":   {[]string{"sh", "-c", "exit 0"}, 0},
		"exit 3":    {[]string{"sh", "-c", "exit 3"}, 3},
		"not found": {[]string{"pushward-test-no-such-command"}, 127},
		"no file":   {[]string{"./pushward-test-no-such-file"}, 127},
		"signal":    {[]string{"sh", "-c", "kill -TERM $$"}, 128 + int(syscall.SIGTERM)},
	} {
		r := runWith(t, nil, Options{}, nil, tc.argv...)
		if r.code != tc.want {
			t.Errorf("%s: exit %d, want %d (stderr %q)", name, r.code, tc.want, r.stderr)
		}
	}
	r := runWith(t, nil, Options{}, nil, "pushward-test-no-such-command")
	if !strings.Contains(r.stderr.String(), "pushward-test-no-such-command: command not found") {
		t.Errorf("stderr %q", r.stderr)
	}
}

// A command that never started has no card, but its failure is told.
func TestNotFoundNotifies(t *testing.T) {
	f := &fakeAPI{}
	r := runWith(t, f, Options{}, nil, "pushward-test-no-such-command", "--flag")
	calls := f.all()
	if r.code != 127 || len(calls) != 1 || calls[0].op != "createNotification" {
		t.Fatalf("exit %d calls %+v", r.code, calls)
	}
	if b := calls[0].body; b["title"] != "pushward-test-no-such-command: Failed (exit 127)" || b["body"] != "pushward-test-no-such-command: command not found" {
		t.Errorf("notification %v", b)
	}
}

// Without a terminal the output goes through untouched, stdout and stderr
// each to its own stream, whatever the card makes of it.
func TestPassthroughPipes(t *testing.T) {
	needShell(t)
	script := `printf 'one\n\033[31mred\033[0m\r\nbin\001\002\377\n'; printf 'err line\n' >&2; printf '{"not":"terraform"}\n{broken\n'; printf 'tail'`
	want := "one\n\033[31mred\033[0m\r\nbin\001\002\377\n{\"not\":\"terraform\"}\n{broken\ntail"
	for _, progress := range []string{"off", "terraform", "packer"} {
		f := &fakeAPI{}
		r := runWith(t, f, Options{Progress: progress}, nil, "sh", "-c", script)
		if r.code != 0 || r.stdout.String() != want || r.stderr.String() != "err line\n" {
			t.Errorf("progress %s: exit %d\nstdout %q\nstderr %q", progress, r.code, r.stdout, r.stderr)
		}
	}
}

func scan(chunks ...string) *outputLog {
	l := newOutputLog()
	s := scanner{log: l}
	for _, c := range chunks {
		s.feed([]byte(c))
	}
	return l
}

func TestLastLine(t *testing.T) {
	for name, tc := range map[string]struct {
		in   []string
		want string
	}{
		"colours":         {[]string{"\x1b[1;32mgreen\x1b[0m text\n"}, "green text"},
		"progress bar":    {[]string{"Downloading  10%\rDownloading  50%\r"}, "Downloading  50%"},
		"bar redrawn":     {[]string{"copying 1/3\rcopying 2/3"}, "copying 2/3"},
		"bar cleared":     {[]string{"progress 90%\r          \r"}, "progress 90%"},
		"crlf":            {[]string{"done\r\n"}, "done"},
		"control chars":   {[]string{"a\x07b\x08c\x00d\n"}, "abcd"},
		"tab":             {[]string{"a\tb\n"}, "a b"},
		"title escape":    {[]string{"\x1b]0;window title\x07visible\n"}, "visible"},
		"split escape":    {[]string{"\x1b[", "31", "mred\n"}, "red"},
		"charset escape":  {[]string{"\x1b(Bplain\n"}, "plain"},
		"blank lines":     {[]string{"kept\n\n   \n"}, "kept"},
		"partial wins":    {[]string{"finished\nwaiting for input: "}, "waiting for input:"},
		"other stream":    {[]string{"first\n", "second\n"}, "second"},
		"invalid utf8":    {[]string{"ok \xff\xfe\n"}, "ok"},
		"two-byte escape": {[]string{"\x1b7saved\x1b8\n"}, "saved"},
	} {
		if got := scan(tc.in...).line; got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	long := scan(strings.Repeat("x", 3*maxSegment) + "\n").line
	if len(long) != maxSegment {
		t.Errorf("a long line keeps %d bytes, want %d", len(long), maxSegment)
	}
	l := scan("1\n2\n3\n4\n5\n6\n7\n")
	if strings.Join(l.recent, ",") != "3,4,5,6,7" {
		t.Errorf("recent %v", l.recent)
	}
}

// The card's line is masked like the agent's texts and cut to what the
// server takes.
func TestCardLineMaskedAndCut(t *testing.T) {
	c := &card{opts: Options{}, log: scan("using PUSHWARD_API_TOKEN=hlk_abcdefgh12345678 now\n")}
	if got := c.running()["state"]; got != "using PUSHWARD_API_TOKEN=*** now" {
		t.Errorf("state %q", got)
	}
	c.log = scan(strings.Repeat("y", 1000) + "\n")
	if got := c.running()["state"].(string); len([]rune(got)) != maxState || !strings.HasSuffix(got, "...") {
		t.Errorf("long state is %d runes: %q", len([]rune(got)), got)
	}
}

func TestCardLifecycle(t *testing.T) {
	needShell(t)
	f := &fakeAPI{}
	r := runWith(t, f, Options{Slug: "build-1", Name: "make release"}, nil, "sh", "-c", "echo compiling; echo linked; exit 0")
	if r.code != 0 {
		t.Fatalf("exit %d", r.code)
	}
	calls := f.all()
	if len(calls) != 3 || calls[0].op != "createActivity" || calls[1].op != "updateActivity" || calls[2].op != "updateActivity" {
		t.Fatalf("calls %+v", calls)
	}
	if calls[0].body["slug"] != "build-1" || calls[0].body["name"] != "make release" || calls[0].body["ended_ttl"] != float64(endedTTL) || calls[0].body["stale_ttl"] != float64(staleTTL) {
		t.Errorf("create %v", calls[0].body)
	}
	start := content(calls[1])
	since, _ := start["start_date"].(float64)
	if calls[1].body["state"] != "ongoing" || start["template"] != "countdown" || start["direction"] != "up" || time.Since(time.Unix(int64(since), 0)) > time.Minute {
		t.Errorf("start %v", calls[1].body)
	}
	// The server merges the content into what the slug had: an earlier run's
	// colour and subtitle are cleared, not carried into this one.
	for _, k := range []string{"accent_color", "subtitle"} {
		if v, ok := start[k]; !ok || v != nil {
			t.Errorf("start %s: %v (sent %v)", k, v, ok)
		}
	}
	end := content(calls[2])
	if calls[2].body["state"] != "ended" || end["state"] != "Done" || end["accent_color"] != "green" || end["subtitle"] != "linked" || end["start_date"] != nil {
		t.Errorf("end %v", calls[2].body)
	}
	if len(f.sent("createNotification")) != 0 {
		t.Error("a success sent a notification")
	}
}

// A clock the server finds too far ahead loses its start date, not the card.
func TestStartDateRefused(t *testing.T) {
	needShell(t)
	var once sync.Once
	f := &fakeAPI{reply: func(_ context.Context, op string) error {
		err := error(nil)
		if op == "updateActivity" {
			once.Do(func() { err = &api.Error{Method: "PATCH", Path: "/activities/s", Status: 422} })
		}
		return err
	}}
	r := runWith(t, f, Options{Slug: "s"}, nil, "sh", "-c", "exit 0")
	ups := f.sent("updateActivity")
	if r.code != 0 || len(ups) != 3 || content(ups[0])["start_date"] == nil || content(ups[1])["start_date"] != nil || r.stderr.String() != "" {
		t.Errorf("exit %d stderr %q updates %+v", r.code, r.stderr, ups)
	}
}

func TestFailureNotifies(t *testing.T) {
	needShell(t)
	f := &fakeAPI{}
	r := runWith(t, f, Options{Slug: "backup-1", Name: "backup.sh"}, nil, "sh", "-c", "echo copying; sleep 0.2; echo 'disk full' >&2; exit 3")
	if r.code != 3 {
		t.Fatalf("exit %d", r.code)
	}
	ends := f.sent("updateActivity")
	end := content(ends[len(ends)-1])
	// The generic card, which draws the outcome's colour and the subtitle on
	// every app, with how long the run took.
	if end["template"] != "generic" || !strings.HasPrefix(end["state"].(string), "Failed (exit 3) after ") || end["accent_color"] != "red" ||
		end["icon"] != "xmark.circle.fill" || end["subtitle"] != "disk full" || end["progress"] != float64(1) {
		t.Errorf("end %v", end)
	}
	n := f.sent("createNotification")
	if len(n) != 1 {
		t.Fatalf("%d notifications", len(n))
	}
	b := n[0].body
	if b["title"] != "backup.sh: Failed (exit 3)" || b["body"] != "copying\ndisk full" || b["collapse_id"] != "backup-1" || b["thread_id"] != threadID {
		t.Errorf("notification %v", b)
	}

	for notify, want := range map[string]int{"never": 0, "always": 1} {
		f := &fakeAPI{}
		runWith(t, f, Options{Notify: notify}, nil, "sh", "-c", "exit 3")
		if got := len(f.sent("createNotification")); got != want {
			t.Errorf("--notify %s on failure: %d notifications", notify, got)
		}
	}
	f = &fakeAPI{}
	runWith(t, f, Options{Notify: "always"}, nil, "sh", "-c", "echo fine")
	if n := f.sent("createNotification"); len(n) != 1 || !strings.HasSuffix(n[0].body["title"].(string), ": Done") {
		t.Errorf("--notify always on success: %+v", n)
	}
}

// The notification quotes the line the command was still writing when it
// ended, often the error the card shows, masked and cut like the lines before
// it, and once when it is the last finished line too.
func TestNoticeQuotesLineBeingWritten(t *testing.T) {
	needShell(t)
	long := strings.Repeat("z", 3*noticeLine)
	for name, tc := range map[string]struct{ script, body string }{
		"unfinished": {`echo copying; printf 'Error: PUSHWARD_API_TOKEN=hlk_abcdefgh12345678 refused'; exit 3`,
			"copying\nError: PUSHWARD_API_TOKEN=*** refused"},
		"redrawn":  {`echo copying; printf 'upload 10%%\rupload 40%%'; exit 3`, "copying\nupload 40%"},
		"long":     {`echo copying; printf ` + long + `; exit 3`, "copying\n" + cardtext.Cut(long, noticeLine)},
		"finished": {`echo copying; echo 'Error: disk full'; exit 3`, "copying\nError: disk full"},
		"repeated": {`echo 'Error: disk full'; printf 'Error: disk full'; exit 3`, "Error: disk full"},
	} {
		f := &fakeAPI{}
		if r := runWith(t, f, Options{Slug: "s"}, nil, "sh", "-c", tc.script); r.code != 3 {
			t.Fatalf("%s: exit %d", name, r.code)
		}
		if n := f.sent("createNotification"); len(n) != 1 || n[0].body["body"] != tc.body {
			t.Errorf("%s: notifications %+v, want body %q", name, n, tc.body)
		}
	}
}

// The notification's body fits what an encryption key can seal next to its
// title, also when its lines are long non-ASCII text: cut further than
// noticeBody, from the end like it, and no further than it has to be.
func TestNoticeFitsSealed(t *testing.T) {
	c := &card{opts: Options{Name: "backup.sh"}}
	var lines []string
	for i := range 5 {
		lines = append(lines, fmt.Sprintf("%d %s", i, strings.Repeat("\u65e5", 190)))
	}
	full := strings.Join(lines, "\n")
	n := c.notice(outcome{code: 1}, view{recent: lines})
	title, body := n["title"].(string), n["body"].(string)
	kept := utf8.RuneCountInString(body)
	switch {
	case !(e2e.Message{Title: title, Body: body}).Fits():
		t.Errorf("%d bytes do not fit", len(body))
	case body != cardtext.Cut(full, kept):
		t.Errorf("not cut from the end: %q", body)
	case (e2e.Message{Title: title, Body: cardtext.Cut(full, kept+1)}).Fits():
		t.Errorf("cut to %d characters where %d fit", kept, kept+1)
	}

	lines = []string{strings.Repeat("x", 190), strings.Repeat("y", 190)}
	if n = c.notice(outcome{code: 1}, view{recent: lines}); n["body"] != strings.Join(lines, "\n") {
		t.Errorf("short body cut: %q", n["body"])
	}
}

// --no-output keeps every byte of output off the card and out of the
// notification.
func TestNoOutput(t *testing.T) {
	needShell(t)
	f := &fakeAPI{}
	r := runWith(t, f, Options{NoOutput: true, Every: 50 * time.Millisecond}, nil,
		"sh", "-c", "echo private-marker-1; sleep 0.3; echo private-marker-2 >&2; exit 1")
	if r.code != 1 || !strings.Contains(r.stdout.String(), "private-marker-1") {
		t.Fatalf("exit %d stdout %q", r.code, r.stdout)
	}
	for _, c := range f.all() {
		b, _ := json.Marshal(c.body)
		if bytes.Contains(b, []byte("private-marker")) {
			t.Errorf("%s carried output: %s", c.op, b)
		}
	}
	n := f.sent("createNotification")
	if len(n) != 1 || !strings.HasPrefix(n[0].body["body"].(string), "Ran for ") {
		t.Errorf("notification %+v", n)
	}
	ups := f.sent("updateActivity")
	if content(ups[0])["state"] != "Running" || outcomeOf(content(ups[len(ups)-1])) != "Failed (exit 1)" {
		t.Errorf("updates %+v", ups)
	}
	// No subtitle of its own, and none left from an earlier run.
	if v, ok := content(ups[len(ups)-1])["subtitle"]; !ok || v != nil {
		t.Errorf("end subtitle %v (sent %v)", v, ok)
	}
}

// A private key in the output stays off the card and out of the
// notification, however many lines it has and wherever the BEGIN line is.
func TestKeyInOutputMasked(t *testing.T) {
	needShell(t)
	// Put together from pieces, so no secret scanner takes them for a leak.
	begin, end := "-----BEGIN RSA "+"PRIVATE KEY-----", "-----END RSA "+"PRIVATE KEY-----"
	word := "sesame" + "-" + "open"
	var body []string
	for i := range 12 {
		body = append(body, "MIIE"+strings.Repeat(string(rune('a'+i)), 60))
	}
	for name, tc := range map[string]struct {
		script string
		// tail is what the notification's body ends with.
		tail string
	}{
		"whole key, then a failure": {
			fmt.Sprintf("printf '%%s\\n' '%s' %s '%s'; exit 3", begin, strings.Join(body, " "), end),
			"***\n" + end,
		},
		"cut short": {
			fmt.Sprintf("printf '%%s\\n' 'copying key' '%s' %s; exit 3", begin, strings.Join(body, " ")),
			begin + "\n***",
		},
		// A rule that needs two lines sees them together.
		"password on the next line": {
			fmt.Sprintf("printf 'Pass%s:\\n%s\\n'; exit 3", "word", word),
			"Password:\n***",
		},
	} {
		f := &fakeAPI{}
		r := runWith(t, f, Options{}, nil, "sh", "-c", tc.script)
		if r.code != 3 {
			t.Fatalf("%s: exit %d stderr %q", name, r.code, r.stderr)
		}
		for _, c := range f.all() {
			b, _ := json.Marshal(c.body)
			for _, l := range append(body, word) {
				if bytes.Contains(b, []byte(l)) {
					t.Errorf("%s: %s carried %q: %s", name, c.op, l, b)
				}
			}
		}
		n := f.sent("createNotification")
		if len(n) != 1 || !strings.HasSuffix(n[0].body["body"].(string), tc.tail) {
			t.Errorf("%s: notification %+v", name, n)
		}
	}
}

// A burst of output costs no update per line: the start, the end, and in
// between at most one update per interval.
func TestCoalescing(t *testing.T) {
	needShell(t)
	f := &fakeAPI{}
	started := time.Now()
	r := runWith(t, f, Options{}, nil, "sh", "-c", `i=0; while [ $i -lt 1000 ]; do echo "line $i"; i=$((i+1)); done`)
	if r.code != 0 || strings.Count(r.stdout.String(), "\n") != 1000 {
		t.Fatalf("exit %d, %d lines", r.code, strings.Count(r.stdout.String(), "\n"))
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the burst took %s", took)
	}
	ups := f.sent("updateActivity")
	if len(f.sent("createActivity")) != 1 || len(ups) < 2 || len(ups) > 4 {
		t.Fatalf("%d updates for 1000 lines: %+v", len(ups), ups)
	}
	if got := content(ups[len(ups)-1])["subtitle"]; got != "line 999" {
		t.Errorf("end subtitle %v", got)
	}

	// Slower output with a short interval: updates carry the latest line,
	// still fewer than the lines.
	f = &fakeAPI{}
	runWith(t, f, Options{Every: 250 * time.Millisecond}, nil, "sh", "-c", `for i in 1 2 3 4 5 6 7 8; do echo "step $i"; sleep 0.1; done`)
	ups = f.sent("updateActivity")
	between := ups[1 : len(ups)-1]
	if len(between) == 0 || len(between) >= 8 {
		t.Fatalf("%d updates in between for 8 lines over 0.8s", len(between))
	}
	for _, u := range between {
		if s, _ := content(u)["state"].(string); !strings.HasPrefix(s, "step ") {
			t.Errorf("update state %q", s)
		}
	}
}

// laCalls counts the calls that count against the Live Activity quota.
func laCalls(f *fakeAPI) int {
	return len(f.sent("createActivity")) + len(f.sent("updateActivity"))
}

// A run keeps to its budget of Live Activity calls however much the command
// prints, and the end is always among them.
func TestBudget(t *testing.T) {
	needShell(t)
	const chatty = `i=0; while [ $i -lt 200 ]; do echo "line $i"; i=$((i+1)); sleep 0.01; done`
	for _, max := range []int{3, 6, DefaultMaxUpdates} {
		f := &fakeAPI{}
		r := runWith(t, f, Options{Every: 10 * time.Millisecond, MaxUpdates: max}, nil, "sh", "-c", chatty)
		if r.code != 0 {
			t.Fatalf("exit %d", r.code)
		}
		got := f.kinds()
		if laCalls(f) > max || got[len(got)-1] != "end" {
			t.Errorf("--max-updates %d: calls %v", max, got)
		}
		if max == 6 && laCalls(f) != max {
			t.Errorf("--max-updates 6: %d calls for 2s of output: %v", laCalls(f), got)
		}
	}
}

// The gap before each update grows from --every as the run goes on, up to
// keepAlive.
func TestGapsGrow(t *testing.T) {
	c := &card{opts: Options{Every: DefaultEvery}}
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute,
		20 * time.Minute, 40 * time.Minute, keepAlive, keepAlive, keepAlive}
	for n, w := range want {
		if got := c.gap(n); got != w {
			t.Errorf("gap %d: %s, want %s", n, got, w)
		}
	}
	c.opts.Every = MinEvery
	if got := c.gap(20); got != 100*MinEvery {
		t.Errorf("gap at --every 5s: %s", got)
	}
}

// A command that prints nothing new still gets an update every keepAlive,
// with what the card shows, so PushWard does not end its card as stale; the
// budget bounds those too.
func TestKeepAlive(t *testing.T) {
	needShell(t)
	for max, want := range map[int]int{DefaultMaxUpdates: 3, 4: 1} {
		f := &fakeAPI{}
		runWith(t, f, Options{MaxUpdates: max, keepAlive: 150 * time.Millisecond}, nil, "sh", "-c", "echo waiting; sleep 0.8")
		var kept int
		for _, u := range f.sent("updateActivity") {
			if u.body["state"] == nil {
				kept++
				if content(u)["state"] != "waiting" {
					t.Errorf("keepalive %v", u.body)
				}
			}
		}
		if kept < want || (max == 4 && kept != want) || laCalls(f) > max {
			t.Errorf("--max-updates %d: %d keepalives, calls %v", max, kept, f.kinds())
		}
	}
}

// After a 429 the card gets no more updates, and the end still goes out,
// once.
func TestQuotaStopsUpdates(t *testing.T) {
	needShell(t)
	f := &fakeAPI{}
	f.reply = func(_ context.Context, op string) error {
		f.mu.Lock()
		last := f.calls[len(f.calls)-1]
		f.mu.Unlock()
		if kind(last.op, last.body) == "update" {
			return &api.Error{Method: "PATCH", Path: "/activities/s", Status: 429, Code: api.CodeQuotaExceeded}
		}
		return nil
	}
	markWhen(t, f, "update")
	r := runWith(t, f, Options{Every: 20 * time.Millisecond}, nil, "sh", "-c", untilMarked(f)+`for i in 1 2 3 4 5; do echo "more $i"; sleep 0.05; done; exit 2`)
	// The end and the notification go out side by side.
	got := f.kinds()
	if len(got) == 5 {
		slices.Sort(got[3:])
	}
	if s := strings.Join(got, " "); s != "createActivity start update createNotification end" {
		t.Errorf("calls %s", s)
	}
	if s := r.stderr.String(); strings.Count(s, "pushward:") != 1 || !strings.Contains(s, "429") {
		t.Errorf("stderr %q", s)
	}
}

// A bar is worth an update when it moves a tenth of the total or reaches the
// end, not when only the resource it names changes; the plain card on any
// change of what it shows.
func TestWorthSending(t *testing.T) {
	bar := func(p float64, line string) map[string]any {
		return map[string]any{"template": "generic", "progress": p, "state": line}
	}
	plain := func(line string) map[string]any { return map[string]any{"template": "countdown", "state": line} }
	tfSteps := func(step int, fill any, line string) map[string]any {
		return map[string]any{"template": "steps", "current_step": step, "step_weights": []float64{1, 1}, "progress": fill, "state": line}
	}
	steps := func(step int, line string) map[string]any {
		return map[string]any{"template": "steps", "current_step": step, "step_weights": nil, "state": line}
	}
	for name, tc := range map[string]struct {
		next, last map[string]any
		want       bool
	}{
		"first":            {plain("a"), nil, true},
		"line changed":     {plain("b"), plain("a"), true},
		"same line":        {plain("a"), plain("a"), false},
		"bar appears":      {bar(0, "x"), plain("a"), true},
		"resource changed": {bar(0.05, "y"), bar(0, "x"), false},
		"a tenth":          {bar(0.3, "y"), bar(0.2, "x"), true},
		"the end":          {bar(1, "y"), bar(0.95, "x"), true},
		"a new plan":       {bar(0, "y"), bar(0.6, "x"), true},
		// Terraform's steps fill Apply like the bar, and show the latest
		// line while planning, as the timer does; the other steps cards
		// show the latest line.
		"plan line":        {tfSteps(1, nil, "b"), tfSteps(1, nil, "a"), true},
		"plan same":        {tfSteps(1, nil, "a"), tfSteps(1, nil, "a"), false},
		"apply starts":     {tfSteps(2, 0.0, "b"), tfSteps(1, nil, "a"), true},
		"apply resource":   {tfSteps(2, 0.05, "b"), tfSteps(2, 0.0, "a"), false},
		"apply a tenth":    {tfSteps(2, 0.2, "b"), tfSteps(2, 0.1, "a"), true},
		"steps line":       {steps(2, "b"), steps(2, "a"), true},
		"steps same":       {steps(2, "a"), steps(2, "a"), false},
		"steps from timer": {steps(1, "a"), plain("a"), true},
	} {
		if got := worthSending(tc.next, tc.last); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestAPIFailures(t *testing.T) {
	needShell(t)
	slow := func(ctx context.Context, op string) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for name, tc := range map[string]struct {
		reply func(context.Context, string) error
		// calls is how many reach PushWard: a refused key stops them all.
		calls int
	}{
		"unreachable": {func(context.Context, string) error {
			return &api.TransportError{Method: "POST", Path: "/activities", Err: errors.New("connection refused")}
		}, 2},
		"401": {func(context.Context, string) error {
			return &api.Error{Method: "POST", Path: "/activities", Status: 401, Code: "auth.invalid_token"}
		}, 1},
		// The create still under way when the command exits may have
		// landed, so its card is deleted too.
		"slow": {slow, 3},
	} {
		f := &fakeAPI{reply: tc.reply}
		begun := time.Now()
		r := runWith(t, f, Options{CallTimeout: 300 * time.Millisecond, EndWithin: 300 * time.Millisecond}, nil,
			"sh", "-c", "echo started; exit 3")
		took := time.Since(begun)
		if r.code != 3 || r.stdout.String() != "started\n" {
			t.Errorf("%s: exit %d stdout %q", name, r.code, r.stdout)
		}
		if took > 3*time.Second {
			t.Errorf("%s: the run took %s", name, took)
		}
		if n := strings.Count(r.stderr.String(), "pushward:"); n != 1 || strings.Contains(r.stderr.String(), "hlk_") {
			t.Errorf("%s: stderr %q", name, r.stderr)
		}
		if got := len(f.all()); got != tc.calls {
			t.Errorf("%s: %d calls, want %d: %+v", name, got, tc.calls, f.all())
		}
	}

	// A slow PushWard never holds up the command's start.
	gate := make(chan struct{})
	f := &fakeAPI{reply: func(ctx context.Context, op string) error {
		select {
		case <-gate:
		case <-ctx.Done():
		}
		return nil
	}}
	wrote := make(chan string, 16)
	out := &syncBuffer{wrote: wrote}
	done := make(chan int, 1)
	go func() {
		r := &Runner{Call: f.call, Opts: Options{CallTimeout: 5 * time.Second, EndWithin: time.Second}, Stdin: strings.NewReader(""), Stdout: out, Stderr: &syncBuffer{}}
		done <- r.Run(context.Background(), []string{"sh", "-c", "echo up; exit 0"})
	}()
	select {
	case <-wrote:
	case <-time.After(3 * time.Second):
		t.Fatal("the command did not start while PushWard hung")
	}
	close(gate)
	if code := <-done; code != 0 {
		t.Errorf("exit %d", code)
	}
}

// kinds lists the calls f got, by kind.
func (f *fakeAPI) kinds() []string {
	var out []string
	for _, c := range f.all() {
		out = append(out, kind(c.op, c.body))
	}
	return out
}

// A slow PushWard still gets the card ended: once the command exits, an
// update still under way is cut short and the end goes out with all of its
// time, never after an update that no longer matters. A command that exits
// before its card is up still gets it, ended at once, unless PushWard keeps
// the create waiting past half of EndWithin.
func TestSlowPushWardEnds(t *testing.T) {
	needShell(t)
	for name, tc := range map[string]struct {
		delay     map[string]time.Duration
		endWithin time.Duration
		script    string
		every     time.Duration
		// untilMarked runs the script once a call of this kind went out.
		untilMarked string
		want        []string
	}{
		// Seconds a call: the command exits while the start is under way.
		"every call slow": {
			delay:  map[string]time.Duration{"createActivity": 1500 * time.Millisecond, "start": 1500 * time.Millisecond, "end": 1500 * time.Millisecond, "createNotification": 1500 * time.Millisecond},
			script: "echo working; sleep 2; exit 3",
			want:   []string{"createActivity", "start", "end", "createNotification"},
		},
		// An update that hangs is cut short by the exit, and no other one
		// goes out after it.
		"update hangs": {
			delay:       map[string]time.Duration{"update": time.Minute},
			untilMarked: "update",
			script:      "echo two; sleep 0.3; exit 0",
			every:       50 * time.Millisecond,
			want:        []string{"createActivity", "start", "update", "end"},
		},
		"quick command": {
			script: "exit 0",
			want:   []string{"createActivity", "start", "end"},
		},
		"create slow": {
			delay:  map[string]time.Duration{"createActivity": 1500 * time.Millisecond},
			script: "exit 0",
			want:   []string{"createActivity", "start", "end"},
		},
		// The create still hangs half of EndWithin after the exit: the card
		// of this run's own it may have made is deleted, never started.
		"create hangs": {
			delay:     map[string]time.Duration{"createActivity": time.Minute},
			endWithin: time.Second,
			script:    "exit 0",
			want:      []string{"createActivity", "deleteActivity"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := &fakeAPI{delay: tc.delay}
			script := tc.script
			if tc.untilMarked != "" {
				markWhen(t, f, tc.untilMarked)
				script = untilMarked(f) + script
			}
			var exitedAt time.Time
			r := runWith(t, f, Options{Every: tc.every, EndWithin: tc.endWithin}, func(r *Runner) {
				r.afterExit = func() { exitedAt = time.Now() }
			}, "sh", "-c", script)
			took := time.Since(exitedAt)
			// The end and the notification go out side by side.
			got := f.kinds()
			slices.Sort(got)
			slices.Sort(tc.want)
			if !slices.Equal(got, tc.want) {
				t.Errorf("calls %v, want %v", got, tc.want)
			}
			if r.stderr.String() != "" {
				t.Errorf("stderr %q", r.stderr)
			}
			if took > 4*time.Second {
				t.Errorf("returned %s after the command exited", took)
			}
		})
	}
}

// A 403 refuses what the key may not do, not the key: a key that may send
// notifications but has no activity permission (or none for this slug) gets
// no card, and the failure notification all the same.
func TestForbiddenCardStillNotifies(t *testing.T) {
	needShell(t)
	f := &fakeAPI{reply: func(_ context.Context, op string) error {
		if op == "createActivity" {
			return &api.Error{Method: "POST", Path: "/activities", Status: 403, Code: "integration_key.permission_denied"}
		}
		return nil
	}}
	r := runWith(t, f, Options{}, nil, "sh", "-c", "echo copying; exit 3")
	if r.code != 3 {
		t.Fatalf("exit %d", r.code)
	}
	if n := f.sent("createNotification"); len(n) != 1 || n[0].body["title"] != "sh: Failed (exit 3)" {
		t.Errorf("notifications %+v", n)
	}
	if len(f.sent("updateActivity")) != 0 {
		t.Error("updated a card that was refused")
	}
	if s := r.stderr.String(); strings.Count(s, "pushward:") != 1 || !strings.Contains(s, "403 integration_key.permission_denied") || strings.Contains(s, "refused the key") {
		t.Errorf("stderr %q", s)
	}
}

// The card's end and the notification go out side by side, and a refusal of
// one is no race with the other. The Caller shares no lock with the card, so
// the race detector sees what the card itself orders.
func TestEndRefusedWhileNotifying(t *testing.T) {
	needShell(t)
	ops := make(chan string, 16)
	call := func(_ context.Context, op string, _ map[string]string, _ url.Values, body map[string]any) ([]byte, error) {
		ops <- op
		if op == "updateActivity" && body["state"] == "ended" {
			return nil, &api.Error{Method: "PATCH", Path: "/activities/s", Status: 401}
		}
		return []byte(`{}`), nil
	}
	r := &Runner{Call: call, Opts: Options{Slug: "s"}, Stdin: strings.NewReader(""), Stdout: &syncBuffer{}, Stderr: &syncBuffer{}, Reached: notReached}
	if code := r.Run(context.Background(), []string{"sh", "-c", "exit 3"}); code != 3 {
		t.Fatalf("exit %d", code)
	}
	close(ops)
	var sent []string
	for op := range ops {
		sent = append(sent, op)
	}
	if !contains(sent, "createNotification") {
		t.Errorf("calls %v", sent)
	}
}

// Once the command has exited, a stop signal (a second Ctrl-C to get the
// shell back) cuts pushward's wait on a PushWard that does not answer.
func TestStopAfterExit(t *testing.T) {
	needShell(t)
	hang := func(ctx context.Context, op string) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for name, tc := range map[string]struct {
		argv []string
		want int
	}{
		"exited":    {[]string{"sh", "-c", "echo bye; exit 3"}, 3},
		"not found": {[]string{"pushward-test-no-such-command"}, 127},
	} {
		f := &fakeAPI{reply: hang}
		sigs := make(chan os.Signal, 1)
		wrote := make(chan string, 16)
		errb := &syncBuffer{wrote: wrote}
		out := &syncBuffer{wrote: wrote}
		r := &Runner{Call: f.call, Opts: Options{CallTimeout: 20 * time.Second, EndWithin: 20 * time.Second}, Stdin: strings.NewReader(""),
			Stdout: out, Stderr: errb, Signals: sigs, Reached: notReached}
		done := make(chan int, 1)
		go func() { done <- r.Run(context.Background(), tc.argv) }()
		// The command printed its last line or pushward said it is missing;
		// give it the moment to exit.
		select {
		case <-wrote:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no output", name)
		}
		time.Sleep(300 * time.Millisecond)
		stoppedAt := time.Now()
		sigs <- syscall.SIGINT
		select {
		case code := <-done:
			if took := time.Since(stoppedAt); took > stopGrace+2*time.Second {
				t.Errorf("%s: returned %s after the signal", name, took)
			}
			if code != tc.want {
				t.Errorf("%s: exit %d, want %d", name, code, tc.want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still waiting on PushWard after the signal", name)
		}
	}
}

// Run leaves no descriptor open behind it: the ends of the command's output
// it read are closed once it returns.
func TestNoDescriptorLeft(t *testing.T) {
	needShell(t)
	open := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skipf("no /dev/fd: %v", err)
		}
		return len(entries)
	}
	runWith(t, &fakeAPI{}, Options{}, nil, "sh", "-c", "echo warm-up")
	before := open()
	for range 3 {
		runWith(t, &fakeAPI{}, Options{}, nil, "sh", "-c", "echo out; echo err >&2")
	}
	if after := open(); after > before {
		t.Errorf("%d descriptors open after three runs, %d before", after, before)
	}
}

func TestNoKeyWarnsOnce(t *testing.T) {
	needShell(t)
	r := runWith(t, nil, Options{}, nil, "sh", "-c", "echo hi; exit 4")
	if r.code != 4 || strings.Count(r.stderr.String(), "pushward:") != 1 || !strings.Contains(r.stderr.String(), "no API key") {
		t.Errorf("exit %d stderr %q", r.code, r.stderr)
	}
}

// waitFor returns once the output has had want in it.
func waitFor(t *testing.T, wrote <-chan string, want string) {
	t.Helper()
	var seen string
	deadline := time.After(5 * time.Second)
	for !strings.Contains(seen, want) {
		select {
		case s := <-wrote:
			seen += s
		case <-deadline:
			t.Fatalf("no %q in %q", want, seen)
		}
	}
}

func TestSignals(t *testing.T) {
	needShell(t)
	type signalCase struct {
		sig          syscall.Signal
		fromTerminal bool
		// ownGroup runs the command in a process group of its own, as with
		// no terminal.
		ownGroup bool
		want     int
	}
	cases := map[string]signalCase{
		"Ctrl-C at terminal": {syscall.SIGINT, true, false, 128 + int(syscall.SIGTERM)},
		`Ctrl-\ at terminal`: {syscall.SIGQUIT, true, false, 128 + int(syscall.SIGTERM)},
	}
	for _, own := range []bool{false, true} {
		where := map[bool]string{false: "", true: " in its own group"}[own]
		cases["SIGTERM"+where] = signalCase{syscall.SIGTERM, false, own, 128 + int(syscall.SIGTERM)}
		cases["SIGHUP"+where] = signalCase{syscall.SIGHUP, false, own, 128 + int(syscall.SIGHUP)}
		cases["SIGINT"+where] = signalCase{syscall.SIGINT, false, own, 128 + int(syscall.SIGINT)}
		cases["SIGQUIT"+where] = signalCase{syscall.SIGQUIT, false, own, 128 + int(syscall.SIGQUIT)}
	}
	for name, tc := range cases {
		f := &fakeAPI{}
		sigs := make(chan os.Signal, 2)
		wrote := make(chan string, 64)
		out := &syncBuffer{wrote: wrote}
		// The terminal sent Ctrl-C and Ctrl-\ to the command as well.
		reached := func(s os.Signal, _ time.Duration) bool {
			return tc.fromTerminal && (s == syscall.SIGINT || s == syscall.SIGQUIT)
		}
		r := &Runner{Call: f.call, Opts: Options{Slug: "s"}, Stdin: strings.NewReader(""), Stdout: out, Stderr: &syncBuffer{},
			Signals: sigs, Reached: reached, OwnGroup: func() bool { return tc.ownGroup }}
		done := make(chan int, 1)
		go func() { done <- r.Run(context.Background(), []string{"sh", "-c", "echo ready; exec sleep 30"}) }()
		waitFor(t, wrote, "ready")
		sigs <- tc.sig
		if tc.fromTerminal {
			// The terminal sent Ctrl-C to the command itself; pushward does
			// not send a second one, so a command that ignores it runs on.
			select {
			case code := <-done:
				t.Fatalf("%s: exited %d", name, code)
			case <-time.After(300 * time.Millisecond):
			}
			sigs <- syscall.SIGTERM
		}
		var code int
		select {
		case code = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still running", name)
		}
		if code != tc.want {
			t.Errorf("%s: exit %d, want %d", name, code, tc.want)
		}
		ups := f.sent("updateActivity")
		end := content(ups[len(ups)-1])
		if !strings.HasPrefix(end["state"].(string), "Stopped") || end["accent_color"] != "#8E8E93" {
			t.Errorf("%s: end %v", name, end)
		}
		if n := f.sent("createNotification"); len(n) != 0 {
			t.Errorf("%s: a stop sent a notification", name)
		}
	}
}

// A command killed by a signal pushward never got failed on its own: the
// card says so and a notification goes out.
func TestKilledCommandNotifies(t *testing.T) {
	needShell(t)
	f := &fakeAPI{}
	r := runWith(t, f, Options{}, nil, "sh", "-c", "kill -KILL $$")
	if r.code != 128+int(syscall.SIGKILL) {
		t.Fatalf("exit %d", r.code)
	}
	ups := f.sent("updateActivity")
	if got := outcomeOf(content(ups[len(ups)-1])); got != "Stopped (SIGKILL)" {
		t.Errorf("end %v", got)
	}
	if len(f.sent("createNotification")) != 1 {
		t.Error("no notification")
	}
}

func TestDefaultNameAndSlug(t *testing.T) {
	for argv, want := range map[string]string{
		"vagrant up":                                      "vagrant up",
		"terraform apply -auto-approve -json":             "terraform apply",
		"terraform -chdir=infra apply -auto-approve":      "terraform apply",
		"/usr/local/bin/packer build -machine-readable .": "packer build",
		"ansible-playbook -i hosts site.yml":              "ansible-playbook",
		"./backup.sh /mnt/data":                           "backup.sh /mnt/data",
		"docker compose up -d":                            "docker compose up",
		`C:\tools\tofu.exe plan`:                          "tofu plan",
		"env DEPLOY_PASSWORD=swordfish9 ./deploy.sh":      "env DEPLOY_PASSWORD=*** ./deploy.sh",
	} {
		if got := DefaultName(strings.Fields(argv)); got != want {
			t.Errorf("DefaultName(%s) = %q, want %q", argv, got, want)
		}
	}
	a, b := DefaultSlug([]string{"/usr/bin/Terraform.EXE"}), DefaultSlug([]string{"terraform"})
	if !strings.HasPrefix(a, "run-terraform-") || len(a) != len("run-terraform-")+8 || a == b {
		t.Errorf("slugs %q %q", a, b)
	}
	if s := DefaultSlug([]string{"./+++"}); !strings.HasPrefix(s, "run-cmd-") {
		t.Errorf("slug %q", s)
	}
}

func TestChooseParser(t *testing.T) {
	for _, tc := range []struct {
		mode, argv, want string
	}{
		{"auto", "terraform apply -auto-approve -json", "terraform"},
		{"auto", "tofu destroy --json -auto-approve", "terraform"},
		{"auto", "/opt/bin/terraform.exe apply -json", "terraform"},
		{"auto", "terraform apply -auto-approve", ""},
		{"auto", "packer build -machine-readable x.pkr.hcl", "packer"},
		{"auto", "packer -machine-readable build x.pkr.hcl", "packer"},
		{"auto", "packer build x.pkr.hcl", ""},
		{"auto", "make -json", ""},
		{"auto", "vagrant up", "vagrant"},
		{"auto", "/usr/bin/vagrant up --machine-readable", "vagrant"},
		{"auto", "vagrant destroy -f", "vagrant"},
		{"off", "terraform apply -json", ""},
		{"off", "vagrant up", ""},
		{"terraform", "./apply.sh", "terraform"},
		{"packer", "./image.sh", "packer"},
		{"vagrant", "./up.sh", "vagrant"},
	} {
		got := ""
		switch chooseParser(tc.mode, strings.Fields(tc.argv), nil).(type) {
		case *terraform:
			got = "terraform"
		case *packer:
			got = "packer"
		case *vagrant:
			got = "vagrant"
		}
		if got != tc.want {
			t.Errorf("--progress %s %s: %q, want %q", tc.mode, tc.argv, got, tc.want)
		}
	}
}

// fakeTool writes an executable called name that prints a fixture and exits
// with code.
func fakeTool(t *testing.T, name, fixtureName string, code int) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", fixtureName))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.WriteFile(out, data, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	script := fmt.Sprintf("#!/bin/sh\ncat '%s'\nexit %d\n", out, code)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { // #nosec G306 -- a test script
		t.Fatal(err)
	}
	return path
}

func TestTerraformRun(t *testing.T) {
	needShell(t)
	tf := fakeTool(t, "terraform", "terraform-apply-fail.jsonl", 1)
	f := &fakeAPI{}
	text := false
	r := runWith(t, f, Options{Slug: "tf", Raw: &text}, nil, tf, "apply", "-auto-approve", "-json")
	if r.code != 1 {
		t.Fatalf("exit %d", r.code)
	}
	if out := r.stdout.String(); strings.Contains(out, `"@message"`) || !strings.Contains(out, "terraform_data.app: Creation errored after 0s\n") {
		t.Errorf("printed %q", out)
	}
	ups := f.sent("updateActivity")
	end := content(ups[len(ups)-1])
	if end["template"] != "generic" || end["progress"] != 0.5 || outcomeOf(end) != "Failed (exit 1)" || end["subtitle"] != "Errored: terraform_data.app" {
		t.Errorf("end %v", end)
	}
	n := f.sent("createNotification")
	if len(n) != 1 {
		t.Fatalf("%d notifications", len(n))
	}
	body := n[0].body["body"].(string)
	if !strings.HasPrefix(body, "Errored: terraform_data.app\nterraform_data.app: local-exec provisioner error: Error running command") || strings.Contains(body, "{") {
		t.Errorf("body %q", body)
	}
	if n[0].body["title"] != "terraform apply: Failed (exit 1)" {
		t.Errorf("title %v", n[0].body["title"])
	}

	// A stdout that is not a terminal gets the JSON as it is, for jq or a
	// file, as --raw has it; the card reads it all the same.
	f = &fakeAPI{}
	r = runWith(t, f, Options{}, nil, tf, "apply", "-auto-approve", "-json")
	if r.stdout.String() != string(fixture(t, "terraform-apply-fail.jsonl")) {
		t.Errorf("piped, printed %q", r.stdout)
	}
	ups = f.sent("updateActivity")
	if end := content(ups[len(ups)-1]); end["subtitle"] != "Errored: terraform_data.app" {
		t.Errorf("--raw end %v", end)
	}

	// A successful apply ends with a full bar.
	tf = fakeTool(t, "tofu", "tofu-apply.jsonl", 0)
	f = &fakeAPI{}
	runWith(t, f, Options{}, nil, tf, "apply", "-auto-approve", "-json")
	ups = f.sent("updateActivity")
	if end := content(ups[len(ups)-1]); end["template"] != "generic" || end["progress"] != float64(1) || end["subtitle"] != "3 of 3 resources" || !strings.HasPrefix(end["state"].(string), "Done in ") {
		t.Errorf("tofu end %v", end)
	}

	// --progress off: the JSON goes through, the card is the plain one.
	f = &fakeAPI{}
	r = runWith(t, f, Options{Progress: "off"}, nil, tf, "apply", "-auto-approve", "-json")
	ups = f.sent("updateActivity")
	if r.stdout.String() != string(fixture(t, "tofu-apply.jsonl")) || content(ups[len(ups)-1])["template"] != "countdown" {
		t.Errorf("--progress off: %v", content(ups[len(ups)-1]))
	}

	// A plan applies nothing, so it never shows a bar, full or empty.
	for _, tool := range []string{"terraform", "tofu"} {
		tf = fakeTool(t, tool, tool+"-plan.jsonl", 0)
		f = &fakeAPI{}
		runWith(t, f, Options{}, nil, tf, "plan", "-json")
		for _, u := range f.sent("updateActivity") {
			if c := content(u); c["template"] != "countdown" || c["progress"] != nil {
				t.Errorf("%s plan: update %v", tool, c)
			}
		}
		ups = f.sent("updateActivity")
		if end := content(ups[len(ups)-1]); end["state"] != "Done" || end["subtitle"] != "Plan: 2 to add, 0 to change, 0 to destroy." {
			t.Errorf("%s plan: end %v", tool, end)
		}
	}
}

func TestPackerRun(t *testing.T) {
	needShell(t)
	pk := fakeTool(t, "packer", "packer-build-fail.csv", 1)
	f := &fakeAPI{}
	text := false
	r := runWith(t, f, Options{Raw: &text}, nil, pk, "build", "-machine-readable", "build.pkr.hcl")
	if r.code != 1 || strings.Contains(r.stdout.String(), ",ui,") {
		t.Fatalf("exit %d printed %q", r.code, r.stdout)
	}
	ups := f.sent("updateActivity")
	end := content(ups[len(ups)-1])
	if end["template"] != "generic" || !strings.HasPrefix(end["subtitle"].(string), "Failed build image.null.base: Script exited") {
		t.Errorf("end %v", end)
	}
}
