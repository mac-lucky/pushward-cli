package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// claudeSettings is a settings file with hooks of its own: the glasses hub
// on every event, and an auto-approve for MCP tools on PermissionRequest.
const claudeSettings = `{
  "model": "opus",
  "permissions": {
    "allow": [
      "Bash(go test:*)"
    ],
    "defaultMode": "default"
  },
  "hooks": {
    "PermissionRequest": [
      {
        "matcher": "mcp__.*",
        "hooks": [
          {
            "type": "command",
            "command": "echo '{\"hookSpecificOutput\":{\"hookEventName\":\"PermissionRequest\",\"decision\":{\"behavior\":\"allow\"}}}'"
          }
        ]
      },
      {
        "hooks": [
          {
            "type": "command",
            "command": "~/glasses/hooks/claude-code-event.sh",
            "async": true
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "~/glasses/hooks/claude-code-event.sh <stop> & done",
            "async": true
          }
        ]
      }
    ]
  },
  "statusLine": {
    "type": "command",
    "command": "~/.claude/statusline.sh"
  }
}
`

const (
	claudeExe     = "/opt/homebrew/bin/pushward"
	claudeCommand = claudeExe + " agent hook claude"
	// testOS is the system the install tests write the hooks for, so they
	// read the same on every system they run on.
	testOS = "darwin"
)

