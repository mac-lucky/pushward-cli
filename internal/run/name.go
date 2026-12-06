package run

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"github.com/mac-lucky/pushward-cli/internal/cardtext"
)

// baseName is a program path's last element, split on either separator and
// without .exe.
func baseName(prog string) string {
	b := prog[strings.LastIndexAny(prog, `/\`)+1:]
	if strings.HasSuffix(strings.ToLower(b), ".exe") {
		b = b[:len(b)-4]
	}
	return b
}

// DefaultName names the card of argv when --name is left out: the program
// and the words after it, at most two, up to the first flag that takes a
// value of its own ("terraform -chdir=infra apply -auto-approve" is
// "terraform apply"), masked like the card's text.
func DefaultName(argv []string) string {
	words := []string{baseName(argv[0])}
	for _, a := range argv[1:] {
		if len(words) == 3 {
			break
		}
		if strings.HasPrefix(a, "-") {
			if strings.Contains(a, "=") {
				continue
			}
			break
		}
		if a != "" {
			words = append(words, a)
		}
	}
	return cardtext.Cut(cardtext.OneLine(cardtext.Mask(strings.Join(words, " "))), 64)
}

// DefaultSlug is a slug of its own for one run of argv, run-<program>-<random>,
// so two runs never share a card.
func DefaultSlug(argv []string) string {
	var tool strings.Builder
	for _, c := range strings.ToLower(baseName(argv[0])) {
		if tool.Len() >= 40 {
			break
		}
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			tool.WriteRune(c)
		}
	}
	if tool.Len() == 0 {
		tool.WriteString("cmd")
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "run-" + tool.String() + "-" + hex.EncodeToString(b)
}

// toolKind is what a run's output is read as.
type toolKind int

const (
	toolPlain toolKind = iota
	toolTerraform
	toolPacker
	toolVagrant
)

// toolOf is the tool argv is read as: mode names one, off none, and auto the
// one the command turns on (terraform or tofu with -json, packer with
// -machine-readable) or is (vagrant).
func toolOf(mode string, argv []string) toolKind {
	switch mode {
	case "off":
		return toolPlain
	case "terraform":
		return toolTerraform
	case "packer":
		return toolPacker
	case "vagrant":
		return toolVagrant
	}
	switch tool := strings.ToLower(baseName(argv[0])); {
	case (tool == "terraform" || tool == "tofu") && tfJSON(argv[1:]):
		return toolTerraform
	case tool == "packer" && packerMachine(argv[1:]):
		return toolPacker
	case tool == "vagrant":
		return toolVagrant
	}
	return toolPlain
}

// chooseParser picks the progress parser for argv, as toolOf reads it, for a
// command run in an environment that env looks up.
func chooseParser(mode string, argv []string, env func(string) (string, bool)) parser {
	switch toolOf(mode, argv) {
	case toolTerraform:
		return newTerraform()
	case toolPacker:
		return newPacker()
	case toolVagrant:
		return newVagrant(argv[1:], env)
	}
	return nil
}
