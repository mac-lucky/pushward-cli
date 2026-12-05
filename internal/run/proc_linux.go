//go:build linux

package run

import (
	"runtime"
	"syscall"
)

// dieWithParent has the kernel kill the command when pushward dies first. In
// a group of its own the command is out of reach of a CI runner's last
// SIGKILL to the job's group, which kills pushward; this kills the command
// along with it, as that SIGKILL did without pushward. The kernel sends it
// when the thread that started the command ends, so that thread stays with
// this goroutine until release.
func dieWithParent(a *syscall.SysProcAttr) (release func()) {
	runtime.LockOSThread()
	a.Pdeathsig = syscall.SIGKILL
	return runtime.UnlockOSThread
}
