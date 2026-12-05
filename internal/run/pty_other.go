//go:build !darwin && !linux

package run

import (
	"errors"
	"os"
)

// openPTY: elsewhere the command writes to pipes, as it does when stdout is
// not a terminal.
func openPTY(*os.File) (master, tty *os.File, err error) {
	return nil, nil, errors.ErrUnsupported
}

func watchSize(_, _ *os.File, _ *os.Process) func() { return func() {} }
