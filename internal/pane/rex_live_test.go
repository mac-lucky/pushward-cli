//go:build rexlive

// TestRexLive drives a real Rex: it opens a scratch session running a
// throwaway Claude Code in plan mode, waits for its plan dialog, checks the
// pane, and answers the plan twice with feedback, the second time with none,
// so Claude Code keeps planning and runs nothing. The session is killed at
// the end.
//
// Run it from a terminal on a Mac where Rex is running and claude is
// installed and signed in; it uses your Claude account for two short turns:
//
//	go test -tags rexlive -run TestRexLive -v ./internal/pane/
//
// The throwaway Claude loads no user settings (--setting-sources project),
// so none of your own hooks run; its only hook is a script that records its
// pid and waits, standing in for the PushWard hook while the dialog is up.
package pane

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRexLive(t *testing.T) {
	ctx := context.Background()
	bin := System{}.rexBinary("darwin")
	if bin == "" {
		t.Skip("no rex CLI")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(dir, "hook.sh")
	script := "#!/bin/sh\necho $$ > " + dir + "/hook.pid.tmp && mv " + dir + "/hook.pid.tmp " + dir + "/hook.pid\ncat > " + dir + "/input.json\nsleep 120\n"
	if err := os.WriteFile(hook, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"PermissionRequest":[{"matcher":"ExitPlanMode","hooks":[{"type":"command","command":"` + hook + `","timeout":180}]}]}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := exec.CommandContext(ctx, bin, "--autostart=false", "new", "pushward-live", "-c", dir, "--json", "--interactive", "--",
		"claude", "--setting-sources", "project", "--settings", filepath.Join(dir, "settings.json"), "--permission-mode", "plan").Output()
	if err != nil {
		t.Fatalf("rex new: %v", err)
	}
	var created struct {
		SessionID string `json:"session_id"`
		Windows   []struct {
			Blocks []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := json.Unmarshal(out, &created); err != nil || len(created.Windows) == 0 || len(created.Windows[0].Blocks) == 0 {
		t.Fatalf("rex new: %s %v", out, err)
	}
	defer func() { _ = exec.Command(bin, "--autostart=false", "kill", created.SessionID).Run() }()
	p := &rexPane{sys: System{}, bin: bin, block: created.Windows[0].Blocks[0]}
	t.Log("scratch", p)

	// Claude Code starts; a folder it has not seen asks for trust first.
	until(t, 60*time.Second, func() bool {
		screen, err := p.Read(ctx)
		if err != nil {
			return false
		}
		if strings.Contains(screen, "trust this folder") {
			// A key that comes while the dialog is drawn is dropped, and
			// Enter on its first row exits: each key waits, and Enter
			// waits for the caret on the second row.
			time.Sleep(Settle)
			if strings.Contains(screen, "\u276F Yes, I trust") {
				_ = p.Key(ctx, KeyEnter)
			} else {
				_ = p.Key(ctx, "down")
			}
			return false
		}
		return strings.Contains(screen, "plan mode")
	})
	// This test is no descendant of that Claude Code.
	if err := p.Verify(ctx); err == nil {
		t.Fatal("the test passed for the pane's agent")
	}

	ask := func(prompt string) (Plan, int) {
		_ = os.Remove(filepath.Join(dir, "hook.pid"))
		if err := p.Paste(ctx, prompt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if err := p.Key(ctx, KeyEnter); err != nil {
			t.Fatal(err)
		}
		var pid int
		until(t, 120*time.Second, func() bool {
			b, err := os.ReadFile(filepath.Join(dir, "hook.pid"))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			return err == nil && pid > 0
		})
		var in struct {
			ToolInput struct {
				Plan string `json:"plan"`
				File string `json:"planFilePath"`
			} `json:"tool_input"`
		}
		until(t, 10*time.Second, func() bool {
			b, err := os.ReadFile(filepath.Join(dir, "input.json"))
			return err == nil && json.Unmarshal(b, &in) == nil
		})
		return Plan{Text: in.ToolInput.Plan, File: in.ToolInput.File}, pid
	}

	answer := func(plan Plan, pid int, text string) {
		// The pane checked as the hook would: from the hook's own process.
		hooked := &rexPane{sys: System{PID: pid}, bin: bin, block: p.block}
		if err := hooked.Verify(ctx); err != nil {
			t.Fatalf("verify from the hook: %v", err)
		}
		d, seen, err := WaitPlan(ctx, hooked, plan, 30*time.Second)
		if err != nil {
			screen, _ := p.Read(ctx)
			t.Fatalf("no plan dialog: %v\n%s", err, screen)
		}
		t.Logf("question %q, choices %+v, feedback row %d", d.Question, d.Choices, d.Feedback)
		if d.Feedback < 0 {
			t.Fatal("no feedback row")
		}
		if err := Answer(ctx, hooked, d, seen, d.Feedback, text); err != nil {
			screen, _ := p.Read(ctx)
			t.Fatalf("answer: %v\n%s", err, screen)
		}
	}

	plan, pid := ask("Plan only: a one-line plan to create an empty file named live.txt in this folder. Call ExitPlanMode right away, without exploring.")
	answer(plan, pid, "Name the file live2.txt instead")
	// The feedback sends Claude Code back to planning, and the revised plan
	// asks again: answered with no feedback, it keeps planning.
	until(t, 120*time.Second, func() bool {
		b, err := os.ReadFile(filepath.Join(dir, "input.json"))
		return err == nil && strings.Contains(string(b), "live2")
	})
	b, _ := os.ReadFile(filepath.Join(dir, "hook.pid"))
	pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	var in struct {
		ToolInput struct {
			Plan string `json:"plan"`
			File string `json:"planFilePath"`
		} `json:"tool_input"`
	}
	b, _ = os.ReadFile(filepath.Join(dir, "input.json"))
	_ = json.Unmarshal(b, &in)
	answer(Plan{Text: in.ToolInput.Plan, File: in.ToolInput.File}, pid, "")
	screen, _ := p.Read(ctx)
	if !strings.Contains(screen, "Rejected") {
		t.Errorf("the plan was not sent back:\n%s", screen)
	}
	if _, err := os.Stat(filepath.Join(dir, "live2.txt")); err == nil {
		t.Error("the plan ran")
	}
}

// until checks done every half second until it holds, failing the test
// after within.
func until(t *testing.T, within time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("not done in %s", within)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
