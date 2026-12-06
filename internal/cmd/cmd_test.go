package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type call struct {
	Method      string
	Path        string
	Query       string
	ContentType string
	Auth        string
	Body        map[string]any
}

// fakeAPI records requests and answers from a per-route handler.
type fakeAPI struct {
	mu     sync.Mutex
	calls  []call
	routes map[string]func(c call) (int, string)
}

func (f *fakeAPI) handle(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	c := call{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, ContentType: r.Header.Get("Content-Type"), Auth: r.Header.Get("Authorization")}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &c.Body)
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	h := f.routes[r.Method+" "+c.Path]
	f.mu.Unlock()
	if h == nil {
		w.WriteHeader(404)
		io.WriteString(w, `{"status":404,"code":"not_found","detail":"no route in fake"}`)
		return
	}
	status, body := h(c)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func (f *fakeAPI) reply(route string, status int, body string) {
	f.routes[route] = func(call) (int, string) { return status, body }
}

type clock struct{ t time.Time }

func newFake(t *testing.T) (*fakeAPI, *httptest.Server) {
	t.Helper()
	f := &fakeAPI{routes: map[string]func(call) (int, string){}}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	t.Setenv("PUSHWARD_CONFIG_DIR", t.TempDir())
	t.Setenv("PUSHWARD_API_TOKEN", "hlk_test")
	t.Setenv("PUSHWARD_ORG_API_TOKEN", "")
	t.Setenv("PUSHWARD_API_URL", srv.URL)
	// The tests may run inside a Rex pane or a cmux surface.
	for _, k := range []string{"REX_BLOCK", "CMUX_SURFACE_ID"} {
		t.Setenv(k, "")
	}
	return f, srv
}

type result struct {
	stdout, stderr string
	code           int
	app            *App
	sleeps         []time.Duration
}

// testNow is where runCLI's clock starts.
var testNow = time.Date(2026, 9, 29, 12, 0, 0, 0, time.UTC)

func runCLI(t *testing.T, srv *httptest.Server, env map[string]string, stdin string, argv ...string) result {
	t.Helper()
	return runApp(t, srv, env, stdin, nil, argv...)
}

// runWith is runCLI with the App changed by adjust before it runs: a
// terminal on stdout, a context the test cancels, another transport.
func runWith(t *testing.T, srv *httptest.Server, adjust func(*App), argv ...string) result {
	t.Helper()
	return runApp(t, srv, nil, "", adjust, argv...)
}

func runApp(t *testing.T, srv *httptest.Server, env map[string]string, stdin string, adjust func(*App), argv ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	clk := &clock{t: testNow}
	var sleeps []time.Duration
	a := &App{
		Version: "test", Commit: "c", Date: "d",
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb,
		HTTP: srv.Client(),
		Now:  func() time.Time { return clk.t },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			clk.t = clk.t.Add(d)
			return nil
		},
		Getenv: func(k string) string {
			if v, ok := env[k]; ok {
				return v
			}
			return os.Getenv(k)
		},
	}
	if adjust != nil {
		adjust(a)
	}
	code := Execute(a, argv)
	return result{out.String(), errb.String(), code, a, sleeps}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNotifyBody(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":7,"delivery":"all","answerable":false}`)
	r := runCLI(t, srv, nil, "line one\nline two\n",
		"notify", "--title", "Build", "--body", "-", "--level", "time-sensitive",
		"--action", "ok=OK", "--meta", "run=12", "--image", "https://x/y.png", "--no-push",
		"-F", "volume=0.5", "-f", "source=ci")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	got := mustJSON(t, f.calls[0].Body)
	want := `{"actions":[{"id":"ok","title":"OK"}],"body":"line one\nline two","level":"time-sensitive","media":{"type":"image","url":"https://x/y.png"},"metadata":{"run":"12"},"push":false,"source":"ci","title":"Build","volume":0.5}`
	if got != want {
		t.Errorf("body\n got  %s\n want %s", got, want)
	}
	if f.calls[0].Auth != "Bearer hlk_test" {
		t.Errorf("auth %q", f.calls[0].Auth)
	}
	if strings.TrimSpace(r.stdout) != `{"id":7,"delivery":"all","answerable":false}` {
		t.Errorf("piped output should be the raw response, got %q", r.stdout)
	}
}

func TestNotifyWarnsOnPartialDelivery(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":7,"delivery":"none","reason":"no_apns_token"}`)
	r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b")
	if r.code != 0 || !strings.Contains(r.stderr, "delivery none (no_apns_token)") {
		t.Errorf("exit %d stderr %q", r.code, r.stderr)
	}
}

func TestNotifyWaitsForAnswer(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":9,"answerable":true,"delivery":"all"}`)
	polls := 0
	f.routes["GET /notifications/answers/9"] = func(c call) (int, string) {
		polls++
		if c.Query != "wait=25" {
			t.Errorf("poll query %q", c.Query)
		}
		if polls < 3 {
			return 200, `{"notification_id":9,"status":"pending"}`
		}
		return 200, `{"notification_id":9,"status":"answered","action_id":"deploy"}`
	}
	r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--action", "deploy=Deploy", "--wait", "10m", "--jq", ".action_id")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "deploy" {
		t.Fatalf("exit %d out %q err %q", r.code, r.stdout, r.stderr)
	}
	if polls != 3 {
		t.Errorf("answered after %d polls, want 3", polls)
	}
}

// --wait rides out a server that is down for longer than one call retries.
func TestNotifyWaitRetriesOutage(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":9,"answerable":true,"delivery":"all"}`)
	polls := 0
	f.routes["GET /notifications/answers/9"] = func(call) (int, string) {
		polls++
		// The client tries a GET five times before poll sees the error.
		if polls <= 10 {
			return 502, "bad gateway"
		}
		return 200, `{"notification_id":9,"status":"answered","action_id":"deploy"}`
	}
	r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--action", "deploy=Deploy", "--wait", "10m", "--jq", ".action_id")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "deploy" {
		t.Fatalf("exit %d out %q err %q", r.code, r.stdout, r.stderr)
	}
	if polls != 11 || strings.Count(r.stderr, "retrying in") != 2 {
		t.Errorf("%d polls, stderr %q", polls, r.stderr)
	}

	// Past the deadline the outage is the result.
	polls = 0
	f.routes["GET /notifications/answers/9"] = func(call) (int, string) { polls++; return 502, "bad gateway" }
	r = runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--action", "deploy=Deploy", "--wait", "1m")
	if r.code == 0 || r.code == ExitWaitTimeout || !strings.Contains(r.stderr, "502") {
		t.Errorf("exit %d stderr %q", r.code, r.stderr)
	}
}

