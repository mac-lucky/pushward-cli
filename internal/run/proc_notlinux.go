//go:build unix && !linux

package run

import "syscall"

// dieWithParent has nothing to do: only Linux kills a child when its parent
// dies. A command left behind by a pushward killed outright loses the reader
// of its output, so its next write fails.
func dieWithParent(*syscall.SysProcAttr) (release func()) { return func() {} }
