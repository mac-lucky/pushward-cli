//go:build unix

package run

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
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
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		r := &Runner{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
		os.Exit(r.Run(context.Background(), []string{"sh", "-c", helperScript}))
	}
	os.Exit(m.Run())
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
