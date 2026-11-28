package cmd

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCode(t *testing.T) {
	f, srv := newFake(t)
	var exists atomic.Bool
	f.routes["POST /activities"] = func(call) (int, string) {
		exists.Store(true)
		return 201, `{"slug":"gh-login","state":"ended"}`
	}
	f.routes["PATCH /activities/gh-login"] = func(c call) (int, string) {
		if !exists.Load() && c.Query != "upsert=true" {
			return 404, `{"status":404,"code":"activity.not_found","detail":"activity not found"}`
		}
		exists.Store(true)
		return 200, `{"slug":"gh-login","state":"ongoing"}`
	}
	until := jsonInt(testNow.Add(15 * time.Minute).Unix())
	for _, tc := range []struct {
		argv          []string
		exists        bool
		calls         []string
		create, patch string
	}{
		// A new card with --name: the update finds nothing, so it is created
		// with the name and the TTL, then started.
		{
			argv: []string{"code", "gh-login", "WDJB-MJHT", "--name", "GitHub login", "--subtitle", "github.com/login/device",
				"--qr", "https://github.com/login/device", "--until", "15m", "--sensitive", "--icon", "key.fill", "--color", "blue",
				"--compact-label", "GH", "--ended-ttl", "1h"},
			calls:  []string{"PATCH /activities/gh-login?", "POST /activities?", "PATCH /activities/gh-login?"},
			create: `{"ended_ttl":3600,"name":"GitHub login","slug":"gh-login"}`,
			patch:  `{"content":{"accent_color":"blue","code":"WDJB-MJHT","compact_label":"GH","end_date":` + until + `,"icon":"key.fill","qr":"https://github.com/login/device","sensitive":true,"subtitle":"github.com/login/device","template":"code"},"ended_ttl":3600,"state":"ongoing"}`,
		},
		// A new code on that card is one update, so its name and TTL stay;
		// the last code's QR, deadline and privacy are cleared.
		{
			argv:   []string{"code", "gh-login", "1234"},
			exists: true,
			calls:  []string{"PATCH /activities/gh-login?upsert=true"},
			patch:  `{"content":{"code":"1234","end_date":null,"qr":null,"template":"code"},"state":"ongoing"}`,
		},
		// --name only names a card the run creates.
		{
			argv:   []string{"activity", "code", "gh-login", "1234", "--name", "Other", "--until", "2026-09-29T12:30:00Z", "--sensitive=false"},
			exists: true,
			calls:  []string{"PATCH /activities/gh-login?"},
			patch:  `{"content":{"code":"1234","end_date":` + jsonInt(testNow.Add(30*time.Minute).Unix()) + `,"qr":null,"sensitive":false,"template":"code"},"state":"ongoing"}`,
		},
		// -f and -F still win, and a key they set is not cleared.
		{
			argv:   []string{"code", "gh-login", "1234", "-f", "content.qr=otpauth://x", "-F", "content.tap_action={\"url\":\"https://example.com\"}"},
			exists: true,
			calls:  []string{"PATCH /activities/gh-login?upsert=true"},
			patch:  `{"content":{"code":"1234","end_date":null,"qr":"otpauth://x","tap_action":{"url":"https://example.com"},"template":"code"},"state":"ongoing"}`,
		},
		// Without --name the update creates a missing card itself, and the
		// lifecycle and target flags ride in it.
		{
			argv:  []string{"code", "gh-login", "1234", "--stale-ttl", "1h", "--target-groups", "ops"},
			calls: []string{"PATCH /activities/gh-login?upsert=true"},
			patch: `{"content":{"code":"1234","end_date":null,"qr":null,"template":"code"},"stale_ttl":3600,"state":"ongoing","target":{"groups":["ops"]}}`,
		},
	} {
		exists.Store(tc.exists)
		n := len(f.calls)
		r := runCLI(t, srv, nil, "", tc.argv...)
		if r.code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.argv, r.code, r.stderr)
		}
		var got []string
		for _, c := range f.calls[n:] {
			got = append(got, c.Method+" "+c.Path+"?"+c.Query)
			if c.Method == "POST" {
				if js := mustJSON(t, c.Body); js != tc.create {
					t.Errorf("%v: create body\n got  %s\n want %s", tc.argv, js, tc.create)
				}
				continue
			}
			content, _ := c.Body["content"].(map[string]any)
			for _, k := range []string{"state", "progress", "start_date", "live_progress"} {
				if _, ok := content[k]; ok {
					t.Errorf("%v: sent %s, which the server fills", tc.argv, k)
				}
			}
		}
		if strings.Join(got, ", ") != strings.Join(tc.calls, ", ") {
			t.Errorf("%v: requests %v, want %v", tc.argv, got, tc.calls)
		}
		if js := mustJSON(t, f.calls[len(f.calls)-1].Body); js != tc.patch {
			t.Errorf("%v: patch body\n got  %s\n want %s", tc.argv, js, tc.patch)
		}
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

// An update-only key cannot create the card, a step the user never asked for
// by name, so the error says which level it takes.
func TestCodeUpsertForbidden(t *testing.T) {
	f, srv := newFake(t)
	f.routes["PATCH /activities/gh-login"] = func(call) (int, string) {
		return 403, `{"status":403,"code":"activity.upsert_forbidden","detail":"upsert requires activity:manage scope or full access"}`
	}
	r := runCLI(t, srv, nil, "", "code", "gh-login", "1234")
	if r.code != ExitAuth || !strings.Contains(r.stderr, "hint: activity gh-login does not exist yet, and creating it needs a key with activities at manage") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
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
