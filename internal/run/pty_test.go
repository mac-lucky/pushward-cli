//go:build darwin || linux

package run

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// On a terminal the command writes to a terminal of its own, the size of
// pushward's, so colours, progress bars and the line width stay as they are;
// a stderr that is not a terminal stays a pipe to it.
func TestTerminalGetsTerminal(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	defer master.Close()
	if err := pty.Setsize(master, &pty.Winsize{Rows: 33, Cols: 77}); err != nil {
		t.Fatal(err)
	}
	seen := &syncBuffer{}
	read := make(chan struct{})
	go func() {
		_, _ = io.Copy(seen, master)
		close(read)
	}()

	f := &fakeAPI{}
	errb := &syncBuffer{}
	r := &Runner{Call: f.call, Stdin: strings.NewReader(""), Stdout: tty, Stderr: errb, Reached: notReached}
	code := r.Run(context.Background(), []string{"sh", "-c",
		`test -t 1 && echo stdout-is-a-terminal; test -t 2 || echo stderr-is-not; stty size <&1; echo to-stderr >&2; sleep 0.2; printf 'Working 40%%\r'`})
	_ = tty.Close()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
	}
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errb)
	}
	out := seen.String()
	for _, want := range []string{"stdout-is-a-terminal", "stderr-is-not", "33 77", "Working 40%"} {
		if !strings.Contains(out, want) {
			t.Errorf("terminal got %q, missing %q", out, want)
		}
	}
	if errb.String() != "to-stderr\n" {
		t.Errorf("stderr %q", errb)
	}
	ups := f.sent("updateActivity")
	if end := content(ups[len(ups)-1]); end["subtitle"] != "Working 40%" {
		t.Errorf("end %v", end)
	}
}

// When the window changes, the command is told once its terminal has the new
// size: the real terminal's SIGWINCH may reach it before pushward has resized
// its terminal, and that terminal, nobody's controlling one, tells nobody.
// Here the real terminal is the test's pty, which tells nobody either, so the
// command hears of the change from pushward alone, and so do the processes it
// started, like a progress bar in a script or a make recipe.
func TestResizeReachesCommand(t *testing.T) {
	const listen = `trap 'stty size <&1; exit 0' WINCH; echo ready; while :; do sleep 0.1; done`
	for name, argv := range map[string][]string{
		"the command":          {"sh", "-c", listen},
		"a process it started": {"sh", "-c", `sh -c "$0"; exit $?`, listen},
	} {
		t.Run(name, func(t *testing.T) {
			master, tty, err := pty.Open()
			if err != nil {
				t.Skipf("no pty here: %v", err)
			}
			defer master.Close()
			defer tty.Close()
			if err := pty.Setsize(master, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
				t.Fatal(err)
			}
			wrote := make(chan string, 64)
			seen := &syncBuffer{wrote: wrote}
			go func() { _, _ = io.Copy(seen, master) }()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			r := &Runner{Stdin: strings.NewReader(""), Stdout: tty, Stderr: &syncBuffer{}, Reached: notReached}
			done := make(chan int, 1)
			go func() { done <- r.Run(ctx, argv) }()
			waitFor(t, wrote, "ready")
			if err := pty.Setsize(master, &pty.Winsize{Rows: 40, Cols: 100}); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(syscall.Getpid(), syscall.SIGWINCH); err != nil {
				t.Fatal(err)
			}
			waitFor(t, wrote, "40 100")
			if code := <-done; code != 0 {
				t.Errorf("exit %d", code)
			}
		})
	}
}

// Ctrl-C at the terminal reaches the command and pushward at once, and the
// command may be gone before pushward hears of it. The run ends as stopped all
// the same, grey and with no notification, whether the command dies of it or
// exits on it. A few runs each, since which comes first varies.
func TestTerminalCtrlC(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ script, want string }{
		"dies of it":  {`echo ready; exec sleep 30`, "130|Stopped (SIGINT)|0"},
		"exits on it": {`trap "exit 1" INT; echo ready; while :; do sleep 0.05; done`, "1|Stopped|0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for i := range 3 {
				if got := ctrlCInTerminal(t, self, tc.script); got != tc.want {
					t.Errorf("run %d: %q, want %q", i, got, tc.want)
				}
			}
		})
	}
}

// ctrlCInTerminal runs pushward run on script as the foreground job of a
// terminal of its own, presses Ctrl-C there once the script is ready and
// returns what runScript wrote.
func ctrlCInTerminal(t *testing.T, self, script string) string {
	t.Helper()
	r := pressCtrlC(t, exec.Command(self), script) // #nosec G204 -- the test binary
	if r.err != nil {
		t.Fatalf("helper: %v, terminal %q", r.err, r.shown)
	}
	return r.result
}

// terminalRun is how a process run by pressCtrlC ended.
type terminalRun struct {
	// err is what Wait returned.
	err error
	// shown is all the terminal showed.
	shown string
	// result is what runScript wrote, empty when it wrote nothing.
	result string
}

