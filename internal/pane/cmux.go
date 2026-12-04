package pane

// A cmux surface, reached over cmux's control socket: one JSON request per
// line, one JSON reply line ({"ok":true,"result":...} or {"ok":false,
// "error":...}), on a connection of its own. cmux sets CMUX_SURFACE_ID in
// each of its terminals, and CMUX_SOCKET_PATH (CMUX_SOCKET in older builds)
// to its socket; CMUX_SOCKET_PASSWORD, when set, is sent first as `auth`.

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// cmuxTimeout bounds one request.
const cmuxTimeout = 10 * time.Second

// cmuxDefaultSocket is where cmux's own CLI looks when the environment names
// no socket, under the home directory.
const cmuxDefaultSocket = ".local/state/cmux/cmux.sock"

type cmuxPane struct {
	sys     System
	socket  string
	surface string
}

func (p *cmuxPane) String() string { return "cmux surface " + p.surface }

// cmuxSocket is the socket the environment names, else cmux's default.
func (s System) cmuxSocket() string {
	for _, k := range []string{"CMUX_SOCKET_PATH", "CMUX_SOCKET"} {
		if v := strings.TrimSpace(s.getenv(k)); v != "" {
			return v
		}
	}
	if home := s.getenv("HOME"); home != "" {
		return filepath.Join(home, cmuxDefaultSocket)
	}
	return ""
}

func (p *cmuxPane) dial(ctx context.Context) (net.Conn, error) {
	if p.socket == "" {
		return nil, errors.New("no cmux socket")
	}
	if p.sys.Dial != nil {
		return p.sys.Dial(ctx, p.socket)
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", p.socket)
}

// call makes one request and decodes its result into out. A failure says
// the method and cmux's error code, never the pane's text.
func (p *cmuxPane) call(ctx context.Context, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(ctx, cmuxTimeout)
	defer cancel()
	conn, err := p.dial(ctx)
	if err != nil {
		return fmt.Errorf("cmux socket: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	req, err := json.Marshal(map[string]any{"id": requestID(), "method": method, "params": params})
	if err != nil {
		return err
	}
	var payload []byte
	if pw := p.sys.getenv("CMUX_SOCKET_PASSWORD"); pw != "" && !strings.ContainsAny(pw, "\r\n") {
		payload = append(payload, "auth "+pw+"\n"...)
	}
	payload = append(append(payload, req...), '\n')
	if _, err := conn.Write(payload); err != nil {
		return fmt.Errorf("cmux %s: %w", method, firstErr(ctx.Err(), err))
	}
	result, err := cmuxReply(bufio.NewReader(conn), method)
	if err != nil {
		return firstErr(ctx.Err(), err)
	}
	if out == nil || len(result) == 0 || string(result) == "null" {
		return nil
	}
	if err := json.Unmarshal(result, out); err != nil {
		return fmt.Errorf("cmux %s: unreadable result", method)
	}
	return nil
}

// cmuxReply reads lines until one is the reply. The answer to auth is a bare
// OK line. A whole line at a time, not a Scanner: system.top is one line of
// far more than a Scanner's 64 KB.
func cmuxReply(r *bufio.Reader, method string) (json.RawMessage, error) {
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("cmux %s: no reply", method)
		}
		text := strings.TrimSpace(string(line))
		if text == "" || text == "OK" || strings.HasPrefix(text, "OK ") || text == "PONG" {
			continue
		}
		var reply struct {
			OK     *bool           `json:"ok"`
			Result json.RawMessage `json:"result"`
			Error  struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &reply) != nil {
			return nil, fmt.Errorf("cmux %s: a reply that is not JSON", method)
		}
		if reply.OK != nil && !*reply.OK {
			return nil, fmt.Errorf("cmux %s: %s", method, firstNonEmpty(reply.Error.Code, "error"))
		}
		return reply.Result, nil
	}
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// requestID is a random version 4 UUID.
func requestID() string {
	var u [16]byte
	_, _ = rand.Read(u[:])
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:])
}

// cmuxSurface is the part of a system.top surface this package reads.
type cmuxSurface struct {
	ID  string `json:"id"`
	Ref string `json:"ref"`
	TTY string `json:"tty"`
}

type cmuxTop struct {
	Windows []struct {
		Workspaces []struct {
			Panes []struct {
				Surfaces []cmuxSurface `json:"surfaces"`
			} `json:"panes"`
		} `json:"workspaces"`
	} `json:"windows"`
}

// tty is the terminal of the surface with id (or ref), "" when it is not
// listed.
func (t cmuxTop) tty(id string) string {
	for _, w := range t.Windows {
		for _, ws := range w.Workspaces {
			for _, pn := range ws.Panes {
				for _, s := range pn.Surfaces {
					if s.ID == id || s.Ref == id {
						return s.TTY
					}
				}
			}
		}
	}
	return ""
}

// Verify reads the surface's terminal from system.top, without its process
// tree, which can take seconds on a busy Mac. The hook's nearest parent with
// a controlling terminal, Claude Code itself, must have the surface's
// terminal and be in its foreground group: under tmux it has tmux's terminal,
// and over ssh it runs on another computer.
func (p *cmuxPane) Verify(ctx context.Context) error {
	var top cmuxTop
	if err := p.call(ctx, "system.top", map[string]any{"all_windows": true, "include_processes": false}, &top); err != nil {
		return err
	}
	tty := top.tty(p.surface)
	if tty == "" {
		return errors.New("cmux lists no terminal for the surface")
	}
	parents, err := p.sys.parents(ctx)
	if err != nil {
		return err
	}
	return foregroundOn(tty, parents)
}

// foregroundOn checks that the first of the hook's parents with a
// controlling terminal has tty, in its foreground group.
func foregroundOn(tty string, parents []Proc) error {
	for _, h := range parents {
		if h.TTY == "" {
			continue
		}
		if sameTTY(h.TTY, tty) && h.PGID > 0 && h.PGID == h.TPGID {
			return nil
		}
		break
	}
	return errNotAgent
}

func (p *cmuxPane) Read(ctx context.Context) (string, error) {
	var res struct {
		Text string `json:"text"`
	}
	params := map[string]any{"surface_id": p.surface, "scrollback": true, "lines": readLines}
	if err := p.call(ctx, "surface.read_text", params, &res); err != nil {
		return "", err
	}
	return lastLines(res.Text, readLines, false), nil
}

// Key types a single character as text, which is what pressing it does, and
// presses a named key with send_key.
func (p *cmuxPane) Key(ctx context.Context, key string) error {
	if utf8.RuneCountInString(key) == 1 {
		return p.call(ctx, "surface.send_text", map[string]any{"surface_id": p.surface, "text": key}, nil)
	}
	return p.call(ctx, "surface.send_key", map[string]any{"surface_id": p.surface, "key": key}, nil)
}

// Paste sends text with send_text, which cmux delivers as one paste.
func (p *cmuxPane) Paste(ctx context.Context, text string) error {
	return p.call(ctx, "surface.send_text", map[string]any{"surface_id": p.surface, "text": text}, nil)
}
