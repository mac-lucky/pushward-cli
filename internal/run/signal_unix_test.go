//go:build unix

package run

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// helperEnv makes the test binary run pushward run on helperScript instead of
// the tests, so a test can start it with signals ignored.
const (
	helperEnv    = "PUSHWARD_RUN_TEST_HELPER"
	helperScript = `kill -HUP $$; kill -INT $$; kill -QUIT $$; echo survived`
	// terminalEnv makes the test binary run pushward run on the script it
	// holds, with a fake PushWard, and write how the card ended to the file
	// named by resultEnv.
	terminalEnv = "PUSHWARD_RUN_TEST_TERMINAL"
	resultEnv   = "PUSHWARD_RUN_TEST_RESULT"
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		r := &Runner{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
		os.Exit(r.Run(context.Background(), []string{"sh", "-c", helperScript}))
	}
	if script := os.Getenv(terminalEnv); script != "" {
		os.Exit(runInTerminal(script, os.Getenv(resultEnv)))
	}
	os.Exit(m.Run())
}

// runInTerminal runs pushward run on script as a terminal's foreground job
// and writes "exit|card state|notifications" to result.
func runInTerminal(script, result string) int {
	f := &fakeAPI{}
	r := &Runner{Call: f.call, Opts: Options{Slug: "s"}, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	code := r.Run(context.Background(), []string{"sh", "-c", script})
	state := ""
	if ups := f.sent("updateActivity"); len(ups) > 0 {
		state, _ = content(ups[len(ups)-1])["state"].(string)
	}
	line := fmt.Sprintf("%d|%s|%d", code, state, len(f.sent("createNotification")))
	if err := os.WriteFile(result, []byte(line), 0o600); err != nil {
		return 2
	}
	return 0
}

// A signal pushward was started with ignored stays ignored in the command:
// nohup's SIGHUP, and the SIGINT and SIGQUIT of a shell's background job.
func TestIgnoredSignalsStayIgnored(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", `trap "" HUP INT QUIT; exec "$0"`, self) // #nosec G204 -- the test binary
	c.Env = append(os.Environ(), helperEnv+"=1")
	out, err := c.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "survived" {
		t.Errorf("err %v, output %q", err, out)
	}

	// Without pushward between, the same.
	c = exec.Command("sh", "-c", `trap "" HUP INT QUIT; exec sh -c "$0"`, helperScript) // #nosec G204 -- a fixed script
	if out, err := c.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "survived" {
		t.Errorf("without pushward: err %v, output %q", err, out)
	}
}

// Ctrl-\ (SIGQUIT) reaches the command and ends the card like any stop,
// where Go's default would dump pushward's goroutines and leave the command
// running.
func TestQuitSignal(t *testing.T) {
	if signal.Ignored(syscall.SIGINT) {
		t.Skip("started with SIGINT ignored, which makes pushward ignore SIGQUIT")
	}
	// The test process takes SIGQUIT too, so it lives whatever run does.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGQUIT)
	defer signal.Stop(quit)

	f := &fakeAPI{}
	wrote := make(chan string, 64)
	out := &syncBuffer{wrote: wrote}
	errb := &syncBuffer{}
	r := &Runner{Call: f.call, Opts: Options{Slug: "s"}, Stdin: strings.NewReader(""), Stdout: out, Stderr: errb, FromTerminal: func() bool { return false }}
	done := make(chan int, 1)
	go func() { done <- r.Run(context.Background(), []string{"sh", "-c", "echo ready; exec sleep 30"}) }()
	waitFor(t, wrote, "ready")
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGQUIT); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 128+int(syscall.SIGQUIT) {
			t.Errorf("exit %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still running after SIGQUIT")
	}
	ups := f.sent("updateActivity")
	if end := content(ups[len(ups)-1]); end["state"] != "Stopped (SIGQUIT)" {
		t.Errorf("end %v", end)
	}
	if errb.String() != "" {
		t.Errorf("stderr %q", errb)
	}
}

// A stop that reaches pushward only once the command is gone, as Ctrl-C or a
// SIGTERM to the whole group can when the command dies of it or exits on it
// at once, still ends the card as stopped, grey and with no notification.
func TestStopJustAfterExit(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		code   int
		state  string
	}{
		"dies of it":  {`echo $$; exec sleep 30`, 128 + int(syscall.SIGINT), "Stopped (SIGINT)"},
		"exits on it": {`trap "exit 1" INT; echo $$; while :; do sleep 0.05; done`, 1, "Stopped"},
	} {
		f := &fakeAPI{}
		sigs := make(chan os.Signal, 1)
		wrote := make(chan string, 64)
		r := &Runner{Call: f.call, Opts: Options{Slug: "s"}, Stdin: strings.NewReader(""), Stdout: &syncBuffer{wrote: wrote}, Stderr: &syncBuffer{},
			Signals: sigs, FromTerminal: func() bool { return false }}
		done := make(chan int, 1)
		go func() { done <- r.Run(context.Background(), []string{"sh", "-c", tc.script}) }()
		pid := readPID(t, wrote)
		if err := syscall.Kill(pid, syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		// pushward has waited for the command, and only then hears of the
		// stop.
		for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the command is still there", name)
			}
		}
		sigs <- syscall.SIGINT
		select {
		case code := <-done:
			if code != tc.code {
				t.Errorf("%s: exit %d, want %d", name, code, tc.code)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still running", name)
		}
		ups := f.sent("updateActivity")
		if end := content(ups[len(ups)-1]); end["state"] != tc.state || end["accent_color"] != "#8E8E93" {
			t.Errorf("%s: end %v", name, end)
		}
		if n := f.sent("createNotification"); len(n) != 0 {
			t.Errorf("%s: a stop sent a notification", name)
		}
	}
}

// readPID returns the number the command printed on its first line.
func readPID(t *testing.T, wrote <-chan string) int {
	t.Helper()
	var seen string
	deadline := time.After(5 * time.Second)
	for !strings.Contains(seen, "\n") {
		select {
		case s := <-wrote:
			seen += s
		case <-deadline:
			t.Fatalf("no pid in %q", seen)
		}
	}
	pid, err := strconv.Atoi(strings.TrimSpace(seen[:strings.Index(seen, "\n")]))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}
