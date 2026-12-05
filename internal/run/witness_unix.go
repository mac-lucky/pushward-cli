//go:build unix

package run

import (
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

const (
	// witnessEnv makes pushward the witness of another one's run.
	witnessEnv = "PUSHWARD_RUN_SIGNAL_WITNESS"
	// witnessName is the witness's name in ps, pgrep and pkill. It does not
	// say pushward: a pkill meant for pushward that reached the witness too
	// would read as a stop to the whole group, and not be passed on.
	witnessName = "signal-witness"
	// witnessReady is what the witness writes once it listens; after it, the
	// number of each signal it gets.
	witnessReady = 0
)

func init() {
	if os.Getenv(witnessEnv) == "1" {
		beWitness()
		os.Exit(0)
	}
}

// beWitness listens for the stop signals pushward passes on, except those
// pushward was started with ignored, and writes each to stdout until stdin
// ends.
func beWitness() {
	inheritIgnored()
	var listen []os.Signal
	for _, s := range stopSignals {
		if !signal.Ignored(s) {
			listen = append(listen, s)
		}
	}
	ch := make(chan os.Signal, 16)
	if len(listen) > 0 {
		signal.Notify(ch, listen...)
	}
	if _, err := os.Stdout.Write([]byte{witnessReady}); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}()
	for sig := range ch {
		if s, ok := sig.(syscall.Signal); ok && s > 0 && s < 256 {
			if _, err := os.Stdout.Write([]byte{byte(s)}); err != nil { // #nosec G115 -- checked to fit a byte above
				return
			}
		}
	}
}

// startWitness starts a witness in process group pgid, or pushward's for 0,
// and returns nil when it cannot. onReady, when set, is called once the
// witness listens.
func startWitness(pgid int, onReady func()) *witness {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	dir, err := os.MkdirTemp("", "pushward-run-")
	if err != nil {
		return nil
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// ps and pkill take a process's name from the path it was started
	// with, so the witness is started through a link of its own name.
	path := filepath.Join(dir, witnessName)
	if err := os.Symlink(self, path); err != nil {
		return nil
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		return nil
	}
	cmd := &exec.Cmd{Path: path, Args: []string{witnessName}, Env: []string{witnessEnv + "=1"}, Stdin: inR, Stdout: outW} // #nosec G204 -- pushward's own binary
	if pgid != 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	}
	err = cmd.Start()
	_ = inR.Close()
	_ = outW.Close()
	if err != nil {
		_ = inW.Close()
		_ = outR.Close()
		return nil
	}
	w := newWitness(inW)
	w.onReady = onReady
	go func() {
		buf := make([]byte, 16)
		for {
			n, err := outR.Read(buf)
			for _, b := range buf[:n] {
				if b == witnessReady {
					w.listening()
				} else {
					w.got(syscall.Signal(b))
				}
			}
			if err != nil {
				break
			}
		}
		_ = outR.Close()
		w.ended()
		_ = cmd.Wait()
	}()
	return w
}