// --wait also rides out a network that is down: refused connections and
// long-poll attempts that time out, for longer than one call retries.
func TestNotifyWaitRetriesNetworkDrop(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":9,"answerable":true,"delivery":"all"}`)
	polls := 0
	f.routes["GET /notifications/answers/9"] = func(call) (int, string) {
		polls++
		return 200, `{"notification_id":9,"status":"answered","action_id":"deploy"}`
	}
	var mu sync.Mutex
	dropped := 0
	r := runWith(t, srv, func(a *App) {
		next := srv.Client().Transport
		a.HTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			// The client tries a GET five times before poll sees the error.
			if !req.URL.Query().Has("wait") || dropped >= 10 {
				return next.RoundTrip(req)
			}
			dropped++
			if dropped%2 == 0 {
				return nil, context.DeadlineExceeded
			}
			return nil, errors.New("connection refused")
		})}
	}, "notify", "--title", "a", "--body", "b", "--action", "deploy=Deploy", "--wait", "30m", "--jq", ".action_id")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "deploy" {
		t.Fatalf("exit %d out %q err %q", r.code, r.stdout, r.stderr)
	}
	if polls != 1 || strings.Count(r.stderr, "retrying in") != 2 || !strings.Contains(r.stderr, "connection refused") {
		t.Errorf("%d polls, stderr %q", polls, r.stderr)
	}
}

func TestNotifyWaitTimesOut(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":9,"answerable":true}`)
	f.reply("GET /notifications/answers/9", 200, `{"notification_id":9,"status":"pending"}`)
	r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--action", "x=X", "--wait", "1m")
	if r.code != ExitWaitTimeout {
		t.Errorf("exit %d, want %d (%s)", r.code, ExitWaitTimeout, r.stderr)
	}
}

func TestNotifyWaitNeedsAnswerable(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":9,"answerable":false}`)
	// No action at all: refused before anything is pushed.
	r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--wait", "1m")
	if r.code != ExitUsage || len(f.calls) != 0 {
		t.Errorf("exit %d after %d calls", r.code, len(f.calls))
	}
	// Only url actions: the server says it cannot be answered.
	r = runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--wait", "1m", "-F", "actions[0].url=https://x")
	if r.code != ExitUsage || len(f.calls) != 1 {
		t.Errorf("exit %d after %d calls", r.code, len(f.calls))
	}
}

func TestNotifySnooze(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":7}`)
	f.reply("POST /notifications/scheduled", 201, `{"id":"3","send_at":"2026-09-29T14:00:00Z"}`)
	for _, argv := range [][]string{
		{"notify", "--title", "a", "--body", "b", "--snooze", "15m, 1h"},
		{"notify", "--title", "a", "--body", "b", "--snooze", "15,60"},
		{"schedule", "create", "--in", "2h", "--title", "a", "--body", "b", "--snooze", "15m,1h"},
	} {
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", argv...)
		if r.code != 0 || len(f.calls) != n+1 {
			t.Fatalf("%v: exit %d (%s)", argv, r.code, r.stderr)
		}
		if got := mustJSON(t, f.calls[n].Body["snooze"]); got != "[15,60]" {
			t.Errorf("%v: snooze %s", argv, got)
		}
	}
	for _, argv := range [][]string{
		{"notify", "--title", "a", "--body", "b", "--snooze", "90s"},
		{"notify", "--title", "a", "--body", "b", "--snooze", "0"},
		{"notify", "--title", "a", "--body", "b", "--snooze", "15,"},
		{"notify", "--title", "a", "--body", "b", "--snooze", "15", "--ack"},
		// Any --ack-* flag asks for the acknowledgement too.
		{"notify", "--title", "a", "--body", "b", "--snooze", "15", "--ack-repeat", "2m"},
		{"schedule", "create", "--in", "2h", "--title", "a", "--body", "b", "--snooze", "15", "--ack"},
		{"schedule", "create", "--in", "2h", "--title", "a", "--body", "b", "--snooze", "15", "--ack-expire", "30m"},
	} {
		n := len(f.calls)
		if r := runCLI(t, srv, nil, "", argv...); r.code != ExitUsage || len(f.calls) != n {
			t.Errorf("%v: exit %d after %d calls, want a usage error before sending", argv, r.code, len(f.calls)-n)
		}
	}
}

func TestNotifyOpenURLOnTap(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":7}`)
	f.reply("POST /notifications/scheduled", 201, `{"id":"3","send_at":"2026-09-29T14:00:00Z"}`)
	for _, tc := range []struct {
		argv []string
		want any
	}{
		{[]string{"notify", "--title", "a", "--body", "b", "--url", "https://x", "--open-url-on-tap", "true"}, true},
		// false is sent as given, not dropped.
		{[]string{"notify", "--title", "a", "--body", "b", "--url", "https://x", "--open-url-on-tap", "false"}, false},
		{[]string{"notify", "--title", "a", "--body", "b", "--url", "https://x"}, nil},
		{[]string{"schedule", "create", "--in", "2h", "--title", "a", "--body", "b", "--url", "https://x", "--open-url-on-tap", "true"}, true},
	} {
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", tc.argv...)
		if r.code != 0 || len(f.calls) != n+1 {
			t.Fatalf("%v: exit %d (%s)", tc.argv, r.code, r.stderr)
		}
		if got, ok := f.calls[n].Body["open_url_on_tap"]; got != tc.want || ok != (tc.want != nil) {
			t.Errorf("%v: open_url_on_tap %v (set %v)", tc.argv, got, ok)
		}
	}
	// Without a url it is refused before sending, also when a key would seal
	// the text and hide from the server that the url is missing.
	for _, key := range []string{"", testE2EKey} {
		t.Setenv("PUSHWARD_E2E_KEY", key)
		for _, argv := range [][]string{
			{"notify", "--title", "a", "--body", "b", "--open-url-on-tap", "true"},
			{"notify", "--title", "a", "--body", "b", "-F", "open_url_on_tap=true"},
			{"schedule", "create", "--in", "2h", "--title", "a", "--body", "b", "--open-url-on-tap", "true"},
		} {
			n := len(f.calls)
			if r := runCLI(t, srv, nil, "", argv...); r.code != ExitUsage || len(f.calls) != n || !strings.Contains(r.stderr, "--open-url-on-tap needs --url") {
				t.Errorf("key %q %v: exit %d after %d calls (%s), want a usage error before sending", key, argv, r.code, len(f.calls)-n, r.stderr)
			}
		}
	}
	// A ready-made envelope may hold the url.
	n := len(f.calls)
	if r := runCLI(t, srv, nil, "", "notify", "-f", "encrypted="+vectorEnvelope(t), "--open-url-on-tap", "true"); r.code != 0 || len(f.calls) != n+1 || f.calls[n].Body["open_url_on_tap"] != true {
		t.Errorf("envelope: exit %d (%s)", r.code, r.stderr)
	}
}

