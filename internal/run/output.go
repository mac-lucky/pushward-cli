package run

import (
	"bytes"
	"io"
	"strings"
	"sync"

	"github.com/mac-lucky/pushward-cli/internal/cardtext"
)

const (
	// maxSegment bounds the text kept of the line being written. The card
	// shows a few hundred runes of it at most.
	maxSegment = 4 << 10
	// maxEscape bounds an escape string (OSC, DCS) that never ends, after
	// which the bytes count as text again.
	maxEscape = 4 << 10
	// maxLine bounds a line a progress parser collects. A longer one goes
	// through as it is and is not parsed.
	maxLine = 1 << 20
	// recentLines is how many finished lines a notification quotes, before
	// the one still being written.
	recentLines = 5
)

// outputLog is what the command printed, as far as the card needs it: the
// latest line and the last few finished ones, terminal escapes taken out and
// the body of a private key masked.
type outputLog struct {
	mu     sync.Mutex
	line   string
	recent []string
	// parse reads the progress, from stdout's lines in its format and, for
	// a lineWatcher, from every line printed, blank ones too.
	parse parser
	// keys masks a private key printed line by line, which the masking of
	// the card's text, a few lines at a time, would miss once its BEGIN line
	// is out of sight.
	keys cardtext.KeyLines
	// changed is signalled after every write, so the card looks again.
	changed chan struct{}
}

func newOutputLog() *outputLog {
	return &outputLog{changed: make(chan struct{}, 1)}
}

func (l *outputLog) finished(s string) {
	s = l.keys.Line(s)
	if w, ok := l.parse.(lineWatcher); ok {
		w.printed(s)
	}
	l.line = s
	if s == cardtext.Masked && len(l.recent) > 0 && l.recent[len(l.recent)-1] == s {
		// One *** stands for the whole key.
		return
	}
	if len(l.recent) == recentLines {
		copy(l.recent, l.recent[1:])
		l.recent = l.recent[:recentLines-1]
	}
	l.recent = append(l.recent, s)
}

// blank hands a blank line to a lineWatcher; the card keeps none.
func (l *outputLog) blank() {
	if w, ok := l.parse.(lineWatcher); ok {
		w.printed("")
	}
}

// partial records the line being written.
func (l *outputLog) partial(s string) {
	if l.keys.InKey() {
		s = cardtext.Masked
	}
	l.line = s
}

func (l *outputLog) notify() {
	select {
	case l.changed <- struct{}{}:
	default:
	}
}

// snapshot returns the latest line, the finished lines and what the parser
// read, all copied.
func (l *outputLog) snapshot() (line string, recent []string, p *progress) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.parse != nil {
		p = l.parse.progress()
	}
	return l.line, append([]string(nil), l.recent...), p
}

type escState int

const (
	escNone escState = iota
	escStart
	escInter
	escCSI
	escString
	escStringEnd
)

// scanner reads one output stream the way a terminal shows it: escape
// sequences and control characters dropped, and of a line redrawn with
// carriage returns (a progress bar) only its last drawing.
type scanner struct {
	log *outputLog
	esc escState
	// escLen counts the bytes of an escape string.
	escLen int
	// seg is the text since the last carriage return or newline, and prev
	// the last non-blank one before it on the same line.
	seg  []byte
	prev string
}

// feed reads b. The caller holds log.mu.
func (s *scanner) feed(b []byte) {
	for _, c := range b {
		switch s.esc {
		case escStart:
			switch {
			case c == '[':
				s.esc = escCSI
			case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
				s.esc, s.escLen = escString, 0
			case c >= 0x20 && c <= 0x2f:
				s.esc = escInter
			default:
				s.esc = escNone
			}
			continue
		case escInter:
			if c < 0x20 || c > 0x2f {
				s.esc = escNone
			}
			continue
		case escCSI:
			if c >= 0x40 && c <= 0x7e {
				s.esc = escNone
			} else if c == 0x1b {
				s.esc = escStart
			}
			continue
		case escString:
			s.escLen++
			switch {
			case c == 0x07:
				s.esc = escNone
			case c == 0x1b:
				s.esc = escStringEnd
			case s.escLen > maxEscape:
				s.esc = escNone
			}
			continue
		case escStringEnd:
			s.esc = escNone
			if c == '\\' {
				continue
			}
		}
		switch {
		case c == 0x1b:
			s.esc = escStart
		case c == '\n':
			line := s.text()
			s.seg, s.prev = s.seg[:0], ""
			if line != "" {
				s.log.finished(line)
			} else {
				s.log.blank()
			}
		case c == '\r':
			if t := strings.TrimSpace(string(s.seg)); t != "" {
				s.prev = t
			}
			s.seg = s.seg[:0]
		case c == '\t':
			s.add(' ')
		case c < 0x20 || c == 0x7f:
		default:
			s.add(c)
		}
	}
	if t := s.text(); t != "" {
		s.log.partial(t)
	}
}

