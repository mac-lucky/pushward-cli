package run

import (
	"io"
	"os"
	"slices"
	"sync"
	"time"
)

// witnessWindow is how far apart pushward and its witness may hear of one
// signal sent to both, and so how long pushward waits for the witness before
// it passes a signal on.
const witnessWindow = time.Second

// witness is a process pushward starts in the command's process group that
// does nothing but listen for stop signals and say which ones it got. A
// signal pushward gets that the witness got too was sent to the command's
// group (the terminal's Ctrl-C, a kill to the group) or to every process (a
// service manager, a process-tree killer): the command has it already, and a
// second one could cut its cleanup short (terraform stops at once on a second
// interrupt). One the witness did not get was sent to pushward alone, and
// pushward passes it on.
type witness struct {
	// in is the witness's stdin: closing it ends the witness.
	in io.Closer
	// onReady, when set, is called once the witness listens.
	onReady func()

	mu sync.Mutex
	// ready is set once the witness listens, gone once it has ended.
	ready, gone bool
	// heard are the signals it got that no signal of pushward's matched yet,
	// and echoes the ones pushward sent the whole group, which it gets too.
	heard, echoes []heardSignal
	// changed is closed and replaced whenever one of the above changes.
	changed chan struct{}
}

type heardSignal struct {
	sig os.Signal
	at  time.Time
}

func newWitness(in io.Closer) *witness {
	return &witness{in: in, changed: make(chan struct{})}
}

// close ends the witness. Its reader reaps it once it has gone.
func (w *witness) close() {
	if w != nil {
		_ = w.in.Close()
	}
}

// listening marks the witness ready.
func (w *witness) listening() {
	w.mu.Lock()
	w.ready = true
	w.wake()
	w.mu.Unlock()
	if w.onReady != nil {
		w.onReady()
	}
}

// got records a signal the witness got: an echo of one pushward sent the
// group, or one from outside.
func (w *witness) got(sig os.Signal) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	w.expire(now)
	if i := slices.IndexFunc(w.echoes, func(h heardSignal) bool { return h.sig == sig }); i >= 0 {
		w.echoes = slices.Delete(w.echoes, i, i+1)
		return
	}
	w.heard = append(w.heard, heardSignal{sig, now})
	w.wake()
}

// ended marks the witness gone.
func (w *witness) ended() {
	w.mu.Lock()
	w.gone = true
	w.wake()
	w.mu.Unlock()
}

// sending tells the witness's books that pushward is about to send sig to the
// command's whole group, the witness included.
func (w *witness) sending(sig os.Signal) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.echoes = append(w.echoes, heardSignal{sig, time.Now()})
}

// reached reports whether sig, which pushward got at at, reached the witness
// too, waiting for it until at plus wait. known is false while the witness
// cannot tell: before it listens, and once it has gone.
func (w *witness) reached(sig os.Signal, at time.Time, wait time.Duration) (yes, known bool) {
	if w == nil {
		return false, false
	}
	deadline := at.Add(wait)
	for {
		w.mu.Lock()
		if !w.ready {
			w.mu.Unlock()
			return false, false
		}
		now := time.Now()
		w.expire(now)
		since := at.Add(-witnessWindow)
		if i := slices.IndexFunc(w.heard, func(h heardSignal) bool { return h.sig == sig && !h.at.Before(since) }); i >= 0 {
			w.heard = slices.Delete(w.heard, i, i+1)
			w.mu.Unlock()
			return true, true
		}
		gone, changed := w.gone, w.changed
		w.mu.Unlock()
		if gone {
			return false, false
		}
		if !now.Before(deadline) {
			return false, true
		}
		t := time.NewTimer(deadline.Sub(now))
		select {
		case <-changed:
		case <-t.C:
		}
		t.Stop()
	}
}

// expire forgets what is too old to match. The caller holds mu.
func (w *witness) expire(now time.Time) {
	old := func(h heardSignal) bool { return now.Sub(h.at) > 2*witnessWindow }
	w.heard = slices.DeleteFunc(w.heard, old)
	w.echoes = slices.DeleteFunc(w.echoes, old)
}

// wake tells whoever waits in reached that something changed. The caller
// holds mu.
func (w *witness) wake() {
	close(w.changed)
	w.changed = make(chan struct{})
}