// A | in --action is part of the title, with no escapes, and
// --action-description puts the line under a button; --step, --step-count and
// --step-group place the notification in a form. On notify and schedule
// create alike. An approval card's --option keeps a | in its title too.
func TestNotifyStepsAndDescriptions(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":7}`)
	f.reply("POST /notifications/scheduled", 201, `{"id":"3","send_at":"2026-09-29T14:00:00Z"}`)
	long := strings.Repeat("\u00e9", maxActionDescription)
	for _, base := range [][]string{
		{"notify", "--title", "a", "--body", "b"},
		{"schedule", "create", "--in", "2h", "--title", "a", "--body", "b"},
	} {
		argv := append(slices.Clone(base), "--action", "beta=Beta|Testers only", "--action", `ab=A\|B test`, "--action", "x=|y",
			"--action", "all=Everyone", "--action", "none=None",
			"--action-description", "all=Every user | at once", "--action-description", "none=", "--action-description", "ab="+long,
			"--step", "1", "--step-count", "2", "--step-group", "release-7f3a")
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", argv...)
		if r.code != 0 || len(f.calls) != n+1 {
			t.Fatalf("%v: exit %d (%s)", argv, r.code, r.stderr)
		}
		b := f.calls[n].Body
		want := `[{"id":"beta","title":"Beta|Testers only"},{"description":"` + long + `","id":"ab","title":"A\\|B test"},{"id":"x","title":"|y"},` +
			`{"description":"Every user | at once","id":"all","title":"Everyone"},{"id":"none","title":"None"}]`
		if got := mustJSON(t, b["actions"]); got != want {
			t.Errorf("%v: actions %s", base[0], got)
		}
		if b["step"] != float64(1) || b["step_count"] != float64(2) || b["step_group"] != "release-7f3a" {
			t.Errorf("%v: step %v of %v in %v", base[0], b["step"], b["step_count"], b["step_group"])
		}

		for _, bad := range [][]string{
			{"--action", "go=Go", "--action-description", "stop=Halt"},
			{"--action-description", "go=Deploy"},
			{"--action", "go=Go", "--action-description", "go=" + long + "x"},
			{"--action", "go=Go", "--action-description", "go"},
		} {
			n := len(f.calls)
			if r := runCLI(t, srv, nil, "", append(slices.Clone(base), bad...)...); r.code != ExitUsage || len(f.calls) != n {
				t.Errorf("%v %v: exit %d after %d calls (%s), want a usage error before sending", base[0], bad, r.code, len(f.calls)-n, r.stderr)
			}
		}
	}
	n := len(f.calls)
	if r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--step", "first"); r.code != ExitUsage || len(f.calls) != n {
		t.Errorf("--step first: exit %d after %d calls, want a usage error before sending", r.code, len(f.calls)-n)
	}

	f.reply("PATCH /activities/rel", 200, `{"slug":"rel","state":"ongoing"}`)
	r := runCLI(t, srv, nil, "", "activity", "update", "rel", "--template", "approval", "--option", "ship=Ship|now", "--option", "hold=Hold")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := mustJSON(t, f.calls[len(f.calls)-1].Body); got != `{"content":{"options":[{"id":"ship","title":"Ship|now"},{"id":"hold","title":"Hold"}],"template":"approval"}}` {
		t.Errorf("patch body %s", got)
	}
}

func TestParseMinutes(t *testing.T) {
	for raw, want := range map[string]int64{
		"15": 15, "15m": 15, "1h30m": 90, "2h": 120, "1d": 1440, "7d": 10080,
		"1m0.4s": 0, "90s": 0, "30s": 0, "0": 0, "0m": 0, "0d": 0, "-5": 0, "-5m": 0, "": 0, "soon": 0,
		// Too long for an int64 of minutes, or of seconds on the way there.
		"106751991167301d":     0,
		"99999999999999999999": 0,
		"9999999999999999999d": 0,
		"9999999999999h":       0,
	} {
		got, err := parseMinutes(raw)
		switch {
		case want == 0 && err == nil:
			t.Errorf("%q: got %d, want an error", raw, got)
		case want != 0 && (err != nil || got != want):
			t.Errorf("%q: got %d %v, want %d", raw, got, err, want)
		}
	}
	// The largest day count that fits still parses.
	if got, err := parseMinutes("106751991167300d"); err != nil || got != 106751991167300*1440 {
		t.Errorf("106751991167300d: %d %v", got, err)
	}
}

func TestJQCheckedBeforeRequest(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications", 201, `{"id":1}`)
	r := runCLI(t, srv, nil, "", "notify", "--title", "a", "--body", "b", "--jq", ".id |")
	if r.code == 0 || len(f.calls) != 0 {
		t.Errorf("bad --jq sent the notification anyway: exit %d, %d calls", r.code, len(f.calls))
	}
}

