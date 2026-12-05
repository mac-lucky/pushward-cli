package cardtext

import (
	"strings"
	"testing"
)

// Key-shaped test values are put together from pieces, so no secret scanner
// takes the source for a leak.
var (
	fakeBegin = "-----BEGIN RSA " + "PRIVATE KEY-----"
	fakeEnd   = "-----END RSA " + "PRIVATE KEY-----"
)

func bodyLine(i int) string {
	return "MIIE" + strings.Repeat(string(rune('a'+i)), 60)
}

func TestKeyLines(t *testing.T) {
	for name, tc := range map[string]struct {
		in, want []string
	}{
		"whole key": {
			[]string{"$ cat id_rsa", fakeBegin, bodyLine(0), bodyLine(1), "", bodyLine(2) + "==", fakeEnd, "done"},
			[]string{"$ cat id_rsa", fakeBegin, Masked, Masked, "", Masked, fakeEnd, "done"},
		},
		"old encrypted format": {
			[]string{fakeBegin, "Proc-Type: 4,ENCRYPTED", "DEK-Info: AES-128-CBC,0011", bodyLine(0), fakeEnd},
			[]string{fakeBegin, Masked, Masked, Masked, fakeEnd},
		},
		// A key cut short ends at the first line that is not part of one.
		"cut short": {
			[]string{fakeBegin, bodyLine(0), "error: copy failed", bodyLine(1)},
			[]string{fakeBegin, Masked, "error: copy failed", bodyLine(1)},
		},
		// A key on one line is Mask's.
		"one line": {
			[]string{fakeBegin + `\n` + bodyLine(0) + `\n` + fakeEnd, bodyLine(1)},
			[]string{fakeBegin + `\n` + bodyLine(0) + `\n` + fakeEnd, bodyLine(1)},
		},
		"no key": {
			[]string{bodyLine(0), "-----BEGIN CERTIFICATE-----", bodyLine(1)},
			[]string{bodyLine(0), "-----BEGIN CERTIFICATE-----", bodyLine(1)},
		},
	} {
		var k KeyLines
		var got []string
		for _, l := range tc.in {
			got = append(got, k.Line(l))
		}
		if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}

	var k KeyLines
	k.Line(fakeBegin)
	if !k.InKey() {
		t.Error("not in the key after its BEGIN line")
	}
	k.Line(fakeEnd)
	if k.InKey() {
		t.Error("in the key after its END line")
	}
}
