package cmd

import (
	"strings"
	"testing"
	"time"
)

func TestCode(t *testing.T) {
	f, srv := newFake(t)
	f.reply("POST /activities", 201, `{"slug":"gh-login","state":"ended"}`)
	f.reply("PATCH /activities/gh-login", 200, `{"slug":"gh-login","state":"ongoing"}`)
	until := jsonInt(testNow.Add(15 * time.Minute).Unix())
	for _, tc := range []struct {
		argv       []string
		name, want string
	}{
		{
			[]string{"code", "gh-login", "WDJB-MJHT", "--name", "GitHub login", "--subtitle", "github.com/login/device",
				"--qr", "https://github.com/login/device", "--until", "15m", "--sensitive", "--icon", "key.fill", "--color", "blue", "--ended-ttl", "1h"},
			"GitHub login",
			`{"content":{"accent_color":"blue","code":"WDJB-MJHT","end_date":` + until + `,"icon":"key.fill","qr":"https://github.com/login/device","sensitive":true,"subtitle":"github.com/login/device","template":"code"},"state":"ongoing"}`,
		},
		// A new code clears the last one's QR, deadline and privacy.
		{
			[]string{"code", "gh-login", "1234"},
			"gh-login",
			`{"content":{"code":"1234","end_date":null,"qr":null,"sensitive":null,"template":"code"},"state":"ongoing"}`,
		},
		{
			[]string{"activity", "code", "gh-login", "1234", "--until", "2026-09-29T12:30:00Z", "--sensitive=false"},
			"gh-login",
			`{"content":{"code":"1234","end_date":` + jsonInt(testNow.Add(30*time.Minute).Unix()) + `,"qr":null,"sensitive":null,"template":"code"},"state":"ongoing"}`,
		},
		// -f and -F still win, and a key they set is not cleared.
		{
			[]string{"code", "gh-login", "1234", "-f", "content.qr=otpauth://x", "-F", "content.tap_action={\"url\":\"https://example.com\"}"},
			"gh-login",
			`{"content":{"code":"1234","end_date":null,"qr":"otpauth://x","sensitive":null,"tap_action":{"url":"https://example.com"},"template":"code"},"state":"ongoing"}`,
		},
	} {
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", tc.argv...)
		if r.code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.argv, r.code, r.stderr)
		}
		if len(f.calls) != n+2 {
			t.Fatalf("%v: %d calls", tc.argv, len(f.calls)-n)
		}
		create, patch := f.calls[n], f.calls[n+1]
		if create.Method != "POST" || create.Path != "/activities" || patch.Method != "PATCH" || patch.Path != "/activities/gh-login" {
			t.Errorf("%v: requests %s %s, %s %s", tc.argv, create.Method, create.Path, patch.Method, patch.Path)
		}
		if create.Body["slug"] != "gh-login" || create.Body["name"] != tc.name {
			t.Errorf("%v: create body %s", tc.argv, mustJSON(t, create.Body))
		}
		if got := mustJSON(t, patch.Body); got != tc.want {
			t.Errorf("%v: patch body\n got  %s\n want %s", tc.argv, got, tc.want)
		}
		content, _ := patch.Body["content"].(map[string]any)
		for _, k := range []string{"state", "progress", "start_date", "live_progress"} {
			if _, ok := content[k]; ok {
				t.Errorf("%v: sent %s, which the server fills", tc.argv, k)
			}
		}
	}
	if ttl := f.calls[0].Body["ended_ttl"]; ttl != float64(3600) {
		t.Errorf("--ended-ttl went out as %v", ttl)
	}

	for _, argv := range [][]string{
		{"code", "gh-login"},
		{"code", "gh-login", "1234", "--until", "soon"},
		{"code", "gh login", "1234"},
	} {
		n := len(f.calls)
		if r := runCLI(t, srv, nil, "", argv...); r.code != ExitUsage || len(f.calls) != n {
			t.Errorf("%v: exit %d, %d calls (%s)", argv, r.code, len(f.calls)-n, r.stderr)
		}
	}
}

func TestCodeHelp(t *testing.T) {
	_, srv := newFake(t)
	r := runCLI(t, srv, nil, "", "code", "--help")
	for _, want := range []string{"pushward code gh-login WDJB-MJHT", "--until 15m", "--qr", "--sensitive", "1.34.0"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("code --help has no %q:\n%s", want, r.stdout)
		}
	}
}