func TestEmptyUpdateRefused(t *testing.T) {
	f, srv := newFake(t)
	for _, argv := range [][]string{{"activity", "update", "a"}, {"widget", "update", "w"}} {
		if r := runCLI(t, srv, nil, "", argv...); r.code != ExitUsage {
			t.Errorf("%v: exit %d", argv, r.code)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("empty updates reached the API: %+v", f.calls)
	}
}

func TestActivityStart(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /activities", 201, `{"slug":"deploy","state":"ended"}`)
	f.reply("PATCH /activities/deploy", 200, `{"slug":"deploy","state":"ongoing"}`)
	r := runCLI(t, srv, nil, "", "activity", "start", "deploy", "--name", "Deploy", "--stale-ttl", "6h",
		"--text", "Building", "--step", "1/3", "--step-labels", "Build,Test,Ship", "--eta", "20m")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := mustJSON(t, f.calls[0].Body); got != `{"name":"Deploy","slug":"deploy","stale_ttl":21600}` {
		t.Errorf("create body %s", got)
	}
	eta := testNow.Add(20 * time.Minute).Unix()
	want := `{"content":{"current_step":1,"end_date":` + jsonInt(eta) + `,"state":"Building","step_labels":["Build","Test","Ship"],"template":"generic","total_steps":3},"state":"ongoing"}`
	if got := mustJSON(t, f.calls[1].Body); got != want {
		t.Errorf("patch body\n got  %s\n want %s", got, want)
	}
	if f.calls[1].ContentType != "application/merge-patch+json" {
		t.Errorf("content type %s", f.calls[1].ContentType)
	}
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestActivityTimerFields(t *testing.T) {
	f, srv := newFake(t)
	f.reply("PATCH /activities/nap", 200, `{"slug":"nap","state":"ongoing"}`)
	r := runCLI(t, srv, nil, "", "activity", "update", "nap", "--template", "timer",
		"--direction", "up", "--goal", "1h30m", "--show-ruler", "false", "--paused", "true")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := `{"content":{"direction":"up","goal":5400,"paused":true,"show_ruler":false,"template":"timer"}}`
	if got := mustJSON(t, f.calls[0].Body); got != want {
		t.Errorf("patch body\n got  %s\n want %s", got, want)
	}

	// Anything but true or false is refused before a request goes out.
	if r := runCLI(t, srv, nil, "", "activity", "update", "nap", "--paused", "yes"); r.code != ExitUsage {
		t.Errorf("--paused yes: exit %d", r.code)
	}
	if len(f.calls) != 1 {
		t.Errorf("a bad --paused reached the API: %+v", f.calls[1:])
	}
}

func TestActivityCompactTrailingFields(t *testing.T) {
	f, srv := newFake(t)
	f.reply("PATCH /activities/flight", 200, `{"slug":"flight","state":"ongoing"}`)
	r := runCLI(t, srv, nil, "", "activity", "update", "flight", "--compact-label", "A359",
		"--compact-trailing-icon", "airplane.departure", "--compact-trailing-label", "GA")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := `{"content":{"compact_label":"A359","compact_trailing_icon":"airplane.departure","compact_trailing_label":"GA"}}`
	if got := mustJSON(t, f.calls[0].Body); got != want {
		t.Errorf("patch body\n got  %s\n want %s", got, want)
	}

	// An empty value goes out as "" and hands the slot back to the template.
	if r := runCLI(t, srv, nil, "", "activity", "update", "flight", "--compact-trailing-label", ""); r.code != 0 {
		t.Fatalf("clear: exit %d: %s", r.code, r.stderr)
	}
	if got, want := mustJSON(t, f.calls[1].Body), `{"content":{"compact_trailing_label":""}}`; got != want {
		t.Errorf("clear body\n got  %s\n want %s", got, want)
	}
}

func TestActivityEndSuccessTwoPhase(t *testing.T) {
	f, srv := newFake(t)
	f.reply("GET /activities/build", 200, `{"slug":"build","state":"ongoing","content":{"template":"steps","total_steps":4,"current_step":2,"live_progress":true}}`)
	f.reply("PATCH /activities/build", 200, `{"slug":"build","state":"ended"}`)
	r := runCLI(t, srv, nil, "", "activity", "end", "build", "--status", "success", "--dismiss-after", "10m")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if len(f.calls) != 3 {
		t.Fatalf("calls %d", len(f.calls))
	}
	first := `{"content":{"accent_color":"green","current_step":4,"icon":"checkmark.circle.fill","live_progress":null,"progress":1,"remaining_time":null,"state":"Success","template":"steps"},"state":"ongoing"}`
	if got := mustJSON(t, f.calls[1].Body); got != first {
		t.Errorf("final frame\n got  %s\n want %s", got, first)
	}
	if got := mustJSON(t, f.calls[2].Body); got != `{"dismissal_ttl":600,"state":"ended"}` {
		t.Errorf("end body %s", got)
	}
	if len(r.sleeps) != 1 || r.sleeps[0] != 4*time.Second {
		t.Errorf("display time %v", r.sleeps)
	}
}

func TestActivityEndApprovalKeepsQuestion(t *testing.T) {
	f, srv := newFake(t)
	f.reply("GET /activities/ask", 200, `{"slug":"ask","state":"ongoing","content":{"template":"approval","state":"Ship it?","icon":"questionmark"}}`)
	f.reply("PATCH /activities/ask", 200, `{"slug":"ask","state":"ended"}`)
	r := runCLI(t, srv, nil, "", "activity", "end", "ask", "--status", "failure")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	// Nothing about the card changes, so it ends in one patch.
	if len(f.calls) != 2 || mustJSON(t, f.calls[1].Body) != `{"state":"ended"}` {
		t.Errorf("calls %+v", f.calls)
	}
}

func TestActivityEndUnchangedFrameIsOnePatch(t *testing.T) {
	f, srv := newFake(t)
	// Already showing the failure; only the progress animation is left to stop.
	f.reply("GET /activities/a", 200, `{"slug":"a","state":"ongoing","content":{"template":"generic","state":"Failed","icon":"xmark.circle.fill","accent_color":"red","live_progress":true}}`)
	f.reply("PATCH /activities/a", 200, `{"slug":"a","state":"ended"}`)
	r := runCLI(t, srv, nil, "", "activity", "end", "a", "--status", "failure")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := `{"content":{"accent_color":"red","icon":"xmark.circle.fill","live_progress":null,"remaining_time":null,"state":"Failed","template":"generic"},"state":"ended"}`
	if len(f.calls) != 2 || mustJSON(t, f.calls[1].Body) != want || len(r.sleeps) != 0 {
		t.Errorf("calls %d sleeps %v body %s", len(f.calls), r.sleeps, mustJSON(t, f.calls[len(f.calls)-1].Body))
	}
}

func TestActivityEndNoDisplayTime(t *testing.T) {
	f, srv := newFake(t)
	f.reply("GET /activities/a", 200, `{"slug":"a","state":"ongoing","content":{"template":"generic","state":"Working"}}`)
	f.reply("PATCH /activities/a", 200, `{"slug":"a","state":"ended"}`)
	r := runCLI(t, srv, nil, "", "activity", "end", "a", "--status", "cancelled", "--display-time", "0", "--text", "Stopped")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	want := `{"content":{"accent_color":"#8E8E93","icon":"stop.circle.fill","state":"Stopped","template":"generic"},"state":"ended"}`
	if len(f.calls) != 2 || mustJSON(t, f.calls[1].Body) != want {
		t.Errorf("got %s", mustJSON(t, f.calls[len(f.calls)-1].Body))
	}
}

func TestActivityEndChecklist(t *testing.T) {
	f, srv := newFake(t)
	f.reply("GET /activities/shop", 200, `{"slug":"shop","state":"ongoing","content":{"template":"checklist","state":"1 of 2","progress":0.5,"icon":"cart","items":[{"id":"milk","label":"Milk","checked":true},{"id":"eggs","label":"Eggs","checked":false}]}}`)
	f.reply("PATCH /activities/shop", 200, `{"slug":"shop","state":"ended"}`)
	// The server writes "1 of 2" over any state, so none goes out, and an
	// icon and a colour alone end in the same patch rather than a held frame.
	r := runCLI(t, srv, nil, "", "activity", "end", "shop", "--status", "success", "--text", "Done")
	want := `{"content":{"accent_color":"green","icon":"checkmark.circle.fill","template":"checklist"},"state":"ended"}`
	if r.code != 0 || len(f.calls) != 2 || mustJSON(t, f.calls[1].Body) != want || len(r.sleeps) != 0 {
		t.Errorf("exit %d calls %d sleeps %v body %s", r.code, len(f.calls), r.sleeps, mustJSON(t, f.calls[len(f.calls)-1].Body))
	}

	r = runCLI(t, srv, nil, "", "activity", "end", "shop")
	if r.code != 0 || mustJSON(t, f.calls[len(f.calls)-1].Body) != `{"state":"ended"}` {
		t.Errorf("no status: exit %d body %s", r.code, mustJSON(t, f.calls[len(f.calls)-1].Body))
	}
}

// The server writes a queue's count and a code card's code as their state
// too, so they end like a checklist. A code card with a deadline stores the
// server's live_progress, whose null the server takes on that template.
func TestActivityEndServerText(t *testing.T) {
	for name, tc := range map[string]struct{ stored, want string }{
		"queue": {
			`{"template":"queue","state":"1 of 2","rows":[{"label":"api","status":"done"},{"label":"web"}]}`,
			`{"accent_color":"green","icon":"checkmark.circle.fill","template":"queue"}`,
		},
		"code": {
			`{"template":"code","code":"WDJB-MJHT","state":"WDJB-MJHT"}`,
			`{"accent_color":"green","icon":"checkmark.circle.fill","template":"code"}`,
		},
		"code with a deadline": {
			`{"template":"code","code":"WDJB-MJHT","state":"WDJB-MJHT","progress":0,"start_date":1789999100,"end_date":1790000000,"live_progress":true}`,
			`{"accent_color":"green","icon":"checkmark.circle.fill","live_progress":null,"remaining_time":null,"template":"code"}`,
		},
	} {
		f, srv := newFake(t)
		f.reply("GET /activities/a", 200, `{"slug":"a","state":"ongoing","content":`+tc.stored+`}`)
		f.reply("PATCH /activities/a", 200, `{"slug":"a","state":"ended"}`)
		r := runCLI(t, srv, nil, "", "activity", "end", "a", "--status", "success", "--text", "Done")
		want := `{"content":` + tc.want + `,"state":"ended"}`
		if r.code != 0 || len(f.calls) != 2 || mustJSON(t, f.calls[1].Body) != want || len(r.sleeps) != 0 {
			t.Errorf("%s: exit %d calls %d sleeps %v body %s", name, r.code, len(f.calls), r.sleeps, mustJSON(t, f.calls[len(f.calls)-1].Body))
		}
	}
}

func TestActivityEndMissing(t *testing.T) {
	_, srv := newFake(t)
	r := runCLI(t, srv, nil, "", "activity", "end", "gone")
	if r.code != ExitNotFound {
		t.Errorf("exit %d", r.code)
	}
	r = runCLI(t, srv, nil, "", "activity", "end", "gone", "--ignore-missing")
	if r.code != 0 || !strings.Contains(r.stderr, "does not exist") {
		t.Errorf("exit %d stderr %q", r.code, r.stderr)
	}
}

func TestActivityWait(t *testing.T) {
	f, srv := newFake(t)
	n := 0
	f.routes["GET /activities/rel"] = func(call) (int, string) {
		n++
		if n == 1 {
			return 200, `{"slug":"rel","state":"ongoing","content":{"template":"approval"}}`
		}
		return 200, `{"slug":"rel","state":"ongoing","content":{"template":"approval","answer":{"option":"ship","by":"user"}}}`
	}
	r := runCLI(t, srv, nil, "", "activity", "wait", "rel", "--jq", ".content.answer.option")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "ship" {
		t.Errorf("exit %d out %q err %q", r.code, r.stdout, r.stderr)
	}

	// Already answered: the first read settles it, no long-poll follows.
	before := len(f.calls)
	r = runCLI(t, srv, nil, "", "activity", "wait", "rel", "--jq", ".content.answer.option")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "ship" || len(f.calls) != before+1 {
		t.Errorf("answered: exit %d out %q after %d calls", r.code, r.stdout, len(f.calls)-before)
	}
	if r := runCLI(t, srv, nil, "", "activity", "wait", "rel", "--checked", "x"); r.code != ExitUsage {
		t.Errorf("--checked on approval: exit %d (%s)", r.code, r.stderr)
	}

	f.reply("GET /activities/rel", 200, `{"slug":"rel","state":"ongoing","content":{"template":"approval"}}`)
	if r := runCLI(t, srv, nil, "", "activity", "wait", "rel", "--timeout", "1m"); r.code != ExitWaitTimeout {
		t.Errorf("unanswered: exit %d (%s)", r.code, r.stderr)
	}
	f.reply("GET /activities/rel", 200, `{"slug":"rel","state":"ended","content":{"template":"approval"}}`)
	if r := runCLI(t, srv, nil, "", "activity", "wait", "rel"); r.code != ExitError || !strings.Contains(r.stderr, "no recorded answer") {
		t.Errorf("ended unanswered: exit %d (%s)", r.code, r.stderr)
	}

	for _, tmpl := range []string{"generic", "code", "queue"} {
		f.reply("GET /activities/rel", 200, `{"slug":"rel","state":"ongoing","content":{"template":"`+tmpl+`"}}`)
		before = len(f.calls)
		r = runCLI(t, srv, nil, "", "activity", "wait", "rel")
		if r.code != ExitError || !strings.Contains(r.stderr, `activity rel is template "`+tmpl+`", not approval or checklist`) || len(f.calls) != before+1 {
			t.Errorf("%s: exit %d after %d calls (%s)", tmpl, r.code, len(f.calls)-before, r.stderr)
		}
	}
}

func TestActivityWaitChecklist(t *testing.T) {
	const (
		open    = `{"slug":"shop","state":"ongoing","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":false},{"id":"eggs","label":"Eggs"}]}}`
		ticked  = `{"slug":"shop","state":"ongoing","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":true},{"id":"eggs","label":"Eggs","checked":false}]}}`
		ended   = `{"slug":"shop","state":"ended","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":false},{"id":"eggs","label":"Eggs","checked":false}]}}`
		allDone = `{"slug":"shop","state":"ongoing","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":true},{"id":"eggs","label":"Eggs","checked":true}]}}`
	)
	endedDone := strings.Replace(allDone, "ongoing", "ended", 1)
	jq := `.state + ":" + ([.content.items[] | select(.checked) | .id] | join(","))`
	for _, tc := range []struct {
		name    string
		args    []string
		replies []string // the last one repeats
		code    int
		calls   int
		out     string
	}{
		{"tick", nil, []string{open, open, ticked}, 0, 3, "ongoing:milk"},
		{"untick", nil, []string{ticked, ticked, open}, 0, 3, "ongoing:"},
		{"ended", nil, []string{open, ended}, 0, 2, "ended:"},
		{"timed out", nil, []string{open}, ExitWaitTimeout, 0, "ongoing:"},
		{"all checked waits for the end", nil, []string{allDone, allDone, endedDone}, 0, 3, "ended:milk,eggs"},
		{"already ended", nil, []string{ended}, 0, 1, "ended:"},
		{"ticked since last seen", []string{"--checked", "milk"}, []string{allDone}, 0, 1, "ongoing:milk,eggs"},
		{"none seen", []string{"--checked", ""}, []string{ticked}, 0, 1, "ongoing:milk"},
		{"as last seen", []string{"--checked", "eggs,milk"}, []string{allDone, endedDone}, 0, 2, "ended:milk,eggs"},
		{"as last seen, spaced", []string{"--checked", "eggs, milk,"}, []string{allDone, endedDone}, 0, 2, "ended:milk,eggs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newFake(t)
			f.routes["GET /activities/shop"] = func(call) (int, string) {
				n := min(len(f.calls), len(tc.replies)) - 1
				return 200, tc.replies[n]
			}
			r := runCLI(t, srv, nil, "", append([]string{"activity", "wait", "shop", "--timeout", "1m", "--jq", jq}, tc.args...)...)
			if r.code != tc.code || strings.TrimSpace(r.stdout) != tc.out {
				t.Errorf("exit %d out %q err %q", r.code, r.stdout, r.stderr)
			}
			if tc.calls > 0 && len(f.calls) != tc.calls {
				t.Errorf("%d calls, want %d", len(f.calls), tc.calls)
			}
			// The first read takes the items as they are; only the polls after it wait.
			if f.calls[0].Query != "" || len(f.calls) > 1 && f.calls[1].Query != "wait=25" {
				t.Errorf("queries %q, %q", f.calls[0].Query, f.calls[min(1, len(f.calls)-1)].Query)
			}
		})
	}

	// A list turned into another template mid-wait stops the wait and prints what it became.
	replies := []string{open, `{"slug":"shop","state":"ongoing","content":{"template":"generic"}}`}
	f, srv := newFake(t)
	f.routes["GET /activities/shop"] = func(call) (int, string) {
		return 200, replies[min(len(f.calls), len(replies))-1]
	}
	r := runCLI(t, srv, nil, "", "activity", "wait", "shop", "--jq", ".content.template")
	if r.code != ExitError || strings.TrimSpace(r.stdout) != "generic" || !strings.Contains(r.stderr, `template "generic", not checklist`) {
		t.Errorf("template change: exit %d out %q err %q", r.code, r.stdout, r.stderr)
	}

	f, srv = newFake(t)
	f.reply("GET /activities/shop", 200, strings.Replace(ended, "false", "true", 1))
	r = runWith(t, srv, func(a *App) { a.StdoutTTY = true }, "activity", "wait", "shop")
	want := "1/2 checked, ended ID LABEL CHECKED milk Milk true eggs Eggs false"
	if got := strings.Join(strings.Fields(r.stdout), " "); r.code != 0 || got != want {
		t.Errorf("exit %d, terminal output %q, want %q", r.code, got, want)
	}
}

func TestActivityWaitChecklistPreempted(t *testing.T) {
	const (
		preempted = `{"slug":"shop","state":"preempted","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":false}]}}`
		open      = `{"slug":"shop","state":"ongoing","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":false}]}}`
		ticked    = `{"slug":"shop","state":"ongoing","content":{"template":"checklist","items":[{"id":"milk","label":"Milk","checked":true}]}}`
	)
	// The server answers every read on a preempted list at once. At the 2s
	// guard an hour would be about 1,800 reads; 15s keeps it near 240.
	f, srv := newFake(t)
	f.reply("GET /activities/shop", 200, preempted)
	r := runCLI(t, srv, nil, "", "activity", "wait", "shop", "--timeout", "1h")
	if r.code != ExitWaitTimeout {
		t.Fatalf("exit %d (%s)", r.code, r.stderr)
	}
	if n, most := len(f.calls), 2+int(time.Hour/(15*time.Second)); n > most {
		t.Errorf("%d reads in an hour, want at most %d", n, most)
	}
	var slept time.Duration
	for _, d := range r.sleeps {
		slept += d
	}
	if slept != time.Hour {
		t.Errorf("slept %v, want the timeout exactly", slept)
	}

	// Back on screen, it goes back to the long-poll and its 2s guard.
	replies := []string{preempted, preempted, open, ticked}
	f, srv = newFake(t)
	f.routes["GET /activities/shop"] = func(call) (int, string) {
		return 200, replies[min(len(f.calls), len(replies))-1]
	}
	r = runCLI(t, srv, nil, "", "activity", "wait", "shop", "--timeout", "1h")
	if r.code != 0 || !slices.Equal(r.sleeps, []time.Duration{15 * time.Second, 2 * time.Second}) {
		t.Errorf("exit %d sleeps %v (%s)", r.code, r.sleeps, r.stderr)
	}
}

func TestTemplateHelp(t *testing.T) {
	_, srv := newFake(t)
	for _, tc := range []struct {
		argv []string
		want []string
	}{
		{[]string{"activity", "update"}, []string{"checklist, code, queue", "content.code=", "content.qr=", "content.sensitive=", "content.rows=", "content.row_progress=", "content.order=", "content.thresholds=", "at most 4", "1.34.0"}},
		{[]string{"activity", "start"}, []string{"checklist, code, queue", "content.rows=", "content.thresholds="}},
		{[]string{"widget", "update"}, []string{"heatmap", "--segments", "2 to 10", "--check", "label=severity", "--no-segments", "--no-checks"}},
		{[]string{"widget", "create"}, []string{"--segments", "--check"}},
	} {
		r := runCLI(t, srv, nil, "", append(tc.argv, "--help")...)
		for _, want := range tc.want {
			if r.code != 0 || !strings.Contains(r.stdout, want) {
				t.Errorf("%v --help: exit %d, no %s in %q", tc.argv, r.code, want, r.stdout)
			}
		}
	}
}

func TestActivityListAll(t *testing.T) {
	f, srv := newFake(t)
	f.routes["GET /activities"] = func(c call) (int, string) {
		if strings.Contains(c.Query, "after=p2") {
			return 200, `{"items":[{"slug":"c"}]}`
		}
		return 200, `{"items":[{"slug":"a"},{"slug":"b"}],"next_cursor":"p2"}`
	}
	r := runCLI(t, srv, nil, "", "activity", "list", "--all", "--state", "ongoing", "--jq", "[.items[].slug] | join(\",\")")
	if r.code != 0 || strings.TrimSpace(r.stdout) != "a,b,c" {
		t.Errorf("exit %d out %q err %q", r.code, r.stdout, r.stderr)
	}
	if q := f.calls[0].Query; !strings.Contains(q, "state=ongoing") || !strings.Contains(q, "limit=100") {
		t.Errorf("query %q", q)
	}
}

func TestWidgetUpdateAlwaysSendsContent(t *testing.T) {
	f, srv := newFake(t)
	f.reply("PATCH /widgets/cov", 200, `{"slug":"cov"}`)
	runCLI(t, srv, nil, "", "widget", "update", "cov", "--name", "Coverage")
	if got := mustJSON(t, f.calls[0].Body); got != `{"content":{},"name":"Coverage"}` {
		t.Errorf("body %s", got)
	}
}

// Look settings go out only when their flag is given, so the app's pick
// applies otherwise, and the --no-* flags clear a stored one with null.
func TestWidgetStyle(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /widgets", 201, `{"slug":"cpu"}`)
	f.reply("PATCH /widgets/cpu", 200, `{"slug":"cpu"}`)
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"widget", "create", "cpu", "--template", "status"}, `{"content":{"template":"status"},"name":"cpu","slug":"cpu"}`},
		{[]string{"widget", "create", "cpu", "--template", "gauge", "--style", "classic"}, `{"content":{"style":"classic","template":"gauge"},"name":"cpu","slug":"cpu"}`},
		{
			[]string{"widget", "create", "cpu", "--template", "stat_list", "--style", "bold", "--style-for", "large=standard", "--style-for", "lock_screen=classic", "--density", "comfortable", "--density-for", "small=compact"},
			`{"content":{"density":"comfortable","density_by_size":{"small":"compact"},"style":"bold","style_by_size":{"large":"standard","lock_screen":"classic"},"template":"stat_list"},"name":"cpu","slug":"cpu"}`,
		},
		{[]string{"widget", "update", "cpu", "--value", "3"}, `{"content":{"value":3}}`},
		{[]string{"widget", "update", "cpu", "--style", "bold"}, `{"content":{"style":"bold"}}`},
		{[]string{"widget", "update", "cpu", "--style-for", "small=bold", "--style-for", "small=classic", "--style-for", "medium=standard"}, `{"content":{"style_by_size":{"medium":"standard","small":"classic"}}}`},
		{[]string{"widget", "update", "cpu", "--density", "compact"}, `{"content":{"density":"compact"}}`},
		{[]string{"widget", "update", "cpu", "--density-for", "lock_screen=compact"}, `{"content":{"density_by_size":{"lock_screen":"compact"}}}`},
		{[]string{"widget", "update", "cpu", "--no-style"}, `{"content":{"style":null}}`},
		{[]string{"widget", "update", "cpu", "--no-style-for"}, `{"content":{"style_by_size":null}}`},
		{[]string{"widget", "update", "cpu", "--no-density"}, `{"content":{"density":null}}`},
		{[]string{"widget", "update", "cpu", "--no-density-for", "--template", "gauge"}, `{"content":{"density_by_size":null,"template":"gauge"}}`},
	} {
		n := len(f.calls)
		if r := runCLI(t, srv, nil, "", tc.argv...); r.code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.argv, r.code, r.stderr)
		}
		if got := mustJSON(t, f.calls[n].Body); got != tc.want {
			t.Errorf("%v:\n got  %s\n want %s", tc.argv, got, tc.want)
		}
	}

	for _, argv := range [][]string{
		{"--no-style", "--style", "bold"},
		{"--no-style-for", "--style-for", "small=bold"},
		{"--no-density", "--density", "compact"},
		{"--no-density-for", "--density-for", "small=compact"},
		{"--style-for", "small"},
	} {
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", append([]string{"widget", "update", "cpu"}, argv...)...)
		if r.code != ExitUsage || !strings.Contains(r.stderr, argv[0]) || len(f.calls) != n {
			t.Errorf("%v: exit %d %q, %d calls", argv, r.code, r.stderr, len(f.calls)-n)
		}
	}

	// The help names only the current looks.
	r := runCLI(t, srv, nil, "", "widget", "update", "--help")
	if !strings.Contains(r.stdout, "standard (the default), bold or classic") {
		t.Errorf("help does not name the looks:\n%s", r.stdout)
	}
	for _, old := range []string{"refined", "rethink", "original"} {
		if strings.Contains(r.stdout, old) {
			t.Errorf("help still names %s", old)
		}
	}

	// The CLI does not check look or density names: the server's refusal
	// reaches the user as sent.
	const msg = `style must be one of standard, bold, classic, got "fancy"`
	f.reply("PATCH /widgets/cpu", 422, `{"status":422,"code":"widget.content_invalid","detail":"`+strings.ReplaceAll(msg, `"`, `\"`)+`"}`)
	r = runCLI(t, srv, nil, "", "widget", "update", "cpu", "--style", "fancy")
	if r.code != ExitError || !strings.Contains(r.stderr, "widget.content_invalid: "+msg) {
		t.Errorf("422: exit %d %q", r.code, r.stderr)
	}
}

