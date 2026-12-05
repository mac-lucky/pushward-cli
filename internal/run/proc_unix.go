//go:build unix

package run

import (
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// stopSignals are passed on to the command, which decides how to stop.
// SIGQUIT (Ctrl-\) is among them, or Go's default for it would dump
// pushward's goroutines and leave the command running.
var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT}

// terminate is what a cancelled run sends the command.
var terminate os.Signal = syscall.SIGTERM

// ownGroup reports whether the command gets a process group of its own: when
// pushward has no controlling terminal (CI, cron, a service). A stop sent to
// the whole group pushward is in, as GitLab Runner cancels a job, then
// reaches the command only through pushward, once. With a terminal the
// command stays in pushward's group, the terminal's job, so it can read the
// terminal and Ctrl-C reaches it.
func ownGroup() bool {
	tty, _ := controllingTerminal()
	return !tty
}

// isolate starts the command in a process group of its own. release is for
// once the command has been waited for.
func isolate(cmd *exec.Cmd) (release func()) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return dieWithParent(cmd.SysProcAttr)
}

// send sends sig to the command, and to every process in its group when the
// group is its own: they are the ones a signal to pushward's group reached
// before.
func send(p *os.Process, own bool, sig os.Signal) {
	if s, ok := sig.(syscall.Signal); ok && own {
		_ = syscall.Kill(-p.Pid, s)
		return
	}
	_ = p.Signal(sig)
}

// delivered guesses, with no witness to tell, whether sig reached the command
// as well as pushward: Ctrl-C and Ctrl-\ do when the command shares
// pushward's group and that is the terminal's foreground job, which the
// terminal sends them to. A SIGINT another process sent pushward alone looks
// the same, and is not passed on.
func delivered(own bool, sig os.Signal) bool {
	return !own && (sig == syscall.SIGINT || sig == syscall.SIGQUIT) && terminalSentInterrupt()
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

// controllingTerminal reports whether pushward has a controlling terminal,
// whichever of its stdin, stdout and stderr are on it, and whether pushward is
// in that terminal's foreground process group, the group Ctrl-C and Ctrl-\ go
// to.
func controllingTerminal() (tty, foreground bool) {
	fd, err := unix.Open("/dev/tty", unix.O_RDONLY|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return false, false
	}
	defer func() { _ = unix.Close(fd) }()
	fg, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
	if err != nil {
		return true, false
	}
	pg, err := unix.Getpgid(0)
	return true, err == nil && fg == pg
}

// terminalSentInterrupt reports whether pushward, and with it the command,
// is in the foreground process group of its terminal.
func terminalSentInterrupt() bool {
	_, fg := controllingTerminal()
	return fg
}

// quietPipe keeps a write to a closed stdout from killing pushward with
// SIGPIPE, so the write fails instead and pump passes that on to the
// command. A handled signal goes back to its default in the command.
func quietPipe() (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	return func() { signal.Stop(ch) }
}

// dieSignals are the deaths of the command pushward dies of in turn. SIGQUIT
// is not among them, as Go's default for it dumps pushward's goroutines, nor
// SIGPIPE, SIGKILL or a crash: for those pushward exits 128 plus the signal.
var dieSignals = []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}

// dieOf sends pushward the signal the command died of, with Go's default for
// it back, which dies of it. It returns when pushward ignores the signal, or
// lives on all the same.
func dieOf(ps *os.ProcessState) {
	ws, ok := ps.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || !slices.Contains(dieSignals, ws.Signal()) || signal.Ignored(ws.Signal()) {
		return
	}
	signal.Reset(ws.Signal())
	if syscall.Kill(syscall.Getpid(), ws.Signal()) == nil {
		// Another thread may take the signal: give it a moment. As PID 1,
		// which signals with the default action do not reach, Go exits 128
		// plus the signal itself.
		time.Sleep(200 * time.Millisecond)
	}
}

// deathSignal is the signal the command died of, nil when it exited.
func deathSignal(ps *os.ProcessState) os.Signal {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return ws.Signal()
	}
	return nil
}

// exitStatus is the exit code to leave with, 128 plus the signal as a shell
// has it for a command that died of one, and the signal's name.
func exitStatus(ps *os.ProcessState) (int, string) {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal()), unix.SignalName(ws.Signal())
	}
	return ps.ExitCode(), ""
}
