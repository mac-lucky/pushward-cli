package run

import (
	"regexp"
	"slices"
	"strings"
)

// lineWatcher is a parser that also reads every line the command printed,
// on stdout and stderr, as the card sees it: escapes taken out, the human
// text of a parsed line in its place.
type lineWatcher interface {
	printed(line string)
}

// vagrant reads what vagrant prints: its text, or with --machine-readable
// comma-separated lines of timestamp, target, type and data, the text in the
// data of the ui lines. vagrant up names every machine it brings up before
// it starts the first ("Bringing machine 'web' up with 'docker' provider..."),
// so the card can count them; a machine is up at its "action,up,end" line
// with --machine-readable, or, when machines come up one after another, once
// the next one speaks. It also names the machine an error of vagrant's came
// after, with the error's first sentence.
type vagrant struct {
	// csv is true for --machine-readable output.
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
	// An error of vagrant's is a block of lines of no machine after one
	// spoke; the last block is the error a failed run ended on. inBlock is
	// true while one is being read, block holds its first blockLines lines
	// joined, whyOf is the machine it came after and why its first
	// sentence, whole once that sentence ended.
	inBlock    bool
	block      string
	blockLines int
	whyOf, why string
	whole      bool
}

// maxErrorLines bounds the lines of an error read for its first sentence;
// vagrant wraps its messages at about 70 characters.
const maxErrorLines = 4

var bringing = regexp.MustCompile(`^Bringing machine '([^']+)' up with '([^']+)' provider\.\.\.$`)

// oneAtATime are the providers shipped with vagrant that bring up one
// machine at a time. docker brings them up side by side, and so may a
// provider not listed here (libvirt, aws, ...).
var oneAtATime = []string{"virtualbox", "hyperv"}

func newVagrant(args []string, env func(string) string) *vagrant {
	v := &vagrant{furthest: -1, up: map[string]bool{}}
	for _, a := range args {
		switch a {
		case "--machine-readable":
			v.csv = true
		case "--no-parallel":
			v.oneByOne = true
		}
	}
	if env != nil && env("VAGRANT_NO_PARALLEL") != "" {
		v.oneByOne = true
	}
	return v
}

// candidate: only --machine-readable output has lines in a format. Without
// it every line goes through as it comes, and printed reads it.
func (v *vagrant) candidate(b byte) bool { return v.csv && b >= '0' && b <= '9' }

func (v *vagrant) line(b []byte) ([]byte, bool) {
	f := strings.SplitN(string(b), ",", 4)
	if len(f) < 3 || f[2] == "" || strings.Trim(f[0], "0123456789") != "" {
		return nil, false
	}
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
		v.speaker, v.inBlock = who, false
		if i := slices.Index(v.machines, who); i > v.furthest {
			v.furthest = i
		}
		return
	}
	if v.speaker == "" {
		// vagrant's own lines before any machine spoke: a warning, or an
		// error with no machine to name.
		return
	}
	if !v.inBlock {
		v.inBlock, v.block, v.blockLines, v.whole = true, "", 0, false
		v.whyOf = v.speaker
	}
	if v.whole || v.blockLines == maxErrorLines {
		return
	}
	v.blockLines++
	v.block = strings.TrimSpace(v.block + " " + line)
	if len(v.block) > maxNameLen {
		v.block = v.block[:maxNameLen]
	}
	v.why, v.whole = firstSentence(v.block)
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
	if v.why != "" {
		s := v.why
		if v.whyOf != "" {
			s = v.whyOf + ": " + s
		}
		p.failures = []string{s}
	}
	return p
}
