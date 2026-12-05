//go:build !unix

package run

import "os"

// stopSignals: Ctrl-C, which the console sends to the command as well.
var stopSignals = []os.Signal{os.Interrupt}

var terminate = os.Kill

// forward has nothing to do: the console delivers Ctrl-C to every process
// attached to it, the command included.
func forward(*os.Process, os.Signal, func() bool) {}

func terminalSentInterrupt() bool { return true }

func inheritIgnored() {}

func quietPipe() func() { return func() {} }

func exitStatus(ps *os.ProcessState) (int, string) {
	return ps.ExitCode(), ""
}