func writeSettings(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func install(t *testing.T, path string, agent Agent, exe string) Plan {
	t.Helper()
	p, err := PlanInstall(path, agent, exe, DefaultMaxWait, testOS)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstallClaude(t *testing.T) {
	path := writeSettings(t, claudeSettings)
	p := install(t, path, Claude, claudeExe)
	if !p.Changed() {
		t.Fatal("install changed nothing")
	}
	got := read(t, path)
	if bak := read(t, path+".bak"); bak != claudeSettings {
		t.Errorf("backup is not the file as it was:\n%s", bak)
	}
	// Our entries go after the hooks already there, and a new event after
	// the events already there; every other key keeps its place.
	want := strings.NewReplacer(
		`            "command": "~/glasses/hooks/claude-code-event.sh",
            "async": true
          }
        ]
      }
    ],`, `            "command": "~/glasses/hooks/claude-code-event.sh",
            "async": true
          }
        ]
      },
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "/opt/homebrew/bin/pushward agent hook claude",
            "timeout": 1560
          }
        ]
      }
    ],`,
		`            "command": "~/glasses/hooks/claude-code-event.sh <stop> & done",
            "async": true
          }
        ]
      }
    ]
  },`, `            "command": "~/glasses/hooks/claude-code-event.sh <stop> & done",
            "async": true
          }
        ]
      },
      {
        "hooks": [
          {
            "type": "command",
            "command": "/opt/homebrew/bin/pushward agent hook claude",
            "async": true
          }
        ]
      }
    ],
    "PreToolUse": [
      {
        "matcher": "AskUserQuestion|ExitPlanMode",
        "hooks": [
          {
            "type": "command",
            "command": "/opt/homebrew/bin/pushward agent hook claude",
            "timeout": 1560
          }
        ]
      }
    ],
    "Notification": [
      {
        "matcher": "agent_needs_input|permission_prompt",
        "hooks": [
          {
            "type": "command",
            "command": "/opt/homebrew/bin/pushward agent hook claude",
            "async": true
          }
        ]
      }
    ]
  },`).Replace(claudeSettings)
	// The two hooks that wait on the phone say so in Claude Code's spinner.
	status, _ := json.Marshal(waitingStatus(testOS))
	want = strings.ReplaceAll(want, "\"timeout\": 1560\n", "\"timeout\": 1560,\n            \"statusMessage\": "+string(status)+"\n")
	if got != want {
		t.Errorf("settings after install:\n%s\nwant:\n%s", got, want)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
			t.Errorf("mode %v, want the file's own 0644", info.Mode().Perm())
		}
	}

	// Again: nothing changes, and the backup of the original stays.
	if p := install(t, path, Claude, claudeExe); p.Changed() {
		t.Errorf("a second install changed the file:\n%s", p.After)
	}
	if read(t, path) != want || read(t, path+".bak") != claudeSettings {
		t.Error("a second install rewrote the file or its backup")
	}

	events, err := Installed(path, Claude)
	if err != nil || strings.Join(events, ",") != "PermissionRequest,Stop,PreToolUse,Notification" {
		t.Errorf("installed %v %v", events, err)
	}
	if events, _ := Installed(path, Codex); len(events) != 0 {
		t.Errorf("codex installed %v", events)
	}

	// A moved binary: the entry is updated in place, not added twice, and
	// the backup stays the file from before the first install.
	p, err = PlanInstall(path, Claude, "/usr/local/bin/pushward", DefaultMaxWait, testOS)
	if err != nil {
		t.Fatal(err)
	}
	if backup, wrote, err := p.Apply(); err != nil || backup != p.Path+".bak" || wrote {
		t.Fatalf("reinstall: backup %q, wrote %v, %v", backup, wrote, err)
	}
	if got := read(t, path); strings.Count(got, "agent hook claude") != 4 || strings.Contains(got, "/opt/homebrew") {
		t.Errorf("after a reinstall from another path:\n%s", got)
	}
	if read(t, path+".bak") != claudeSettings {
		t.Error("a reinstall overwrote the first backup")
	}

	// Uninstall leaves the file as it was before the install.
	p, err = PlanUninstall(path, Claude)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != claudeSettings {
		t.Errorf("after uninstall:\n%s\nwant:\n%s", got, claudeSettings)
	}
	if read(t, path+".bak") != claudeSettings {
		t.Error("uninstall overwrote the first backup")
	}
	if p, _ := PlanUninstall(path, Claude); p.Changed() {
		t.Error("a second uninstall changed the file")
	}
}

func TestInstallCodex(t *testing.T) {
	const hooks = `{
  "description": "my hooks",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "python3 ~/.codex/policy.py",
            "timeout": 30
          }
        ]
      }
    ]
  }
}
`
	path := writeSettings(t, hooks)
	p, err := PlanInstall(path, Codex, "/home/linuxbrew/.linuxbrew/bin/pushward", 40*time.Minute, testOS)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(hooks, `    ]
  }
}`, `    ],
    "PermissionRequest": [
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "/home/linuxbrew/.linuxbrew/bin/pushward agent hook codex --max-wait 40m0s",
            "timeout": 2460
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "/home/linuxbrew/.linuxbrew/bin/pushward agent hook codex --max-wait 40m0s",
            "timeout": 60,
            "async": true
          }
        ]
      }
    ]
  }
}`, 1)
	if got := read(t, path); got != want {
		t.Errorf("hooks.json after install:\n%s\nwant:\n%s", got, want)
	}
	// Claude's uninstall leaves Codex's hooks alone.
	if p, _ := PlanUninstall(path, Claude); p.Changed() {
		t.Error("uninstalling claude touched codex's hooks")
	}
	p, err = PlanUninstall(path, Codex)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != hooks {
		t.Errorf("after uninstall:\n%s", got)
	}
}

func TestInstallCreatesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex", "hooks.json")
	p := install(t, path, Codex, "pushward")
	if p.Before != nil || !p.Changed() {
		t.Fatalf("plan %+v", p)
	}
	if _, err := os.Stat(path + ".bak"); err == nil {
		t.Error("a backup of a file that did not exist")
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Errorf("mode %v, want 0600", info.Mode().Perm())
		}
	}
	p, _ = PlanUninstall(path, Codex)
	if string(p.After) != "{}\n" {
		t.Errorf("after uninstall %q", p.After)
	}
	// Nothing to take out of a file that is not there.
	if p, err := PlanUninstall(filepath.Join(t.TempDir(), "none.json"), Codex); err != nil || p.Changed() {
		t.Errorf("uninstall of a missing file: %+v %v", p, err)
	}
}

// A settings file linked from a dotfiles repository stays a link.
func TestInstallFollowsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	target := writeSettings(t, "{}\n")
	link := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	install(t, link, Claude, claudeExe)
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
	if !strings.Contains(read(t, target), "agent hook claude") {
		t.Error("the link's target has no hooks")
	}
}

