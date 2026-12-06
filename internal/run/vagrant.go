package run

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// lineWatcher is a parser that also reads every line the command printed,
// on stdout and stderr, as the card sees it: escapes taken out, the human
// text of a parsed line in its place, and a blank line as "".
type lineWatcher interface {
	printed(line string)
}

// vagrant reads what vagrant prints: its text, or with --machine-readable
// comma-separated lines of timestamp, target, type and data, the text in the
// data of the ui lines. vagrant up names every machine it brings up before
// it starts the first ("Bringing machine 'web' up with 'docker' provider..."),
// so the card can count them; a machine is up at its "action,up,end" line
// with --machine-readable, or, when machines come up one after another, once
// the next one speaks. It also names the machine an error of vagrant's is
// about, with the error's first sentence.
type vagrant struct {
	// csv is true once a line of --machine-readable output came, from vagrant
	// itself or from a script that runs it.
	csv bool
	// oneByOne is true when vagrant brings machines up one after another
	// whatever the provider: --no-parallel or VAGRANT_NO_PARALLEL.
	oneByOne bool
	// machines are the machines being brought up, in vagrant's order, at
	// most MaxSteps+1 of them. listed is true once the list is whole: a line
	// that is not one of them came after it. parallel is true when one of
	// their providers brings machines up side by side.
	machines []string
	listed   bool
	parallel bool
	// names are the machines seen speaking ("==> web: ...") that vagrant
	// did not list, as vagrant halt or provision print them.
	names []string
	// furthest is the index in machines of the furthest machine that spoke,
	// -1 before one did; up holds the machines whose up ended (csv).
	furthest int
	up       map[string]bool
	// speaker is the machine that spoke last.
	speaker string
	// provisioning is true while a provisioner runs: vagrant's last line
	// of its own about a machine said it started one. Some, like ansible,
	// print their tool's text without the machine's name, and vagrant's
	// error comes right after it.
	provisioning bool
	// gap is true when a blank line came after the last line that was not.
	gap bool
	// errs are the errors a failed run ended on, each with its machine: the
	// first paragraph of the last block of lines of no machine after one
	// spoke, or the block's last paragraph while a provisioner runs, or,
	// once machines that came up side by side are done (batch), the parts
	// of the one error vagrant ends on, one per machine that failed. cur is
	// the error being read, nil when none is; head is true after the first
	// line of a part's heading, which the line that ends it may follow.
	errs        []*vagrantError
	cur         *vagrantError
	batch, head bool
}

// vagrantError is an error of vagrant's: the machine it is about and the
// first sentence of its text, read across vagrant's line wraps, whole once
// that sentence or its paragraph ended.
type vagrantError struct {
	of, text, why string
	lines         int
	whole         bool
}

// maxErrorLines bounds the lines of an error read for its first sentence;
// vagrant wraps its messages at about 70 characters.
const maxErrorLines = 4

func (e *vagrantError) add(line string) {
	if e.whole || e.lines == maxErrorLines {
		return
	}
	e.lines++
	e.text = strings.TrimSpace(e.text + " " + line)
	if len(e.text) > maxNameLen {
		e.text = e.text[:maxNameLen]
	}
	e.why, e.whole = firstSentence(e.text)
}

var (
	bringing = regexp.MustCompile(`^Bringing machine '([^']+)' up with '([^']+)' provider\.\.\.$`)
	// csvLine is a line of --machine-readable output: a timestamp, a target
	// and a type, then the data.
	csvLine = regexp.MustCompile(`^[0-9]{9,},[^,]*,[a-z][a-z0-9_-]*(,|$)`)
	// partHead and partHeadEnd are the two lines that head a machine's part
	// of the error vagrant ends on after bringing machines up side by side,
	// for an error of vagrant's and for an unexpected one.
	partHead    = regexp.MustCompile(`^An (?:unexpected )?error occurred (?:while|when) executing the action on the(?: '([^']+)')?$`)
	partHeadEnd = regexp.MustCompile(`^(?:'([^']+)' )?machine\. Please (?:handle this error then try again|report this as a bug):$`)
)

// batchError is the first line of the error vagrant ends on once machines
// that came up side by side are done.
const batchError = "An error occurred while executing multiple actions in parallel."

// oneAtATime are the providers shipped with vagrant that bring up one
// machine at a time. docker brings them up side by side, and so may a
// provider not listed here (libvirt, aws, ...).
var oneAtATime = []string{"virtualbox", "hyperv"}

// newVagrant reads vagrant run with args, in an environment that env looks
// up. vagrant brings machines up one after another when VAGRANT_NO_PARALLEL
// is set, even to nothing.
func newVagrant(args []string, env func(string) (string, bool)) *vagrant {
	v := &vagrant{furthest: -1, up: map[string]bool{}}
	v.oneByOne = slices.Contains(args, "--no-parallel")
	if env != nil {
		if _, ok := env("VAGRANT_NO_PARALLEL"); ok {
			v.oneByOne = true
		}
	}
	return v
}

// candidate: a line of --machine-readable output starts with its timestamp,
// at least nine digits, and a comma. Any other line goes through as it comes
// once what came of it can't start one, so the text of a command vagrant ssh
// runs shows as it did without a reader, a line it redraws or a prompt that
// starts with a digit too; printed reads it.
func (v *vagrant) candidate(b []byte) bool {
	digits := len(b) - len(bytes.TrimLeft(b, "0123456789"))
	return digits == len(b) || digits >= 9 && b[digits] == ','
}