func TestWidgetSegmentsAndChecks(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /widgets", 201, `{"slug":"w"}`)
	f.reply("PATCH /widgets/w", 200, `{"slug":"w"}`)
	label32 := strings.Repeat("\u00e9", 32) // 32 characters, 64 bytes
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"widget", "create", "w", "--template", "progress", "--value", "0.5", "--segments", "5"}, `{"content":{"segments":5,"template":"progress","value":0.5},"name":"w","slug":"w"}`},
		{[]string{"widget", "update", "w", "--segments", "2"}, `{"content":{"segments":2}}`},
		{[]string{"widget", "update", "w", "--segments", "10"}, `{"content":{"segments":10}}`},
		{
			[]string{"widget", "create", "w", "--template", "status", "--severity", "warning", "--stale-after", "15m", "--check", "Backups=success", "--check", "a=b=warning", "--check", label32 + "=critical"},
			`{"content":{"checks":[{"label":"Backups","severity":"success"},{"label":"a=b","severity":"warning"},{"label":"` + label32 + `","severity":"critical"}],"severity":"warning","template":"status"},"name":"w","slug":"w","stale_after":900}`,
		},
		{[]string{"widget", "update", "w", "--check", "DNS=info"}, `{"content":{"checks":[{"label":"DNS","severity":"info"}]}}`},
		{[]string{"widget", "update", "w", "--template", "value", "--no-segments", "--no-checks"}, `{"content":{"checks":null,"segments":null,"template":"value"}}`},
	} {
		n := len(f.calls)
		if r := runCLI(t, srv, nil, "", tc.argv...); r.code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.argv, r.code, r.stderr)
		}
		if got := mustJSON(t, f.calls[n].Body); got != tc.want {
			t.Errorf("%v:\n got  %s\n want %s", tc.argv, got, tc.want)
		}
	}

	twenty := []string{"widget", "update", "w"}
	for range 20 {
		twenty = append(twenty, "--check", "x=success")
	}
	if r := runCLI(t, srv, nil, "", twenty...); r.code != 0 {
		t.Errorf("20 checks: exit %d: %s", r.code, r.stderr)
	}

	for _, tc := range []struct {
		argv []string
		msg  string
	}{
		{[]string{"--segments", "1"}, "want 2 to 10, got 1"},
		{[]string{"--segments", "11"}, "want 2 to 10, got 11"},
		{[]string{"--segments", "four"}, "want an integer"},
		{[]string{"--check", strings.Repeat("x", 33) + "=info"}, "33 characters, at most 32"},
		{[]string{"--check", "Backups=ok"}, `got "ok"`},
		{[]string{"--check", "Backups=Warning"}, `got "Warning"`},
		{[]string{"--check", "Backups"}, "want label=severity"},
		{[]string{"--check", " =info"}, "label is empty"},
		{append(twenty[3:], "--check", "x=success"), "at most 20 checks, got 21"},
		{[]string{"--no-segments", "--segments", "3"}, "--no-segments cannot be used with --segments"},
		{[]string{"--no-checks", "--check", "a=info"}, "--no-checks cannot be used with --check"},
	} {
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", append([]string{"widget", "update", "w"}, tc.argv...)...)
		if r.code != ExitUsage || !strings.Contains(r.stderr, tc.msg) || len(f.calls) != n {
			t.Errorf("%v: exit %d %q, %d calls", tc.argv, r.code, r.stderr, len(f.calls)-n)
		}
	}
	if r := runCLI(t, srv, nil, "", "widget", "create", "w", "--template", "status", "--check", "x=bad"); r.code != ExitUsage {
		t.Errorf("create with a bad check: exit %d", r.code)
	}
}

