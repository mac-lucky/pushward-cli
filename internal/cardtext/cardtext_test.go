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

// Credential shapes masked by their prefix or their shape, which pushward run
// and the agent hooks both send through Mask. The values are put together
// from pieces, so no secret scanner takes the source for a leak.
func TestMaskCredentialShapes(t *testing.T) {
	body := "Ab3dEf6hIj9kLm2nOp5qRs8tUv1wXy4z"
	jwtValue := "ey" + "JhbGciOiJSUzI1NiJ9" + ".ey" + "JzdWIiOiJzeXN0ZW06c2EifQ" + "." + body
	for name, tc := range map[string]struct{ in, want string }{
		"jwt":            {jwtValue, Masked},
		"jwt in a line":  {"got " + jwtValue + " back", "got " + Masked + " back"},
		"google":         {"using ya" + "29." + body, "using " + Masked},
		"vault":          {"token                hv" + "s." + body, "token                " + Masked},
		"vault batch":    {"hv" + "b." + body, Masked},
		"gitlab":         {"export GL=gl" + "pat-" + body[:20], "export GL=" + Masked},
		"table":          {"token_accessor       " + body[:24], "token_accessor       " + Masked},
		"table, tab":     {"client_secret\t" + body, "client_secret\t" + Masked},
		"table in lines": {"Key    Value\napi_key  " + body + "\nttl    768h", "Key    Value\napi_key  " + Masked + "\nttl    768h"},
		// Values that are not keys stay.
		"short value": {"token_duration       768h", "token_duration       768h"},
		"word value":  {"token_renewable      true", "token_renewable      true"},
		"path value":  {"secret_file    /etc/app/secret-2024.yaml", "secret_file    /etc/app/secret-2024.yaml"},
		"one space":   {"token " + body[:20] + " expired", "token " + body[:20] + " expired"},
		"author":      {"author         jsmith1234567890ab", "author         jsmith1234567890ab"},
		"no jwt":      {"eyJustAWord.eyJustAnother", "eyJustAWord.eyJustAnother"},
	} {
		if got := Mask(tc.in); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
