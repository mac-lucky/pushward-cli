//go:build !unix

package run

import (
	"os"
	"os/exec"
)

// stopSignals: Ctrl-C, which the console sends to the command as well.
var stopSignals = []os.Signal{os.Interrupt}

var terminate = os.Kill

// ownGroup is false: Windows has no process groups to keep apart.
func ownGroup() bool { return false }

func isolate(*exec.Cmd) func() { return func() {} }

func send(p *os.Process, _ bool, sig os.Signal) { _ = p.Signal(sig) }

// forward has nothing to do: the console delivers Ctrl-C to every process
// attached to it, the command included.
func forward(*os.Process, bool, os.Signal, func() bool) {}

func terminalSentInterrupt() bool { return true }

func inheritIgnored() {}

func quietPipe() func() { return func() {} }

func exitStatus(ps *os.ProcessState) (int, string) {
	return ps.ExitCode(), ""
}

func dieOf(*os.ProcessState) {}
