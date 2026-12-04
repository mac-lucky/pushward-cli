//go:build linux

package pane

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
)

// systemProc reads one process from /proc.
func systemProc(_ context.Context, pid int) (Proc, error) {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")) // #nosec G304 -- a file under /proc
	if err != nil {
		return Proc{}, err
	}
	return parseStat(pid, stat)
}
