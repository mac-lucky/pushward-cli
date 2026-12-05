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
// controlling terminal): so once it is resized, the command is told again,
// and so is every process it started.
func watchSize(t, master *os.File, p *os.Process) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	done, stopped := make(chan struct{}), make(chan struct{})
	changed := func() {
		if resize(t, master) {
			tellResized(p)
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

// tellResized sends SIGWINCH to pushward's process group, where the command
// and what it starts (a script's progress bar, a make recipe) are, as the real
// terminal does; pushward hears it too and finds the size unchanged. A command
// that leads a group of its own is told with that group instead, and one that
// has left for another group is told on its own.
func tellResized(p *os.Process) {
	pg, err := syscall.Getpgid(p.Pid)
	if err == nil && pg == p.Pid {
		_ = syscall.Kill(-pg, syscall.SIGWINCH)
		return
	}
	_ = syscall.Kill(0, syscall.SIGWINCH)
	if err != nil || pg != syscall.Getpgrp() {
		_ = p.Signal(syscall.SIGWINCH)
	}
}