func (s *scanner) add(c byte) {
	if len(s.seg) < maxSegment {
		s.seg = append(s.seg, c)
	}
}

// text is what the terminal shows of the current line: the segment being
// written, or the last drawing before a carriage return when that is blank.
func (s *scanner) text() string {
	if t := strings.TrimSpace(strings.ToValidUTF8(string(s.seg), "")); t != "" {
		return t
	}
	return strings.ToValidUTF8(s.prev, "")
}

// stream passes one output stream of the command through to the user and
// into the log. On stdout a progress parser can stand in between: it reads
// whole lines and prints the human text of the ones it knows in their place,
// or with raw only reads along.
type stream struct {
	log   *outputLog
	out   io.Writer
	scan  scanner
	parse parser
	raw   bool

	// line is the parser's line being collected; pass means the current
	// line goes through as it comes.
	line []byte
	pass bool
}

func newStream(log *outputLog, out io.Writer, parse parser, raw bool) *stream {
	return &stream{log: log, out: out, scan: scanner{log: log}, parse: parse, raw: raw}
}

func (s *stream) Write(p []byte) (int, error) {
	s.log.mu.Lock()
	var outs [][]byte
	switch {
	case s.parse == nil:
		outs = append(outs, p)
		s.scan.feed(p)
	case s.raw:
		outs = append(outs, p)
		s.collect(p, nil)
	default:
		outs = s.collect(p, outs)
	}
	s.log.mu.Unlock()
	s.log.notify()
	for _, b := range outs {
		if len(b) == 0 {
			continue
		}
		if _, err := s.out.Write(b); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// collect splits p into lines for the parser and returns outs with what to
// print appended; with raw nothing is, since p went out as it is.
func (s *stream) collect(p []byte, outs [][]byte) [][]byte {
	emit := !s.raw
	for len(p) > 0 {
		if len(s.line) == 0 && !s.pass && !s.parse.candidate(p[:1]) {
			s.pass = true
		}
		chunk := p
		i := bytes.IndexByte(p, '\n')
		if i >= 0 {
			chunk = p[:i+1]
		}
		p = p[len(chunk):]
		switch {
		case s.pass:
			if emit {
				outs = append(outs, chunk)
			}
			s.scan.feed(chunk)
			s.pass = i < 0
		case i < 0 && len(s.line)+len(chunk) > maxLine:
			// Too long for a line of the format: through as it is.
			if emit {
				outs = append(outs, bytes.Clone(s.line), chunk)
			}
			s.scan.feed(s.line)
			s.scan.feed(chunk)
			s.line, s.pass = s.line[:0], true
		default:
			s.line = append(s.line, chunk...)
			switch {
			case i >= 0:
				outs = s.finish(outs, emit)
			case !s.parse.candidate(s.line):
				// No line of the format starts like this one: what came of
				// it goes through, and so does the rest.
				if emit {
					outs = append(outs, bytes.Clone(s.line))
				}
				s.scan.feed(s.line)
				s.line, s.pass = s.line[:0], true
			}
		}
	}
	return outs
}

// finish hands the collected line to the parser.
func (s *stream) finish(outs [][]byte, emit bool) [][]byte {
	text := bytes.TrimRight(s.line, "\r\n")
	if human, ok := s.parse.line(text); ok {
		if emit {
			outs = append(outs, human)
		}
		s.scan.feed(human)
	} else {
		if emit {
			outs = append(outs, bytes.Clone(s.line))
		}
		s.scan.feed(s.line)
	}
	s.line = s.line[:0]
	return outs
}

// flush hands a last line without a newline to the parser once the stream
// ends.
func (s *stream) flush() {
	s.log.mu.Lock()
	var outs [][]byte
	if s.parse != nil && len(s.line) > 0 {
		outs = s.finish(nil, !s.raw)
	}
	s.log.mu.Unlock()
	for _, b := range outs {
		_, _ = s.out.Write(b)
	}
}
