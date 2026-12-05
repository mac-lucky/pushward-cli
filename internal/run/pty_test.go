//go:build darwin || linux

package run

import (
	"context"
	"io"
	"strings"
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
	r := &Runner{Call: f.call, Stdin: strings.NewReader(""), Stdout: tty, Stderr: errb, FromTerminal: func() bool { return false }}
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
