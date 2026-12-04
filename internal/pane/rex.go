package pane

// A Rex block, reached through the rex CLI, the interface Rex documents for
// scripts. Every call is one short rex run with --autostart=false, so a hook
// never starts a Rex server of its own, and it inherits the hook's
// REX_SERVER and REX_SESSION as rex reads them. The block is named with -s
// too: a block id names the session that holds it, and without it rex looks
// in the session REX_SESSION or REX_BLOCK names.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// rexTimeout bounds one rex run.
const rexTimeout = 10 * time.Second

// readBytes is how much of the end of the screen and scrollback a read
// fetches, and readLines how many of its last lines it keeps: the dialog is
// the last thing drawn, and a long session's scrollback runs to megabytes.
const (
	readBytes = 32 << 10
	readLines = 60
)

type rexPane struct {
	sys   System
	bin   string
	block string
}

func (p *rexPane) String() string { return "Rex block " + p.block }

// run is one rex command with stdin fed to it. Its output and errors stay
// out of the error: they can carry the pane's text.
func (p *rexPane) run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, rexTimeout)
	defer cancel()
	args = append([]string{"--autostart=false"}, args...)
	if p.sys.Exec != nil {
		return p.sys.Exec(ctx, stdin, p.bin, args...)
	}
	cmd := exec.CommandContext(ctx, p.bin, args...) // #nosec G204 -- the rex CLI, no shell
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("rex %s: %w", args[1], firstErr(ctx.Err(), err))
	}
	return out, nil
}

// firstErr is the first error that is set.
func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// target is the flags that name the block.
func (p *rexPane) target() []string { return []string{"-s", p.block, "-b", p.block} }

// rexProcess is the part of the block's process method this package reads:
// the terminal's foreground process and that process's parents, nearest
// first.
type rexProcess struct {
	Foreground *struct {
		PID int `json:"pid"`
	} `json:"foreground"`
	Ancestors []struct {
		PID int `json:"pid"`
	} `json:"ancestors"`
}

// chain is the foreground process and its parents, nearest first.
func (rp rexProcess) chain() []int {
	var pids []int
	if rp.Foreground != nil && rp.Foreground.PID > 0 {
		pids = append(pids, rp.Foreground.PID)
	}
	for _, a := range rp.Ancestors {
		pids = append(pids, a.PID)
	}
	return pids
}

// Verify asks Rex for the block's foreground process and its parents: one of
// them must be the hook's parent or grandparent. Claude Code is the
// foreground while its dialog is up, or the parent of a program it started
// there; under tmux or ssh the foreground is tmux's client or ssh, which the
// hook does not descend from.
func (p *rexPane) Verify(ctx context.Context) error {
	out, err := p.run(ctx, "", append([]string{"block", "call"}, append(p.target(), "process")...)...)
	if err != nil {
		return err
	}
	var rp rexProcess
	if err := json.Unmarshal(out, &rp); err != nil {
		return errors.New("rex process: unreadable reply")
	}
	parents, err := p.sys.parents(ctx)
	if err != nil {
		return err
	}
	return foregroundIsParent(rp.chain(), parents)
}

// foregroundIsParent checks that one of the hook's parents is the pane's
// foreground process or one of that process's parents.
func foregroundIsParent(chain []int, parents []Proc) error {
	for _, h := range parents {
		if slices.Contains(chain, h.PID) {
			return nil
		}
	}
	return errNotAgent
}

// rexRead is the Lua script that reads the end of a block's screen and
// scrollback in one rex run: format with max_bytes keeps the whole text on
// the server as a result, and blob_read takes what is past rex.args.from.
// A script attaches to the block's session before it calls the block.
const rexRead = `
local a = rex.args
local found = rex.call("target.resolve", { kinds = { "session" }, queries = { a.block } })
local hit = found.results and found.results[1]
if not hit or hit.status ~= "resolved" then error("no session holds the block") end
local session = hit.target.session_id
rex.call("session.attach", { session_id = session })
local function method(name, args)
  return rex.call("block.method", { session_id = session, block_id = a.block, method = name, args = args })
end
local first = method("format", { trim = true, max_bytes = 1 })
if not first.id then return { text = first.content or "" } end
local from = math.max(0, first.total - a.bytes)
local parts, offset = {}, from
while true do
  local part = method("blob_read", { id = first.id, offset = offset })
  local data = part.data or ""
  parts[#parts + 1] = data
  offset = offset + #data
  if part.eof or data == "" then break end
end
return { text = table.concat(parts), cut = from > 0 }
`

func (p *rexPane) Read(ctx context.Context) (string, error) {
	out, err := p.run(ctx, rexRead, "do", "-", "--json", "block="+p.block, "bytes="+strconv.Itoa(readBytes))
	if err != nil {
		return "", err
	}
	var reply struct {
		Text string `json:"text"`
		Cut  bool   `json:"cut"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return "", errors.New("rex read: unreadable reply")
	}
	return lastLines(reply.Text, readLines, reply.Cut), nil
}

// lastLines is the last n lines of text, less the first line when the read
// began inside it.
func lastLines(text string, n int, cut bool) string {
	lines := strings.Split(strings.ToValidUTF8(strings.TrimRight(text, "\n"), ""), "\n")
	if cut && len(lines) > 1 {
		lines = lines[1:]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Key types a single character as text and presses a named key with
// send-key.
func (p *rexPane) Key(ctx context.Context, key string) error {
	if utf8.RuneCountInString(key) == 1 {
		return p.send(ctx, key)
	}
	_, err := p.run(ctx, "", append(append([]string{"send-key"}, p.target()...), key)...)
	return err
}

// Paste sends text wrapped the way a terminal wraps a paste for a program
// that turned bracketed paste on, as Claude Code does: its input takes the
// text whole.
func (p *rexPane) Paste(ctx context.Context, text string) error {
	return p.send(ctx, bracketed(text))
}

// send types text as input, read from stdin so it never shows in a process
// listing.
func (p *rexPane) send(ctx context.Context, text string) error {
	_, err := p.run(ctx, text, append([]string{"send"}, p.target()...)...)
	return err
}

func bracketed(text string) string { return "\x1b[200~" + text + "\x1b[201~" }
