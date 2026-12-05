//go:build unix

package cmd

import (
	"bytes"
	"context"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// lockedBuffer tells ready when a write first holds the marker.
type lockedBuffer struct {
	mu     sync.Mutex
	b      bytes.Buffer
	marker string
	ready  chan struct{}
	once   sync.Once
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.b.Write(p)
	if strings.Contains(l.b.String(), l.marker) {
		l.once.Do(func() { close(l.ready) })
	}
	return n, err
}

// SIGTERM to pushward reaches the command; pushward waits for it, ends the
// card as stopped and exits like the command.
func TestRunSIGTERM(t *testing.T) {
	f, srv := newFake(t)
	runRoutes(f, "run-term")
	// The test process takes SIGTERM too, so it lives whatever run does.
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	defer signal.Stop(term)

	out := &lockedBuffer{marker: "ready", ready: make(chan struct{})}
	done := make(chan result, 1)
	go func() {
		done <- runApp(t, srv, nil, "", func(a *App) { a.Stdout = out; a.Context = context.Background() },
			"run", "--slug", "run-term", "--", "sh", "-c", "echo ready; exec sleep 30")
	}()
	select {
	case <-out.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("the command never started")
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("still running after SIGTERM")
	}
	if r.code != 128+int(syscall.SIGTERM) {
		t.Fatalf("exit %d stderr %q", r.code, r.stderr)
	}
	f.mu.Lock()
	last := f.calls[len(f.calls)-1]
	f.mu.Unlock()
	if last.Body["state"] != "ended" || !strings.HasPrefix(str(last.Body, "content", "state"), "Stopped (SIGTERM) after ") {
		t.Errorf("end %+v", last)
	}
	if len(sentTo(f, "POST", "/notifications")) != 0 {
		t.Error("a stop sent a notification")
	}
}
