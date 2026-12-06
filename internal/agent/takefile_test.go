package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// Callers racing for one file: exactly one takes it, with what it held and
// when it was written, and the file is gone. Many rounds, since the race is
// narrow, each on a new name so a scanner holding an old one changes nothing.
func TestTakeFileOnce(t *testing.T) {
	dir := t.TempDir()
	for round := range 200 {
		path := filepath.Join(dir, fmt.Sprintf("marker-%d", round))
		if err := os.WriteFile(path, []byte("sess-1-abc"), 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		var took, whole atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wg.Go(func() {
				<-start
				if b, written, ok := takeFile(path); ok {
					took.Add(1)
					if string(b) == "sess-1-abc" && written.Equal(info.ModTime()) {
						whole.Add(1)
					}
				}
			})
		}
		close(start)
		wg.Wait()
		if took.Load() != 1 || whole.Load() != 1 {
			t.Fatalf("round %d: %d callers took the file, %d with its text and time; want one", round, took.Load(), whole.Load())
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("round %d: the file is still there: %v", round, err)
		}
	}
}