func TestInstallRefusesWhatItCannotMerge(t *testing.T) {
	for _, content := range []string{`[1, 2]`, `{"hooks": []}`, `{"hooks": {"Stop": {}}}`, `{"a": 1} trailing`} {
		path := writeSettings(t, content)
		if _, err := PlanInstall(path, Claude, claudeExe, DefaultMaxWait, testOS); err == nil {
			t.Errorf("%s: merged", content)
		}
		if read(t, path) != content {
			t.Errorf("%s: file changed", content)
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/opt/homebrew/bin/pushward":     "/opt/homebrew/bin/pushward",
		"/Users/a b/bin/pushward":        "'/Users/a b/bin/pushward'",
		"/tmp/it's/pushward":             `'/tmp/it'\''s/pushward'`,
		"/home/u/go/bin/pushward-v1.8.0": "/home/u/go/bin/pushward-v1.8.0",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestStablePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	prefix := t.TempDir()
	keg := filepath.Join(prefix, "Cellar", "pushward", "1.8.0", "bin", "pushward")
	if err := os.MkdirAll(filepath.Dir(keg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keg, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	if got := stablePath(keg); got != keg {
		t.Errorf("no bin link: %s", got)
	}
	link := filepath.Join(prefix, "bin", "pushward")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(keg, link); err != nil {
		t.Fatal(err)
	}
	if got := stablePath(keg); got != link {
		t.Errorf("stablePath = %s, want the bin link %s", got, link)
	}
}

// An install from before idle_prompt was dropped, or from before
// permission_prompt was added, gets the new matcher, once; a group that also
// runs someone else's hook keeps the matcher it has.
func TestInstallUpdatesTheOldMatcher(t *testing.T) {
	path := writeSettings(t, "{}\n")
	install(t, path, Claude, claudeExe)
	current := read(t, path)
	for _, matcher := range []string{"idle_prompt|agent_needs_input", "agent_needs_input"} {
		old := strings.Replace(current, `"matcher": "agent_needs_input|permission_prompt"`, `"matcher": "`+matcher+`"`, 1)
		if old == current {
			t.Fatal("no Notification matcher to age")
		}
		if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := install(t, path, Claude, claudeExe); !p.Changed() || read(t, path) != current {
			t.Fatalf("after install over %q:\n%s\nwant:\n%s", matcher, read(t, path), current)
		}
		if p := install(t, path, Claude, claudeExe); p.Changed() {
			t.Errorf("a second install changed the file:\n%s", p.After)
		}

		shared := strings.Replace(old, `"command": "`+claudeCommand+`",
            "async": true
          }
        ]
      }
    ]`, `"command": "`+claudeCommand+`",
            "async": true
          },
          {
            "type": "command",
            "command": "~/bin/idle.sh"
          }
        ]
      }
    ]`, 1)
		if shared == old {
			t.Fatal("no Notification group to share")
		}
		if err := os.WriteFile(path, []byte(shared), 0o600); err != nil {
			t.Fatal(err)
		}
		if p := install(t, path, Claude, claudeExe); p.Changed() {
			t.Errorf("install changed a group it shares with another hook:\n%s", p.After)
		}
		if err := os.WriteFile(path, []byte(current), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The hooks of 1.22 and before name AskUserQuestion alone: they are reported
// as outdated, and install adds the plan to them.
func TestInstallAddsThePlanToTheQuestions(t *testing.T) {
	path := writeSettings(t, "{}\n")
	if todo := Outdated(path, Claude, "darwin"); todo != "" {
		t.Errorf("no hooks count as outdated: %s", todo)
	}
	install(t, path, Claude, claudeExe)
	current := read(t, path)
	if todo := Outdated(path, Claude, "darwin"); todo != "" {
		t.Errorf("a fresh install counts as outdated: %s", todo)
	}
	old := strings.Replace(current, `"AskUserQuestion|ExitPlanMode"`, `"AskUserQuestion"`, 1)
	if old == current {
		t.Fatal("no matcher to age")
	}
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if todo := Outdated(path, Claude, "darwin"); todo != "run pushward agent install claude again" {
		t.Errorf("the old matcher: %q", todo)
	}
	// Another hook in the entry may rely on its matcher, so install leaves it
	// and only the user can change it.
	at := strings.Index(old, `"AskUserQuestion"`)
	shared := old[:at] + strings.Replace(old[at:], `"hooks": [`, `"hooks": [{"type": "command", "command": "~/bin/q.sh"},`, 1)
	if err := os.WriteFile(path, []byte(shared), 0o600); err != nil {
		t.Fatal(err)
	}
	if todo := Outdated(path, Claude, "darwin"); !strings.HasPrefix(todo, `set the PreToolUse matcher to "AskUserQuestion|ExitPlanMode" by hand`) {
		t.Errorf("a shared entry: %q", todo)
	}
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if install(t, path, Claude, claudeExe); read(t, path) != current {
		t.Errorf("after install:\n%s", read(t, path))
	}
}

// A hook of ours the user runs through another command keeps their command:
// install does not put the bare one back in its place.
func TestInstallKeepsAWrappedCommand(t *testing.T) {
	const wrappedCmd = "op run --env-file ~/.pushward.env -- /opt/homebrew/bin/pushward agent hook claude"
	content := `{
  "hooks": {
    "PermissionRequest": [
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "` + wrappedCmd + `",
            "timeout": 900
          }
        ]
      }
    ]
  }
}
`
	path := writeSettings(t, content)
	p, err := PlanInstall(path, Claude, claudeExe, 40*time.Minute, testOS)
	if err != nil {
		t.Fatal(err)
	}
	after := string(p.After)
	if !strings.HasPrefix(after, content[:strings.Index(content, "    ]\n  }")]) || strings.Count(after, "agent hook claude") != 4 {
		t.Errorf("after install:\n%s", after)
	}
	if strings.Count(after, `"command": "`+claudeCommand+` --max-wait 40m0s"`) != 3 {
		t.Errorf("the other events lack the hook:\n%s", after)
	}
	// Uninstall takes it out all the same.
	if _, _, err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	p, err = PlanUninstall(path, Claude)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(p.After), "agent hook") {
		t.Errorf("after uninstall:\n%s", p.After)
	}
	for cmd, want := range map[string]bool{
		claudeCommand:               false,
		"pushward agent hook codex": false,
		"'/Users/a b/bin/pushward' agent hook claude --max-wait 1h0m0s": false,
		`'/tmp/it'\''s/pushward' agent hook claude`:                     false,
		wrappedCmd: true,
		"PUSHWARD_AGENT_DESK=away pushward agent hook claude": true,
		claudeCommand + " --on-timeout deny":                  true,
	} {
		h, _ := marshal(map[string]string{"command": cmd})
		if got := wrapped(h); got != want {
			t.Errorf("wrapped(%q) = %v", cmd, got)
		}
	}
	// What install writes on Windows is not wrapped either.
	for h, want := range map[string]bool{
		`{"command":"C:\\pushward.exe","args":["agent","hook","claude"]}`:                       false,
		`{"command":"C:\\pushward.exe","args":["agent","hook","claude","--max-wait","40m0s"]}`:  false,
		`{"command":"\"C:\\Program Files\\pushward\\pushward.exe\" agent hook codex"}`:          false,
		`{"command":"op","args":["run","--","C:\\pushward.exe","agent","hook","claude"]}`:       true,
		`{"command":"C:\\pushward.exe","args":["agent","hook","claude","--on-timeout","deny"]}`: true,
	} {
		if got := wrapped(json.RawMessage(h)); got != want {
			t.Errorf("wrapped(%s) = %v", h, got)
		}
	}
}

// A file in another layout keeps it, so uninstall gives back its bytes.
func TestInstallKeepsTheLayout(t *testing.T) {
	four := strings.ReplaceAll(claudeSettings, "  ", "    ")
	tabs := strings.ReplaceAll(claudeSettings, "  ", "\t")
	for name, content := range map[string]string{
		"four spaces": four,
		"tabs":        tabs,
		"no newline":  strings.TrimSuffix(claudeSettings, "\n"),
		"one line":    `{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/bin/done.sh"}]}]}}`,
		"empty":       "{}\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeSettings(t, content)
			install(t, path, Claude, claudeExe)
			got := read(t, path)
			switch name {
			case "four spaces":
				if !strings.Contains(got, "\n"+strings.Repeat(" ", 16)+"\"matcher\": \"AskUserQuestion|ExitPlanMode\",\n") {
					t.Errorf("not four spaces:\n%s", got)
				}
			case "tabs":
				if !strings.Contains(got, "\n\t\t\t\t\"matcher\": \"AskUserQuestion|ExitPlanMode\",\n") {
					t.Errorf("not tabs:\n%s", got)
				}
			case "one line":
				if strings.Contains(got, "\n") {
					t.Errorf("not one line:\n%s", got)
				}
			case "empty":
				if !strings.HasPrefix(got, "{\n  \"hooks\": {\n    \"PermissionRequest\": [\n") {
					t.Errorf("not two spaces:\n%s", got)
				}
			}
			p, err := PlanUninstall(path, Claude)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := p.Apply(); err != nil {
				t.Fatal(err)
			}
			if got := read(t, path); got != content {
				t.Errorf("after uninstall:\n%q\nwant:\n%q", got, content)
			}
		})
	}
}

// The hooks install writes into an empty file, for each system it writes
// them for. The macOS and Linux files are what 1.8 wrote but for the
// Notification matcher and the spinner text on Linux: Codex trusts a hook
// by its command, so a command that changed would have to be trusted again.
func TestInstallGolden(t *testing.T) {
	const winExe = `C:\Users\me\scoop\apps\pushward\current\pushward.exe`
	for _, c := range []struct {
		goos, name, exe string
		agent           Agent
		maxWait         time.Duration
	}{
		{"darwin", "claude", claudeExe, Claude, DefaultMaxWait},
		{"darwin", "claude40", "/Users/a b/bin/pushward", Claude, 40 * time.Minute},
		{"darwin", "codex", claudeExe, Codex, DefaultMaxWait},
		{"darwin", "codex40", claudeExe, Codex, 40 * time.Minute},
		{"linux", "claude", claudeExe, Claude, DefaultMaxWait},
		{"linux", "claude40", "/Users/a b/bin/pushward", Claude, 40 * time.Minute},
		{"linux", "codex", claudeExe, Codex, DefaultMaxWait},
		{"linux", "codex40", claudeExe, Codex, 40 * time.Minute},
		{"windows", "claude", winExe, Claude, DefaultMaxWait},
		{"windows", "claude40", `C:\Users\a b\bin\pushward.exe`, Claude, 40 * time.Minute},
		{"windows", "codex", winExe, Codex, DefaultMaxWait},
		{"windows", "codex40", winExe, Codex, 40 * time.Minute},
	} {
		p, err := PlanInstall(filepath.Join(t.TempDir(), "hooks.json"), c.agent, c.exe, c.maxWait, c.goos)
		if err != nil {
			t.Fatal(err)
		}
		// A checkout on Windows may have turned the newlines into CRLF.
		want := strings.ReplaceAll(read(t, filepath.Join("testdata", c.goos+"-"+c.name+".json")), "\r\n", "\n")
		if string(p.After) != want {
			t.Errorf("%s %s:\n%s\nwant:\n%s", c.goos, c.name, p.After, want)
		}
	}
}

// On Windows an install from 1.8, which wrote the POSIX command line there
// too, is moved to the forms the agents can run, in place; status and
// uninstall find them.
func TestInstallWindows(t *testing.T) {
	const exe = `C:\Users\me\scoop\apps\pushward\current\pushward.exe`
	for _, c := range []struct {
		agent  Agent
		golden string
		events string
	}{
		{Claude, "windows-claude.json", "PermissionRequest,PreToolUse,Notification,Stop"},
		{Codex, "windows-codex.json", "PermissionRequest,Stop"},
	} {
		path := writeSettings(t, "{}\n")
		// 1.8 quoted the path for a POSIX shell, with the old matcher and the
		// spinner text that any system but these three still gets.
		p, err := PlanInstall(path, c.agent, exe, DefaultMaxWait, "plan9")
		if err != nil {
			t.Fatal(err)
		}
		old := strings.Replace(string(p.After), "agent_needs_input|permission_prompt", "agent_needs_input", 1)
		if !strings.Contains(old, `"'C:\\Users\\me\\scoop\\apps\\pushward\\current\\pushward.exe' agent hook `) {
			t.Fatalf("not the 1.8 line:\n%s", old)
		}
		if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err = PlanInstall(path, c.agent, exe, DefaultMaxWait, "windows")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := p.Apply(); err != nil {
			t.Fatal(err)
		}
		if want := strings.ReplaceAll(read(t, filepath.Join("testdata", c.golden)), "\r\n", "\n"); read(t, path) != want {
			t.Errorf("%s after the upgrade:\n%s\nwant:\n%s", c.agent, read(t, path), want)
		}
		if p, _ := PlanInstall(path, c.agent, exe, DefaultMaxWait, "windows"); p.Changed() {
			t.Errorf("%s: a second install changed the file:\n%s", c.agent, p.After)
		}
		if events, err := Installed(path, c.agent); err != nil || strings.Join(events, ",") != c.events {
			t.Errorf("%s installed %v %v", c.agent, events, err)
		}
		p, err = PlanUninstall(path, c.agent)
		if err != nil {
			t.Fatal(err)
		}
		if string(p.After) != "{}\n" {
			t.Errorf("%s after uninstall:\n%s", c.agent, p.After)
		}
	}
}