// pressCtrlC starts c, which runs the test binary as pushward run on script
// with env, as the foreground job of a terminal of its own, presses Ctrl-C
// there once the script is ready and waits for c to end.
func pressCtrlC(t *testing.T, c *exec.Cmd, script string, env ...string) terminalRun {
	t.Helper()
	master, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	defer master.Close()
	result := filepath.Join(t.TempDir(), "result")
	c.Env = append(append(os.Environ(), scriptEnv+"="+script, resultEnv+"="+result), env...)
	c.Stdin, c.Stdout, c.Stderr = tty, tty, tty
	// A session whose terminal is the pty: pushward and the command are its
	// foreground job, which Ctrl-C goes to.
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	_ = tty.Close()
	ready := make(chan struct{})
	shown := make(chan string, 1)
	go func() {
		var seen []byte
		buf := make([]byte, 4096)
		said := false
		for {
			n, err := master.Read(buf)
			seen = append(seen, buf[:n]...)
			if !said && bytes.Contains(seen, []byte("ready")) {
				said = true
				close(ready)
			}
			if err != nil {
				shown <- string(seen)
				return
			}
		}
	}()
	waited := make(chan error, 1)
	go func() { waited <- c.Wait() }()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		_ = c.Process.Kill()
		t.Fatal("the command never started")
	}
	if _, err := master.Write([]byte{3}); err != nil {
		t.Fatal(err)
	}
	var r terminalRun
	select {
	case r.err = <-waited:
	case <-time.After(15 * time.Second):
		_ = c.Process.Kill()
		t.Fatal("still running after Ctrl-C")
	}
	// The rest of the output, once no process holds the terminal.
	select {
	case r.shown = <-shown:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal is still open")
	}
	if b, err := os.ReadFile(result); err == nil { // #nosec G304 -- a file in the test's own temp dir
		r.result = string(b)
	}
	return r
}

// After Ctrl-C a script stops as it does with the command alone. A shell
// waits for the command Ctrl-C reached and stops only when the command died
// of it, where an exit of 130 says the command handled it: so once the card
// has ended, pushward dies of the SIGINT the command died of.
func TestCtrlCStopsScript(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("needs bash")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const script = `echo ready; exec sleep 30`
	for name, argv := range map[string][]string{
		"pushward run": {bash, "-c", `"$0"; echo "AFTER $?"`, self},
		"the command":  {bash, "-c", `sh -c "$0"; echo "AFTER $?"`, script},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for i := range 2 {
				r := pressCtrlC(t, exec.Command(argv[0], argv[1:]...), script, dieEnv+"=1") // #nosec G204 -- bash and the test binary
				if strings.Contains(r.shown, "AFTER") {
					t.Errorf("run %d: the script went on: %q", i, r.shown)
				}
				if ws, ok := waitStatus(r.err); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
					t.Errorf("run %d: bash ended with %v, want death by SIGINT", i, r.err)
				}
				if name == "pushward run" && r.result != "130|Stopped (SIGINT)|0" {
					t.Errorf("run %d: result %q", i, r.result)
				}
			}
		})
	}
}

// On a terminal the command stays in the terminal's foreground job with
// pushward, so a stop reaches the command once whoever sends it. Ctrl-C goes
// to the whole job, the command and the witness included, and pushward does
// not send a second one; that holds also when none of pushward's stdin,
// stdout and stderr is the terminal (pushward run ... </dev/null >log 2>&1 at
// a prompt). A SIGINT another process sends pushward alone (kill, timeout -s
// INT, an IDE's stop button) misses the witness, and pushward passes it on.
func TestInterruptReachesCommandOnce(t *testing.T) {
	if signal.Ignored(syscall.SIGINT) {
		t.Skip("started with SIGINT ignored, which the command inherits")
	}
	for name, interrupt := range map[string]func(*scriptRun, *os.File) error{
		"Ctrl-C": func(_ *scriptRun, master *os.File) error {
			_, err := master.Write([]byte{3})
			return err
		},
		"kill -INT pushward": func(h *scriptRun, _ *os.File) error {
			return syscall.Kill(h.cmd.Process.Pid, syscall.SIGINT)
		},
	} {
		t.Run(name, func(t *testing.T) {
			master, tty, err := pty.Open()
			if err != nil {
				t.Skipf("no pty here: %v", err)
			}
			defer master.Close()
			// The terminal echoes ^C, and a session leader's exit waits for
			// its terminal's output to be read.
			go func() { _, _ = io.Copy(io.Discard, master) }()
			const script = waitReady + `n=0; trap 'n=$((n+1))' INT; echo $$
while [ $n -eq 0 ]; do :; done
sleep 0.5; echo "interrupts $n"; exit $n`
			h := startScript(t, script, func(c *exec.Cmd) {
				// A session whose terminal is the pty, held on a descriptor
				// that is not stdin, stdout or stderr.
				c.ExtraFiles = []*os.File{tty}
				c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
			})
			_ = tty.Close()
			if pg, err := syscall.Getpgid(h.pid); err != nil || pg != h.cmd.Process.Pid {
				t.Errorf("the command is in process group %d (%v), not the terminal's foreground job %d", pg, err, h.cmd.Process.Pid)
			}
			if err := interrupt(h, master); err != nil {
				t.Fatal(err)
			}
			if got := h.finish(t); got != "1|Stopped|0" || !strings.Contains(h.out.String(), "interrupts 1") {
				t.Errorf("result %q, output %q", got, h.out)
			}
		})
	}
}