func (v *vagrant) line(b []byte) ([]byte, bool) {
	if !csvLine.Match(b) {
		return nil, false
	}
	v.csv = true
	f := strings.SplitN(string(b), ",", 4)
	target, kind, data := f[1], f[2], ""
	if len(f) == 4 {
		data = f[3]
	}
	switch kind {
	case "ui":
		// The text goes on to the log, where printed reads it.
		_, text, _ := strings.Cut(data, ",")
		return []byte(vagrantText(text) + "\n"), true
	case "action":
		if len(v.machines) > 0 {
			v.listed = true
		}
		if action, state, _ := strings.Cut(data, ","); action == "up" && state == "end" && slices.Contains(v.machines, target) {
			v.up[target] = true
		}
	}
	// The other lines are data for scripts: an error-exit line carries the
	// error the ui error line before it printed.
	return nil, true
}

// vagrantText undoes vagrant's escaping of commas and line breaks.
func vagrantText(s string) string {
	return strings.NewReplacer("%!(VAGRANT_COMMA)", ",", `\n`, "\n", `\r`, "\r").Replace(s)
}

func (v *vagrant) printed(line string) {
	if line == "" {
		// A paragraph ended, and with it the first sentence of an error read
		// so far.
		v.gap = true
		if v.cur != nil && v.cur.lines > 0 {
			v.cur.whole = true
		}
		return
	}
	gap := v.gap
	v.gap = false
	if m := bringing.FindStringSubmatch(line); m != nil {
		if !v.listed && len(v.machines) <= MaxSteps {
			v.machines = append(v.machines, m[1])
			if !slices.Contains(oneAtATime, m[2]) {
				v.parallel = true
			}
		}
		return
	}
	if len(v.machines) > 0 {
		v.listed = true
	}
	if who := v.speakerOf(line); who != "" {
		v.speaker = who
		if i := slices.Index(v.machines, who); i > v.furthest {
			v.furthest = i
		}
		if rest, ok := strings.CutPrefix(line, "==> "+who+": "); ok {
			v.provisioning = strings.HasPrefix(rest, "Running provisioner: ")
		}
		// A machine's line ends an error, but not the one vagrant ends on
		// after bringing machines up side by side: one in its middle came
		// before it, on the other stream.
		if !v.batch {
			v.cur = nil
		}
		return
	}
	switch {
	case line == batchError:
		v.batch, v.head, v.errs, v.cur = true, false, nil, nil
	case v.batch:
		v.readPart(line)
	case v.speaker == "":
		// vagrant's own lines before any machine spoke: a warning, or an
		// error with no machine to name.
	default:
		// vagrant's error starts the block, and its other paragraphs say more
		// (Command:, Stderr:, ...). While a provisioner runs, its tool's own
		// paragraphs may come first: then the last one is vagrant's error.
		if v.cur == nil || gap && v.provisioning {
			v.cur = &vagrantError{of: v.speaker}
			v.errs = []*vagrantError{v.cur}
		}
		v.cur.add(line)
	}
}

// readPart reads a line of the error vagrant ends on after bringing machines
// up side by side, once they are all done:
//
//	An error occurred while executing multiple actions in parallel.
//	Any errors that occurred are shown below.
//
//	An error occurred while executing the action on the 'db'
//	machine. Please handle this error then try again:
//
//	A Docker command executed by Vagrant didn't complete successfully!
//	...
//
// with a part like the last for each machine that failed: the machine named
// in its heading, and its own error after it.
func (v *vagrant) readPart(line string) {
	if m := partHead.FindStringSubmatch(line); m != nil {
		v.cur, v.head = nil, true
		if len(v.errs) < maxNames {
			v.cur = &vagrantError{of: m[1]}
			v.errs = append(v.errs, v.cur)
		}
		return
	}
	if v.head {
		v.head = false
		if m := partHeadEnd.FindStringSubmatch(line); m != nil {
			if v.cur != nil && m[1] != "" {
				v.cur.of = m[1]
			}
			return
		}
	}
	if v.cur != nil {
		v.cur.add(line)
	}
}

// speakerOf returns the machine a line of vagrant's is about: "==> web:
// ..." or, for a machine it named, "web: ..." (its detail lines, indented).
func (v *vagrant) speakerOf(line string) string {
	if rest, ok := strings.CutPrefix(line, "==> "); ok {
		if name, _, ok := strings.Cut(rest, ":"); ok && name != "" && !strings.ContainsAny(name, " \t") {
			if !slices.Contains(v.machines, name) && !slices.Contains(v.names, name) && len(v.names) < maxNames {
				v.names = append(v.names, name)
			}
			return name
		}
		return ""
	}
	for _, list := range [][]string{v.machines, v.names} {
		for _, m := range list {
			if rest, ok := strings.CutPrefix(line, m+":"); ok && (rest == "" || rest[0] == ' ') {
				return m
			}
		}
	}
	return ""
}

// firstSentence is s up to the end of its first sentence, and whether it has
// one: a '.', '!' or '?' at the end or before a space.
func firstSentence(s string) (string, bool) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '.', '!', '?':
			if i+1 == len(s) || s[i+1] == ' ' {
				return s[:i+1], true
			}
		}
	}
	return s, false
}

func (v *vagrant) progress() *progress {
	p := &progress{fromLog: true, unit: "machines"}
	// The count needs two machines or more, and a way to tell one is up.
	if n := len(v.machines); v.listed && n >= 2 && n <= MaxSteps && (v.csv || v.oneByOne || !v.parallel) {
		p.total = n
		if v.csv {
			p.done = len(v.up)
		} else {
			// One after another: those before the one speaking are up.
			p.done = max(v.furthest, 0)
		}
	}
	for _, e := range v.errs {
		if e.why == "" {
			continue
		}
		s := e.why
		if e.of != "" {
			s = e.of + ": " + s
		}
		p.failures = append(p.failures, s)
	}
	return p
}
