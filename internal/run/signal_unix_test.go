//go:build unix

package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// helperEnv makes the test binary run pushward run on helperScript instead of
// the tests, so a test can start it with signals ignored.
const (
	helperEnv    = "PUSHWARD_RUN_TEST_HELPER"
	helperScript = `kill -HUP $$; kill -INT $$; kill -QUIT $$; echo survived`
	// scriptEnv makes the test binary run pushward run on the script it
	// holds, with a fake PushWard, and write how the card ended to the file
	// named by resultEnv.
	scriptEnv = "PUSHWARD_RUN_TEST_SCRIPT"
	resultEnv = "PUSHWARD_RUN_TEST_RESULT"
	// dieEnv makes it die like the command, as the pushward binary does,
	// once the result is written, or exit with the run's code.
	dieEnv = "PUSHWARD_RUN_TEST_DIE"
	// readyEnv names a file it creates once the signal witness listens.
	readyEnv = "PUSHWARD_RUN_TEST_READY"
	// waitReady starts a script that waits for the witness.
	waitReady = `while [ ! -e "$` + readyEnv + `" ]; do sleep 0.01; done; `
)

// trappedChild starts a child of the script that runs onTerm on a SIGTERM
// and loops until then, and waits until its trap is set: a stop that comes
// while the shell is still forking it can be lost, and the child would loop
// on.
func trappedChild(onTerm string) string {
	mark := `"$` + readyEnv + `.child"`
	return `(trap '` + onTerm + `' TERM; : > ` + mark + `; while :; do sleep 0.05; done) &
while [ ! -e ` + mark + ` ]; do sleep 0.01; done
`
}

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		r := &Runner{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
		os.Exit(r.Run(context.Background(), []string{"sh", "-c", helperScript}))
	}
	if script := os.Getenv(scriptEnv); script != "" {
		os.Exit(runScript(script, os.Getenv(resultEnv)))
	}
	os.Exit(m.Run())
}