func TestScheduleCreate(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /notifications/scheduled", 201, `{"id":3,"status":"scheduled","send_at":"2026-09-29T14:00:00Z"}`)
	r := runCLI(t, srv, nil, "", "schedule", "create", "--in", "2h", "--title", "t", "--body", "b")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if got := f.calls[0].Body["send_at"]; got != "2026-09-29T14:00:00Z" {
		t.Errorf("send_at %v", got)
	}
	r = runCLI(t, srv, nil, "", "schedule", "create", "--cron", "0 9 * * *", "--title", "t", "--body", "b")
	if r.code != ExitUsage || !strings.Contains(r.stderr, "--tz") {
		t.Errorf("cron without tz: exit %d %q", r.code, r.stderr)
	}
	r = runCLI(t, srv, nil, "", "schedule", "create", "--cron", "@daily", "--tz", "UTC", "--count", "3", "--title", "t", "--body", "b")
	if r.code != 0 || mustJSON(t, f.calls[len(f.calls)-1].Body["recurrence"]) != `{"count":3,"cron":"@daily","timezone":"UTC"}` {
		t.Errorf("recurrence: exit %d %v", r.code, f.calls[len(f.calls)-1].Body)
	}
}

func TestAPICommand(t *testing.T) {
	f, srv := newFake(t)
	f.reply("GET /activities", 200, `{"items":[]}`)
	f.reply("PATCH /activities/x", 200, `{}`)
	runCLI(t, srv, nil, "", "api", "-X", "GET", "/activities?limit=5", "-f", "state=ongoing")
	if f.calls[0].Query != "limit=5&state=ongoing" || f.calls[0].Body != nil {
		t.Errorf("GET fields should become query: %+v", f.calls[0])
	}
	runCLI(t, srv, nil, "", "api", "-X", "PATCH", "activities/x", "-F", "content.progress=0.5")
	if got := mustJSON(t, f.calls[1].Body); got != `{"content":{"progress":0.5}}` {
		t.Errorf("body %s", got)
	}
	r := runCLI(t, srv, nil, "", "api", "https://evil.example/x")
	if r.code != ExitUsage {
		t.Errorf("full URL accepted: exit %d", r.code)
	}
}

