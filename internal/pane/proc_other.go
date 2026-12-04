//go:build !darwin && !linux

package pane

import (
	"context"
	"errors"
)

// systemProc reads nothing here: Detect finds no pane on this system.
func systemProc(context.Context, int) (Proc, error) {
	return Proc{}, errors.New("no process table to read here")
}
