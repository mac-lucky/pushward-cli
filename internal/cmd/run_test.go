package cmd

import (
	"encoding/json"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func skipNoShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("runs sh")
	}
}

func runRoutes(f *fakeAPI, slug string) {
	f.reply("POST /activities", 201, `{"slug":"`+slug+`","state":"ended"}`)
	f.reply("PATCH /activities/"+slug, 200, `{"slug":"`+slug+`","state":"ongoing"}`)
	f.reply("POST /notifications", 201, `{"id":7}`)
}

func TestRunCommand(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	runRoutes(f, "run-test")
	r := runCLI(t, srv, nil, "", "run", "--slug", "run-test", "--", "sh", "-c", "echo hello; exit 0")
	if r.code != 0 || r.stdout != "hello\n" || r.stderr != "" {
		t.Fatalf("exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) != 3 {
		t.Fatalf("calls %+v", f.calls)
	}
	create, start, end := f.calls[0], f.calls[1], f.calls[2]
	if create.Method != "POST" || create.Path != "/activities" || create.Body["name"] != "sh" || create.Body["ended_ttl"] != float64(900) || create.Body["stale_ttl"] != float64(3600) || create.Auth != "Bearer hlk_test" {
		t.Errorf("create %+v", create)
	}
	if start.Method != "PATCH" || start.Body["state"] != "ongoing" || str(start.Body, "content", "template") != "countdown" || str(start.Body, "content", "direction") != "up" {
		t.Errorf("start %+v", start)
	}
	if end.Body["state"] != "ended" || str(end.Body, "content", "state") != "Done" || str(end.Body, "content", "subtitle") != "hello" {
		t.Errorf("end %+v", end)
	}
}

// pushward run exits like the command, with no error line of its own, and a
// failure sends a notification.
func TestRunExitCode(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	runRoutes(f, "run-test")
	r := runCLI(t, srv, nil, "", "run", "--slug", "run-test", "--", "sh", "-c", "echo oops >&2; exit 3")
	if r.code != 3 || r.stderr != "oops\n" {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	sent := sentTo(f, "POST", "/notifications")
	if len(sent) != 1 || sent[0].Body["title"] != "sh: Failed (exit 3)" || sent[0].Body["body"] != "oops" {
		t.Errorf("notifications %+v", sent)
	}
	// Flags after the command are the command's.
	r = runCLI(t, srv, nil, "", "run", "--slug", "run-test", "sh", "-c", "exit 0", "--notify", "nope")
	if r.code != 0 {
		t.Errorf("flags after the command: exit %d stderr %q", r.code, r.stderr)
	}
}

// With an encryption key the failure notification goes out sealed, as the
// agent's notices do.
func TestRunSealsNotification(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	t.Setenv("PUSHWARD_E2E_KEY", testE2EKey)
	runRoutes(f, "run-test")
	r := runCLI(t, srv, nil, "", "run", "--slug", "run-test", "--", "sh", "-c", "echo 'build broke'; exit 2")
	if r.code != 2 {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	sent := sentTo(f, "POST", "/notifications")
	if len(sent) != 1 || sent[0].Body["title"] != nil || sent[0].Body["body"] != nil {
		t.Fatalf("notifications %+v", sent)
	}
	if m := openSent(t, testE2EKey, sent[0].Body); m.Title != "sh: Failed (exit 2)" || m.Body != "build broke" {
		t.Errorf("sealed %+v", m)
	}
}

// Long lines of non-ASCII output still fit in a sealed failure notification:
// its body is cut to what an encryption key can seal next to the title, so
// it goes out rather than being dropped.
func TestRunSealsLongNotification(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	t.Setenv("PUSHWARD_E2E_KEY", testE2EKey)
	runRoutes(f, "run-test")
	// Five lines of 250 CJK characters, 3 bytes each.
	line := strings.Repeat("\u65e5\u672c\u8a9e", 250/3)
	r := runCLI(t, srv, nil, "", "run", "--slug", "run-test", "--", "sh", "-c", `for i in 1 2 3 4 5; do echo "$i $0"; done; exit 1`, line)
	if r.code != 1 || strings.Contains(r.stderr, "pushward:") {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	sent := sentTo(f, "POST", "/notifications")
	if len(sent) != 1 {
		t.Fatalf("notifications %+v", sent)
	}
	m := openSent(t, testE2EKey, sent[0].Body)
	if m.Title != "sh: Failed (exit 1)" || !strings.HasPrefix(m.Body, "1 "+line[:30]) {
		t.Errorf("sealed %+v", m)
	}
}

// No key, a PushWard that is down and one that refuses the key all leave the
// command alone: it runs, its exit code stands, and one warning says why.
func TestRunWithoutPushWard(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	f.reply("POST /activities", 401, `{"status":401,"code":"auth.invalid_token","detail":"invalid token"}`)
	r := runCLI(t, srv, nil, "", "run", "--", "sh", "-c", "echo ran; exit 5")
	if r.code != 5 || r.stdout != "ran\n" || strings.Count(r.stderr, "pushward:") != 1 || !strings.Contains(r.stderr, "refused the key") || strings.Contains(r.stderr, "hlk_test") {
		t.Errorf("401: exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if len(f.calls) != 1 {
		t.Errorf("401: %d calls after a refused key", len(f.calls))
	}

	down := httptest.NewServer(nil)
	down.Close()
	t.Setenv("PUSHWARD_API_URL", down.URL)
	r = runCLI(t, down, nil, "", "run", "--", "sh", "-c", "echo ran; exit 6")
	if r.code != 6 || r.stdout != "ran\n" || strings.Count(r.stderr, "pushward:") != 1 || !strings.Contains(r.stderr, "unreachable") {
		t.Errorf("down: exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}

	f.calls = nil
	t.Setenv("PUSHWARD_API_URL", srv.URL)
	t.Setenv("PUSHWARD_API_TOKEN", "")
	r = runCLI(t, srv, nil, "", "run", "--", "sh", "-c", "exit 0")
	if r.code != 0 || strings.Count(r.stderr, "pushward:") != 1 || !strings.Contains(r.stderr, "no API key") || len(f.calls) != 0 {
		t.Errorf("no key: exit %d stderr %q calls %d", r.code, r.stderr, len(f.calls))
	}
}

// Piped, terraform's JSON goes through as it is, for jq; --raw=false prints
// the text each line carries instead.
func TestRunRawWhenPiped(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	runRoutes(f, "run-test")
	const line = `{"@level":"info","@message":"Apply complete!","type":"apply_complete"}`
	for _, tc := range []struct {
		flags []string
		want  string
	}{
		{nil, line + "\n"},
		{[]string{"--raw=false"}, "Apply complete!\n"},
	} {
		argv := append(append([]string{"run", "--slug", "run-test", "--progress", "terraform"}, tc.flags...), "--", "sh", "-c", "echo '"+line+"'")
		if r := runCLI(t, srv, nil, "", argv...); r.code != 0 || r.stdout != tc.want {
			t.Errorf("%v: exit %d stdout %q", tc.flags, r.code, r.stdout)
		}
	}
}

func TestRunUsage(t *testing.T) {
	_, srv := newFake(t)
	for name, argv := range map[string][]string{
		"no command":    {"run"},
		"bad notify":    {"run", "--notify", "sometimes", "--", "true"},
		"bad progress":  {"run", "--progress", "ansible", "--", "true"},
		"every 1s":      {"run", "--every", "1s", "--", "true"},
		"max-updates 2": {"run", "--max-updates", "2", "--", "true"},
		"bad slug":      {"run", "--slug", "no spaces", "--", "true"},
		"bad template":  {"run", "--template", "bar", "--", "true"},
		// A template the command cannot draw, before it starts.
		"generic packer":       {"run", "--template", "generic", "--", "packer", "build", "-machine-readable", "."},
		"generic plain":        {"run", "--template", "generic", "--", "true"},
		"steps plain":          {"run", "--template", "steps", "--", "true"},
		"steps progress off":   {"run", "--template", "steps", "--progress", "off", "--", "terraform", "apply", "-json"},
		"generic progress off": {"run", "--template", "generic", "--progress", "off", "--", "vagrant", "up"},
		"step no slug":         {"run", "--step", "1/2", "--", "true"},
		"step no total":        {"run", "--slug", "s", "--step", "1", "--", "true"},
		"step zero":            {"run", "--slug", "s", "--step", "0/2", "--", "true"},
		"step past total":      {"run", "--slug", "s", "--step", "3/2", "--", "true"},
		"step over 64":         {"run", "--slug", "s", "--step", "1/65", "--", "true"},
		"step not a number":    {"run", "--slug", "s", "--step", "a/b", "--", "true"},
		"step countdown":       {"run", "--slug", "s", "--step", "1/2", "--template", "countdown", "--", "true"},
		"step generic":         {"run", "--slug", "s", "--step", "1/2", "--template", "generic", "--", "true"},
		"labels no step":       {"run", "--slug", "s", "--step-labels", "a,b", "--", "true"},
		"labels short":         {"run", "--slug", "s", "--step", "1/3", "--step-labels", "a,b", "--", "true"},
		"labels long":          {"run", "--slug", "s", "--step", "1/3", "--step-labels", "a,b,c,d", "--", "true"},
		"label too long":       {"run", "--slug", "s", "--step", "1/2", "--step-labels", "a," + strings.Repeat("x", 33), "--", "true"},
	} {
		if r := runCLI(t, srv, nil, "", argv...); r.code != ExitUsage {
			t.Errorf("%s: exit %d stderr %q", name, r.code, r.stderr)
		}
	}
	// The command never started: a usage error says why, and nothing else.
	r := runCLI(t, srv, nil, "", "run", "--template", "generic", "--", "sh", "-c", "echo ran")
	if r.stdout != "" || !strings.Contains(r.stderr, "--template generic: sh gives no count; use auto or countdown") {
		t.Errorf("stdout %q stderr %q", r.stdout, r.stderr)
	}
	r = runCLI(t, srv, nil, "", "run", "--step", "1/2", "--", "sh", "-c", "echo ran")
	if r.stdout != "" || !strings.Contains(r.stderr, "--step needs --slug") {
		t.Errorf("stdout %q stderr %q", r.stdout, r.stderr)
	}
	r = runCLI(t, srv, nil, "", "run", "--slug", "s", "--step", "1/3", "--step-labels", "a,b", "--", "sh", "-c", "echo ran")
	if r.stdout != "" || !strings.Contains(r.stderr, "--step-labels: want 3 labels, one per step, got 2") {
		t.Errorf("stdout %q stderr %q", r.stdout, r.stderr)
	}
}

// Every template a tool can draw runs, the explicit ones and auto.
func TestRunTemplates(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	runRoutes(f, "run-test")
	for _, argv := range [][]string{
		{"--template", "countdown", "--", "sh", "-c", "exit 0"},
		{"--template", "auto", "--", "sh", "-c", "exit 0"},
		{"--template", "generic", "--progress", "terraform", "--", "sh", "-c", "exit 0"},
		{"--template", "steps", "--progress", "terraform", "--", "sh", "-c", "exit 0"},
		{"--template", "steps", "--progress", "packer", "--", "sh", "-c", "exit 0"},
		{"--template", "generic", "--progress", "vagrant", "--", "sh", "-c", "exit 0"},
		{"--template", "steps", "--progress", "vagrant", "--", "sh", "-c", "exit 0"},
		{"--template", "steps", "--step", "1/1", "--", "sh", "-c", "exit 0"},
	} {
		f.mu.Lock()
		f.calls = nil
		f.mu.Unlock()
		if r := runCLI(t, srv, nil, "", append([]string{"run", "--slug", "run-test"}, argv...)...); r.code != 0 || len(sentTo(f, "PATCH", "/activities/run-test")) != 2 {
			t.Errorf("%v: exit %d stderr %q", argv, r.code, r.stderr)
		}
	}
}

// Declared steps across two runs on one slug, against a PushWard that keeps
// the card as the server does: step 1 leaves it ongoing at Build, done;
// step 2 ends it green.
func TestRunDeclaredSteps(t *testing.T) {
	skipNoShell(t)
	f, srv := newFake(t)
	var mu sync.Mutex
	card, state := map[string]any{}, ""
	kept := func() (string, string) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(card)
		return state, string(b)
	}
	f.reply("POST /activities", 201, `{"slug":"release","state":"ongoing"}`)
	f.reply("POST /notifications", 201, `{"id":7}`)
	f.routes["PATCH /activities/release"] = func(c call) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		if s, ok := c.Body["state"].(string); ok {
			state = s
		}
		content, _ := c.Body["content"].(map[string]any)
		for k, v := range content {
			if v == nil {
				delete(card, k)
			} else {
				card[k] = v
			}
		}
		return 200, `{"slug":"release"}`
	}
	steps := []string{"run", "--slug", "release", "--notify", "always", "--step-labels", "Build,Deploy", "--step"}
	r := runCLI(t, srv, nil, "", append(steps, "1/2", "--", "sh", "-c", "echo built")...)
	if r.code != 0 || r.stdout != "built\n" {
		t.Fatalf("step 1: exit %d stdout %q stderr %q", r.code, r.stdout, r.stderr)
	}
	if state, b := kept(); state != "ongoing" || b != `{"current_step":1,"icon":"terminal","progress":1,"state":"Build done","step_labels":["Build","Deploy"],"subtitle":"built","template":"steps","total_steps":2}` {
		t.Errorf("after step 1: %s %s", state, b)
	}
	if n := sentTo(f, "POST", "/notifications"); len(n) != 0 {
		t.Errorf("step 1 notified: %+v", n)
	}

	r = runCLI(t, srv, nil, "", append(steps, "2/2", "--", "sh", "-c", "echo deployed")...)
	if r.code != 0 {
		t.Fatalf("step 2: exit %d stderr %q", r.code, r.stderr)
	}
	if state, b := kept(); state != "ended" || b != `{"accent_color":"green","current_step":2,"icon":"checkmark.circle.fill","progress":1,"state":"Done","step_labels":["Build","Deploy"],"subtitle":"deployed","template":"steps","total_steps":2}` {
		t.Errorf("after step 2: %s %s", state, b)
	}
	if n := sentTo(f, "POST", "/notifications"); len(n) != 1 || n[0].Body["title"] != "sh: Done" {
		t.Errorf("step 2 notifications %+v", n)
	}
}
