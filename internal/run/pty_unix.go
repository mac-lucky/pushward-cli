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

// resize gives master the size of t and reports whether that changed it.
func resize(t, master *os.File) bool {
	ws, err := pty.GetsizeFull(t)
	if err != nil {
		return false
	}
	if old, err := pty.GetsizeFull(master); err == nil && *old == *ws {
		return false
	}
	return pty.Setsize(master, ws) == nil
}

// watchSize keeps the command's terminal the size of t as the window
// changes. The command hears of a change from the real terminal, maybe before
// its own has the new size, and its own tells nobody (it is no process's
// controlling terminal): so once it is resized, the command is told again.
func watchSize(t, master *os.File, p *os.Process) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	done, stopped := make(chan struct{}), make(chan struct{})
	changed := func() {
		if resize(t, master) {
			_ = p.Signal(syscall.SIGWINCH)
		}
	}
	go func() {
		defer close(stopped)
		// A change while the command was starting.
		changed()
		for {
			select {
			case <-ch:
				changed()
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
		<-stopped
	}
}
