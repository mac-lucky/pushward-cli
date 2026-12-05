// Package pane drives the terminal pane a coding agent runs in, in Rex or
// cmux: it reads Claude Code's plan dialog off the pane and types an answer
// into it, the keys a person at the keyboard would press.
//
// A pane is found from the hook's environment, and nothing is read or typed
// before Verify has checked that the program in the pane's foreground is the
// agent that ran the hook. Text read off a pane and text typed into it never
// go into an error or a log.
package pane

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// The named keys Key takes; any other key is one character, typed as it is.
const (
	KeyUp    = "up"
	KeyEnter = "enter"
)

// Host is one terminal pane.
type Host interface {
	// Read returns the end of the pane's screen as text, a line per row.
	Read(ctx context.Context) (string, error)
	// Key presses one key: a single character, or KeyUp or KeyEnter.
	Key(ctx context.Context, key string) error
	// Paste types text as one bracketed paste, with no Enter after it.
	Paste(ctx context.Context, text string) error
}

// Pane is the pane of a terminal multiplexer that the hook's environment
// names.
type Pane interface {
	Host
	// String names the pane: "Rex block <id>" or "cmux surface <id>".
	String() string
	// Verify returns nil when the program in the pane's foreground is the
	// agent that ran this hook, or a program it started. A Claude Code
	// inside tmux or ssh in the pane is not.
	Verify(ctx context.Context) error
}

// ErrNoRexCLI is what Detect returns for a Rex pane when no rex CLI is
// found: the pane cannot be read.
var ErrNoRexCLI = errors.New("no rex CLI found")

// errNotAgent is a pane whose foreground is not the hook's agent.
var errNotAgent = errors.New("the pane's foreground is not the agent that ran the hook")

// hookDepth is how far up its parents the hook looks for its agent: Claude
// Code runs a hook's command through a shell, which may exec the program.
const hookDepth = 2

// System is what finding and checking a pane reads. The zero value reads this
// process's environment and process table and runs the terminals' own tools;
// tests replace parts of it.
type System struct {
	// Getenv reads the hook's environment; nil reads the process's own.
	Getenv func(string) string
	// LookPath finds a program on PATH; nil is exec.LookPath.
	LookPath func(string) (string, error)
	// Exists reports whether a file is there; nil asks os.Stat.
	Exists func(string) bool
	// GOOS is the system the hook runs on; "" is runtime.GOOS.
	GOOS string
	// PID is the hook's own process; 0 is os.Getpid().
	PID int
	// Proc reads one process; nil reads the process table.
	Proc ProcReader
	// Exec runs a program with stdin and returns what it printed; nil runs
	// it with os/exec.
	Exec func(ctx context.Context, stdin, name string, args ...string) ([]byte, error)
	// Dial connects to a Unix socket; nil dials it with net.
	Dial func(ctx context.Context, path string) (net.Conn, error)
}

func (s System) getenv(key string) string {
	if s.Getenv != nil {
		return s.Getenv(key)
	}
	return os.Getenv(key)
}

func (s System) goos() string {
	if s.GOOS != "" {
		return s.GOOS
	}
	return runtime.GOOS
}

func (s System) pid() int {
	if s.PID != 0 {
		return s.PID
	}
	return os.Getpid()
}

func (s System) proc() ProcReader {
	if s.Proc != nil {
		return s.Proc
	}
	return systemProc
}

func (s System) exists(path string) bool {
	if s.Exists != nil {
		return s.Exists(path)
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (s System) lookPath(name string) (string, error) {
	if s.LookPath != nil {
		return s.LookPath(name)
	}
	return exec.LookPath(name)
}

// Detect finds the pane the hook's environment names: a Rex block
// (REX_BLOCK) where the rex CLI is found, else a cmux surface
// (CMUX_SURFACE_ID). It returns nil and no error where neither is set, and
// nil with ErrNoRexCLI for a Rex block with no CLI to reach it. Rex runs on
// macOS and Linux and cmux on macOS; anywhere else there is no pane.
func (s System) Detect() (Pane, error) {
	goos := s.goos()
	if goos != "darwin" && goos != "linux" {
		return nil, nil
	}
	var err error
	if block := strings.TrimSpace(s.getenv("REX_BLOCK")); block != "" {
		if bin := s.rexBinary(goos); bin != "" {
			return &rexPane{sys: s, bin: bin, block: block}, nil
		}
		err = ErrNoRexCLI
	}
	if surface := strings.TrimSpace(s.getenv("CMUX_SURFACE_ID")); surface != "" && goos == "darwin" {
		return &cmuxPane{sys: s, socket: s.cmuxSocket(), surface: surface}, nil
	}
	return nil, err
}

// rexApp is where the Rex app on macOS keeps the CLI it updates, which is
// not on PATH unless the user put it there.
const rexApp = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"

// rexBinary is the rex CLI: the one on PATH, else the Rex app's own on
// macOS; "" for none.
func (s System) rexBinary(goos string) string {
	if bin, err := s.lookPath("rex"); err == nil {
		return bin
	}
	if goos != "darwin" {
		return ""
	}
	home := s.getenv("HOME")
	if home == "" {
		return ""
	}
	if bin := filepath.Join(home, rexApp); s.exists(bin) {
		return bin
	}
	return ""
}

// agent is the agent that ran the hook: the nearest of the hook's parents,
// as far as hookDepth, that leads its process group on a terminal. The shell
// the hook runs in is in the agent's group or has no terminal, so it is
// passed over, and a shell with job control starts the agent as a group of
// its own, so the shell above the agent is never taken for it.
func (s System) agent(ctx context.Context) (Proc, error) {
	read := s.proc()
	p, err := read(ctx, s.pid())
	if err != nil {
		return Proc{}, err
	}
	for range hookDepth {
		if p.PPID <= 1 {
			break
		}
		if p, err = read(ctx, p.PPID); err != nil {
			return Proc{}, err
		}
		if p.PID == p.PGID && p.TPGID > 0 {
			return p, nil
		}
	}
	return Proc{}, errNotAgent
}