func TestExitCodes(t *testing.T) {
	f, srv := newFake(t)
	f.reply("GET /auth/me", 401, `{"status":401,"detail":"invalid key"}`)
	f.reply("POST /notifications", 429, `{"status":429,"code":"quota.exceeded","detail":"monthly limit"}`)
	for _, tc := range []struct {
		argv []string
		code int
	}{
		{[]string{"me"}, ExitAuth},
		{[]string{"notify", "--title", "a", "--body", "b"}, ExitRateLimited},
		{[]string{"activity", "get", "missing"}, ExitNotFound},
		{[]string{"activity", "get", "bad slug"}, ExitUsage},
		{[]string{"activity", "nope"}, ExitUsage},
		{[]string{"nope"}, ExitUsage},
		{[]string{"notfy"}, ExitUsage},
		{[]string{"notify", "--bogus"}, ExitUsage},
		{[]string{"activity", "update", "a", "--progress", "lots"}, ExitUsage},
		{[]string{"activity", "get"}, ExitUsage},
	} {
		if r := runCLI(t, srv, nil, "", tc.argv...); r.code != tc.code {
			t.Errorf("%v: exit %d, want %d (%s)", tc.argv, r.code, tc.code, r.stderr)
		}
	}
}

func TestNoToken(t *testing.T) {
	_, srv := newFake(t)
	t.Setenv("PUSHWARD_API_TOKEN", "")
	if r := runCLI(t, srv, nil, "", "me"); r.code != ExitAuth || !strings.Contains(r.stderr, "auth login") {
		t.Errorf("exit %d %q", r.code, r.stderr)
	}
}

