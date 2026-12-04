//go:build darwin

package pane

import (
	"context"
	"os/exec"
	"strconv"
)

// systemProc reads one process with ps, which spares a sysctl binding.
func systemProc(ctx context.Context, pid int) (Proc, error) {
	out, err := exec.CommandContext(ctx, "/bin/ps", "-o", "ppid=,pgid=,tpgid=,tty=", "-p", strconv.Itoa(pid)).Output() // #nosec G204 -- a pid
	if err != nil {
		return Proc{}, err
	}
	return parsePS(pid, out)
}
