package run

import (
	"regexp"
	"strings"
)

// packer reads packer's -machine-readable output: comma-separated lines of
// timestamp, target, type and data, the human text in the data of the ui
// lines. It gives no count of the steps a build has ahead, so the card shows
// no bar for it, only the latest message. Its steps card has three fixed
// steps instead: Build, Provision and Export.
type packer struct {
	seen   bool
	last   string
	builds []string
	why    map[string]string
	// phase is the furthest of the three steps a build reached, from 1.
	phase int
}

func newPacker() *packer {
	return &packer{why: map[string]string{}}
}

var buildErrored = regexp.MustCompile(`^Build '([^']+)' errored[^:]*: (.*)`)

func (p *packer) candidate(b []byte) bool { return b[0] >= '0' && b[0] <= '9' }

func (p *packer) line(b []byte) ([]byte, bool) {
	f := strings.SplitN(string(b), ",", 4)
	if len(f) < 3 || f[2] == "" || strings.Trim(f[0], "0123456789") != "" {
		return nil, false
	}
	p.seen = true
	target, kind, data := f[1], f[2], ""
	if len(f) == 4 {
		data = f[3]
	}
	switch kind {
	case "ui":
		level, text, _ := strings.Cut(data, ",")
		text = packerText(text)
		if l := firstLine(text); l != "" {
			p.last = trimPrefixes(l, "==> ", "--> ")
			p.phase = max(p.phase, packerPhase(l))
		}
		if m := buildErrored.FindStringSubmatch(firstLine(text)); level == "error" && m != nil {
			p.failed(m[1], m[2])
		}
		return []byte(text + "\n"), true
	case "error":
		if target != "" {
			p.failed(target, firstLine(packerText(data)))
		}
	}
	// The other lines are data for scripts; packer's ui lines say the same
	// in words.
	return nil, true
}

// packerPhase is the step a line of packer's starts, 0 for none. Provision
// starts when the communicator connects or, for a build without one, when a
// provisioner starts; Export at the first post-processor. SSH and WinRM name
// themselves ("Using SSH communicator to connect") before they wait for the
// machine to boot, which is still Build, and say when they connected; the
// docker communicator connects as it names itself. packer prints nothing
// between the provisioners and the post-processors, so stopping the machine
// and converting its disk count to Provision.
func packerPhase(l string) int {
	switch {
	case strings.Contains(l, "Running post-processor:"):
		return 3
	case strings.Contains(l, "Connected to SSH!"),
		strings.Contains(l, "Connected to WinRM!"),
		strings.Contains(l, "Using docker communicator to connect"),
		strings.Contains(l, "Using dockerWindowsContainer communicator to connect"),
		strings.Contains(l, "Provisioning with "),
		strings.Contains(l, "Running local shell script:"):
		return 2
	}
	return 0
}

func (p *packer) failed(build, why string) {
	if _, ok := p.why[build]; ok {
		return
	}
	n := len(p.builds)
	if p.builds = addName(p.builds, build); len(p.builds) > n {
		p.why[build] = why
	}
}

// packerText undoes packer's escaping of commas and line breaks.
func packerText(s string) string {
	return strings.NewReplacer("%!(PACKER_COMMA)", ",", `\n`, "\n", `\r`, "\r").Replace(s)
}

func (p *packer) progress() *progress {
	if !p.seen {
		return nil
	}
	pr := &progress{line: p.last, phase: max(p.phase, 1)}
	for _, b := range p.builds {
		s := "Failed build " + b
		if why := p.why[b]; why != "" {
			s += ": " + why
		}
		pr.failures = append(pr.failures, s)
	}
	return pr
}

// packerMachine reports whether args turn on packer's machine-readable
// output; it may come before or after the subcommand.
func packerMachine(args []string) bool {
	for _, a := range args {
		if a == "-machine-readable" || a == "--machine-readable" {
			return true
		}
	}
	return false
}
