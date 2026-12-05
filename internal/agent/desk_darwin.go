//go:build darwin

package agent

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/mac-lucky/pushward-cli/internal/pane"
)

// SystemIdle reads the Mac's idle time. macOS keeps the time since the last
// key, click or touch as IOHIDSystem's HIDIdleTime, and ioreg prints it,
// which spares an IOKit binding and cgo. Over SSH the Mac's own keyboard is
// not the user's, so the agent's terminal is read instead, as on Linux: the
// controlling terminal of the hook's parent, or of the first process above
// it that has one. That is the SSH login's terminal, or the tmux pane the
// agent runs in. SSH_TTY is not read: a tmux pane keeps the one of the login
// that started the server, which may be gone, its node reused by another.
func SystemIdle() Idler {
	var once sync.Once
	var tty string
	return func(ctx context.Context) (time.Duration, error) {
		// shortcut: a tmux session started over SSH and attached at the Mac
		// later keeps SSH_CONNECTION, so there only keys in the agent's
		// terminal count, not the mouse; also read HIDIdleTime if that bites.
		if os.Getenv("SSH_CONNECTION") != "" {
			once.Do(func() { tty = controllingTTY(ctx, os.Getppid(), psProc) })
			if tty != "" {
				if d, err := ttyIdle(tty, time.Now()); err == nil {
					return d, nil
				}
			}
		}
		out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-c", "IOHIDSystem", "-r", "-k", "HIDIdleTime", "-d", "1").Output()
		if err != nil {
			return 0, err
		}
		return parseHIDIdle(out)
	}
}

// SystemHoldIdle is nil on the Mac's own keyboard, which keys typed into a
// terminal do not touch. Over SSH, where the agent's terminal is read, it
// keeps that terminal's access time.
func SystemHoldIdle() IdleHold {
	if os.Getenv("SSH_CONNECTION") == "" {
		return nil
	}
	return func(ctx context.Context) func() {
		if tty := controllingTTY(ctx, os.Getppid(), psProc); tty != "" {
			return keepAtime(tty)
		}
		return func() {}
	}
}

// psProc reads one process's parent and terminal with ps.
func psProc(ctx context.Context, pid int) (int, string, error) {
	p, err := pane.ReadProc(ctx, pid)
	return p.PPID, p.TTY, err
}
