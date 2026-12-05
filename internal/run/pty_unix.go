//go:build darwin || linux

package run

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/creack/pty"
)

// openPTY opens a pseudo-terminal the size of t for the command's output.
// The command keeps pushward's controlling terminal, process group and
// stdin: only its stdout (and stderr) is the new terminal.
func openPTY(t *os.File) (master, tty *os.File, err error) {
	if master, tty, err = pty.Open(); err != nil {
		return nil, nil, err
	}
	resize(t, master)
	return master, tty, nil
}

func resize(t, master *os.File) {
	if ws, err := pty.GetsizeFull(t); err == nil {
		_ = pty.Setsize(master, ws)
	}
}

// watchSize keeps the command's terminal the size of t as the window
// changes.
func watchSize(t, master *os.File) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-ch:
				resize(t, master)
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}
