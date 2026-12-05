package pane

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
)

// Proc is one process as the process table shows it.
type Proc struct {
	PID, PPID int
	// PGID is the process's group, and TPGID the foreground group of its
	// controlling terminal, 0 or less for none.
	PGID, TPGID int
	// TTY is its controlling terminal as ps names it (ttys003), "" for none.
	TTY string
}

// ProcReader reads one process.
type ProcReader func(ctx context.Context, pid int) (Proc, error)

// ReadProc reads one process from this system's process table: with ps on
// macOS, from /proc on Linux, where TTY stays empty.
func ReadProc(ctx context.Context, pid int) (Proc, error) { return systemProc(ctx, pid) }

// parsePS reads what `ps -o ppid=,pgid=,tpgid=,tty= -p <pid>` prints.
func parsePS(pid int, out []byte) (Proc, error) {
	f := strings.Fields(string(out))
	if len(f) != 4 {
		return Proc{}, errors.New("no ppid, pgid, tpgid and tty in what ps printed")
	}
	var n [3]int
	for i := range n {
		v, err := strconv.Atoi(f[i])
		if err != nil {
			return Proc{}, err
		}
		n[i] = v
	}
	p := Proc{PID: pid, PPID: n[0], PGID: n[1], TPGID: n[2]}
	if tty := strings.TrimPrefix(f[3], "/dev/"); strings.HasPrefix(tty, "tty") || strings.HasPrefix(tty, "pts/") {
		p.TTY = tty
	}
	return p, nil
}

// parseStat reads /proc/<pid>/stat. The command name in parentheses may hold
// spaces and parentheses itself, so the fields count from the last ')'. The
// terminal's name is not there, only its device number, so TTY stays empty.
func parseStat(pid int, stat []byte) (Proc, error) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return Proc{}, errors.New("no command name in the stat file")
	}
	// state ppid pgrp session tty_nr tpgid ...
	f := strings.Fields(string(stat[i+1:]))
	if len(f) < 6 {
		return Proc{}, errors.New("too few fields in the stat file")
	}
	var n [3]int
	for k, at := range []int{1, 2, 5} {
		v, err := strconv.Atoi(f[at])
		if err != nil {
			return Proc{}, err
		}
		n[k] = v
	}
	return Proc{PID: pid, PPID: n[0], PGID: n[1], TPGID: n[2]}, nil
}

// sameTTY reports whether two names are one terminal, with or without
// /dev/ in front.
func sameTTY(a, b string) bool {
	a, b = strings.TrimPrefix(a, "/dev/"), strings.TrimPrefix(b, "/dev/")
	return a != "" && a == b
}