func TestAuthLoginStoresKey(t *testing.T) {
	f, srv := newFake(t)
	t.Setenv("PUSHWARD_API_TOKEN", "")
	f.routes["GET /auth/me"] = func(c call) (int, string) {
		if c.Auth != "Bearer hlk_new" {
			return 401, `{"detail":"bad key"}`
		}
		return 200, `{"id":"u1","nickname":"Maciej"}`
	}
	r := runCLI(t, srv, nil, "hlk_new\n", "auth", "login", "--with-token", "--api-url", srv.URL)
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("PUSHWARD_CONFIG_DIR"), "config.json"))
	if err != nil || !strings.Contains(string(data), `"token": "hlk_new"`) {
		t.Fatalf("config %s %v", data, err)
	}
	if r := runCLI(t, srv, nil, "", "me"); r.code != 0 {
		t.Errorf("stored key not used: exit %d %s", r.code, r.stderr)
	}
	if r := runCLI(t, srv, nil, "hlk_bad\n", "auth", "login", "--with-token"); r.code != ExitAuth {
		t.Errorf("bad key: exit %d", r.code)
	}
}

func TestHealthNeedsNoKey(t *testing.T) {
	f, srv := newFake(t)
	t.Setenv("PUSHWARD_API_TOKEN", "")
	f.reply("GET /health", 200, `{"status":"ok"}`)
	if r := runCLI(t, srv, nil, "", "health"); r.code != 0 || f.calls[0].Auth != "" {
		t.Errorf("exit %d auth %q err %s", r.code, f.calls[0].Auth, r.stderr)
	}
}

// Ids past ten digits print in full, not in exponent form.
func TestStrNumbers(t *testing.T) {
	m := decode([]byte(`{"id":12345678901,"n":42,"f":0.25,"max":9007199254740991}`))
	for key, want := range map[string]string{"id": "12345678901", "n": "42", "f": "0.25", "max": "9007199254740991"} {
		if got := str(m, key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}