// runScript runs pushward run on script, as the process the test started it
// as (a terminal's foreground job, a CI job), and writes "exit|card
// state|notifications" to result.
func runScript(script, result string) int {
	f := &fakeAPI{}
	r := &Runner{Call: f.call, Opts: Options{Slug: "s"}, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	if ready := os.Getenv(readyEnv); ready != "" {
		r.witnessReady = func() { _ = os.WriteFile(ready, nil, 0o600) }
	}
	code := r.Run(context.Background(), []string{"sh", "-c", script})
	state := ""
	if ups := f.sent("updateActivity"); len(ups) > 0 {
		state = outcomeOf(content(ups[len(ups)-1]))
	}
	line := fmt.Sprintf("%d|%s|%d", code, state, len(f.sent("createNotification")))
	if err := os.WriteFile(result, []byte(line), 0o600); err != nil {
		return 2
	}
	if os.Getenv(dieEnv) == "1" {
		r.Die()
		return code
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
	r := &Runner{Call: f.call, Opts: Options{Slug: "s"}, Stdin: strings.NewReader(""), Stdout: out, Stderr: errb, Reached: notReached}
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
	if end := content(ups[len(ups)-1]); outcomeOf(end) != "Stopped (SIGQUIT)" {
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
			Signals: sigs, Reached: notReached}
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
		if end := content(ups[len(ups)-1]); outcomeOf(end) != tc.state || end["accent_color"] != "#8E8E93" {
			t.Errorf("%s: end %v", name, end)
		}
		if n := f.sent("createNotification"); len(n) != 0 {
			t.Errorf("%s: a stop sent a notification", name)
		}
	}
}

// With no terminal (CI, cron, a service), a SIGTERM to the whole process
// group pushward runs in, the way GitLab Runner cancels a job, reaches the
// command once and the processes it started too: the command runs in a group
// of its own, which pushward passes the signal on to. A command that shared
// pushward's group got it twice, and terraform exits at once on a second one
// instead of stopping cleanly.
func TestGroupStopReachesCommandOnce(t *testing.T) {
	script := `n=0; trap 'n=$((n+1))' TERM
` + trappedChild("echo started-stopped; exit 0") + `echo $$
while [ $n -eq 0 ]; do :; done
sleep 0.5; wait; echo "terms $n"; exit $n`
	h := startScript(t, script, func(c *exec.Cmd) {
		// A session of its own with no terminal, leading its process
		// group, as the shell of a CI job.
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	})
	if pg, err := syscall.Getpgid(h.pid); err != nil || pg == h.cmd.Process.Pid {
		t.Errorf("the command is in pushward's process group %d (%v)", pg, err)
	}
	if err := syscall.Kill(-h.cmd.Process.Pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if got := h.finish(t); got != "1|Stopped|0" {
		t.Errorf("result %q, output %q", got, h.out)
	}
	for _, want := range []string{"started-stopped", "terms 1"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("output %q, missing %q", h.out, want)
		}
	}
}

// A stop sent to every process of the job one by one, as systemd's default
// KillMode and process-tree killers do, reaches the command once: the
// witness in the command's group got it too, so pushward does not pass it
// on. The witness goes by a name of its own, so a pkill meant for pushward
// does not reach it.
func TestTreeStopReachesCommandOnce(t *testing.T) {
	if _, err := exec.LookPath("pgrep"); err != nil {
		t.Skip("needs pgrep")
	}
	script := waitReady + `n=0; trap 'n=$((n+1))' TERM
` + trappedChild("exit 0") + `echo $$
while [ $n -eq 0 ]; do :; done
sleep 0.5; wait; echo "terms $n"; exit $n`
	h := startScript(t, script, func(c *exec.Cmd) {
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	})
	tree := descendants(t, h.cmd.Process.Pid)
	var names []string
	for _, pid := range tree {
		out, _ := exec.Command("ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output() // #nosec G204 -- a pid
		names = append(names, filepath.Base(strings.TrimSpace(string(out))))
	}
	if !slices.Contains(names, witnessName) {
		t.Errorf("no %s among pushward's processes %v", witnessName, names)
	}
	for _, pid := range append([]int{h.cmd.Process.Pid}, tree...) {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	if got := h.finish(t); got != "1|Stopped|0" || !strings.Contains(h.out.String(), "terms 1") {
		t.Errorf("result %q, output %q", got, h.out)
	}
}

// descendants lists the processes under pid, children first.
func descendants(t *testing.T, pid int) []int {
	t.Helper()
	out, _ := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output() // #nosec G204 -- a pid
	var all []int
	for f := range strings.FieldsSeq(string(out)) {
		child, err := strconv.Atoi(f)
		if err != nil {
			t.Fatalf("pgrep: %q", out)
		}
		all = append(all, child)
		all = append(all, descendants(t, child)...)
	}
	return all
}

// A command that dies of SIGINT, SIGTERM or SIGHUP leaves pushward dying of
// the same signal once the card has ended, which a shell reads as 128 plus
// it, as it would the command's death. Pushward started with the signal
// ignored cannot die of it, and exits 128 plus it.
func TestDiesLikeCommand(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		name := unix.SignalName(sig)
		t.Run(name, func(t *testing.T) {
			if signal.Ignored(sig) {
				t.Skipf("started with %s ignored, which the command inherits", name)
			}
			result := filepath.Join(t.TempDir(), "result")
			c := exec.Command(self) // #nosec G204 -- the test binary
			c.Env = append(os.Environ(), scriptEnv+"=kill -"+strings.TrimPrefix(name, "SIG")+" $$", resultEnv+"="+result, dieEnv+"=1")
			// No terminal: the command's death is its own, not a stop.
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			err := c.Run()
			if ws, ok := waitStatus(err); !ok || !ws.Signaled() || ws.Signal() != sig {
				t.Errorf("pushward ended with %v, want death by %s", err, name)
			}
			want := fmt.Sprintf("%d|Stopped (%s)|1", 128+int(sig), name)
			if b, err := os.ReadFile(result); err != nil || string(b) != want { // #nosec G304 -- a file in the test's own temp dir
				t.Errorf("result %q (%v), want %q", b, err, want)
			}
		})
	}

	t.Run("ignored", func(t *testing.T) {
		perl, err := exec.LookPath("perl")
		if err != nil {
			t.Skip("needs perl, to die of a SIGINT it inherits ignored")
		}
		result := filepath.Join(t.TempDir(), "result")
		c := exec.Command("sh", "-c", `trap "" INT; exec "$0"`, self) // #nosec G204 -- the test binary
		c.Env = append(os.Environ(), scriptEnv+"=exec "+perl+` -e '$SIG{INT} = "DEFAULT"; kill "INT", $$; sleep 5'`, resultEnv+"="+result, dieEnv+"=1")
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		err = c.Run()
		if ws, ok := waitStatus(err); !ok || ws.Signaled() || ws.ExitStatus() != 128+int(syscall.SIGINT) {
			t.Errorf("pushward ended with %v, want exit 130", err)
		}
		if b, err := os.ReadFile(result); err != nil || string(b) != "130|Stopped (SIGINT)|1" { // #nosec G304 -- a file in the test's own temp dir
			t.Errorf("result %q (%v)", b, err)
		}
	})
}

// waitStatus is how a process that Wait reported err for ended.
func waitStatus(err error) (syscall.WaitStatus, bool) {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return 0, false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ws, ok
}

// scriptRun is the test binary running pushward run on a script.
type scriptRun struct {
	cmd *exec.Cmd
	// pid is the command's, which the script prints on its first line.
	pid    int
	out    *syncBuffer
	result string
	waited chan error
}

// startScript starts the test binary as pushward run on script, set up by
// setup, and returns once the script has printed its pid.
func startScript(t *testing.T, script string, setup func(*exec.Cmd)) *scriptRun {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrote := make(chan string, 64)
	h := &scriptRun{out: &syncBuffer{wrote: wrote}, result: filepath.Join(t.TempDir(), "result"), waited: make(chan error, 1)}
	h.cmd = exec.Command(self) // #nosec G204 -- the test binary
	h.cmd.Env = append(os.Environ(), scriptEnv+"="+script, resultEnv+"="+h.result, readyEnv+"="+filepath.Join(t.TempDir(), "ready"))
	h.cmd.Stdout = h.out
	setup(h.cmd)
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { h.waited <- h.cmd.Wait() }()
	t.Cleanup(func() { _ = h.cmd.Process.Kill() })
	h.pid = readPID(t, wrote)
	// Later output goes to the buffer alone.
	h.out.mu.Lock()
	h.out.wrote = nil
	h.out.mu.Unlock()
	return h
}

// finish waits for the run to end and returns what runScript wrote.
func (h *scriptRun) finish(t *testing.T) string {
	t.Helper()
	select {
	case err := <-h.waited:
		if err != nil {
			t.Fatalf("helper: %v, output %q", err, h.out)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("still running, output %q", h.out)
	}
	b, err := os.ReadFile(h.result) // #nosec G304 -- a file in the test's own temp dir
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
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
