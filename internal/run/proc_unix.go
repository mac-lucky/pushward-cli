//go:build unix

package run

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// stopSignals are passed on to the command, which decides how to stop.
// SIGQUIT (Ctrl-\) is among them, or Go's default for it would dump
// pushward's goroutines and leave the command running.
var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// terminate is what a cancelled run sends the command.
var terminate os.Signal = syscall.SIGTERM

// forward passes sig on to the command. Ctrl-C and Ctrl-\ from the terminal
// are not: the terminal sends them to every process in its foreground group,
// the command included, and a second one could cut its cleanup short.
func forward(p *os.Process, sig os.Signal, fromTerminal func() bool) {
	if (sig == syscall.SIGINT || sig == syscall.SIGQUIT) && fromTerminal() {
		return
	}
	_ = p.Signal(sig)
}

// inheritIgnored ignores SIGQUIT when pushward was started with SIGINT
// ignored. A shell starts a background job with both ignored (POSIX), and Go
// reports only the SIGINT, so the command inherits both, as it would without
// pushward.
func inheritIgnored() {
	if signal.Ignored(syscall.SIGINT) {
		signal.Ignore(syscall.SIGQUIT)
	}
}

// terminalSentInterrupt reports whether pushward, and with it the command,
// is in the foreground process group of its terminal, the group Ctrl-C and
// Ctrl-\ go to.
func terminalSentInterrupt() bool {
	for _, fd := range []int{0, 1, 2} {
		if fg, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP); err == nil {
			return fg == syscall.Getpgrp()
		}
	}
	return false
}

// quietPipe keeps a write to a closed stdout from killing pushward with
// SIGPIPE, so the write fails instead and pump passes that on to the
// command. A handled signal goes back to its default in the command.
func quietPipe() (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	return func() { signal.Stop(ch) }
}

// exitStatus is the exit code to leave with, 128 plus the signal as a shell
// has it for a command that died of one, and the signal's name.
func exitStatus(ps *os.ProcessState) (int, string) {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), unix.SignalName(ws.Signal())
	}
	return ps.ExitCode(), ""
}
