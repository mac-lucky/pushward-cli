//go:build unix

package run

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// stopSignals are passed on to the command, which decides how to stop.
var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}

// terminate is what a cancelled run sends the command.
var terminate os.Signal = syscall.SIGTERM

// forward passes sig on to the command. An interrupt from the terminal is
// not: Ctrl-C reaches every process in the terminal's foreground group, the
// command included, and a second one could cut its cleanup short.
func forward(p *os.Process, sig os.Signal, fromTerminal func() bool) {
	if sig == syscall.SIGINT && fromTerminal() {
		return
	}
	_ = p.Signal(sig)
}

// terminalSentInterrupt reports whether pushward, and with it the command,
// is in the foreground process group of its terminal, the group Ctrl-C goes
// to.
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
