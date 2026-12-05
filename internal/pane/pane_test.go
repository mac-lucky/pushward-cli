package pane

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
)

// env is a hook's environment.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func onPath(names ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		if slices.Contains(names, name) {
			return "/usr/local/bin/" + name, nil
		}
		return "", exec.ErrNotFound
	}
}

const rexAppPath = "/Users/u/" + rexApp

func TestDetect(t *testing.T) {
	rex := map[string]string{"REX_BLOCK": "block:0001", "HOME": "/Users/u"}
	cmux := map[string]string{"CMUX_SURFACE_ID": "8F2D", "CMUX_WORKSPACE_ID": "W1", "CMUX_SOCKET_PATH": "/tmp/cmux-test.sock", "HOME": "/Users/u"}
	both := map[string]string{"REX_BLOCK": "block:0001", "CMUX_SURFACE_ID": "8F2D", "HOME": "/Users/u"}
	for _, c := range []struct {
		name   string
		env    map[string]string
		path   []string
		app    bool
		goos   string
		want   string
		bin    string
		socket string
		err    error
	}{
		{name: "rex on PATH", env: rex, path: []string{"rex"}, want: "Rex block block:0001", bin: "/usr/local/bin/rex"},
		{name: "rex in the app", env: rex, app: true, want: "Rex block block:0001", bin: rexAppPath},
		{name: "rex in the app on linux", env: rex, app: true, goos: "linux", err: ErrNoRexCLI},
		{name: "rex on PATH on linux", env: rex, path: []string{"rex"}, goos: "linux", want: "Rex block block:0001", bin: "/usr/local/bin/rex"},
		{name: "rex missing", env: rex, err: ErrNoRexCLI},
		{name: "cmux", env: cmux, want: "cmux surface 8F2D", socket: "/tmp/cmux-test.sock"},
		{name: "cmux, older socket variable", env: map[string]string{"CMUX_SURFACE_ID": "8F2D", "CMUX_SOCKET": "/tmp/old.sock"}, want: "cmux surface 8F2D", socket: "/tmp/old.sock"},
		{name: "cmux, default socket", env: map[string]string{"CMUX_SURFACE_ID": "8F2D", "HOME": "/Users/u"}, want: "cmux surface 8F2D", socket: "/Users/u/.local/state/cmux/cmux.sock"},
		{name: "cmux on linux", env: cmux, goos: "linux"},
		{name: "both", env: both, path: []string{"rex"}, want: "Rex block block:0001", bin: "/usr/local/bin/rex"},
		{name: "both, rex missing", env: both, want: "cmux surface 8F2D", socket: "/Users/u/.local/state/cmux/cmux.sock"},
		{name: "neither", env: map[string]string{"HOME": "/Users/u"}, path: []string{"rex"}},
		{name: "windows", env: both, path: []string{"rex"}, goos: "windows"},
	} {
		t.Run(c.name, func(t *testing.T) {
			goos := c.goos
			if goos == "" {
				goos = "darwin"
			}
			sys := System{
				Getenv:   env(c.env),
				LookPath: onPath(c.path...),
				Exists:   func(p string) bool { return c.app && p == rexAppPath },
				GOOS:     goos,
			}
			p, err := sys.Detect()
			if !errors.Is(err, c.err) || (err == nil) != (c.err == nil) {
				t.Errorf("err %v, want %v", err, c.err)
			}
			got := ""
			if p != nil {
				got = p.String()
			}
			if got != c.want {
				t.Fatalf("pane %q, want %q", got, c.want)
			}
			switch p := p.(type) {
			case *rexPane:
				if p.bin != c.bin {
					t.Errorf("rex CLI %q, want %q", p.bin, c.bin)
				}
			case *cmuxPane:
				if p.socket != c.socket {
					t.Errorf("socket %q, want %q", p.socket, c.socket)
				}
			}
		})
	}
}

// procs is a process table.
type procs map[int]Proc

func (ps procs) read(_ context.Context, pid int) (Proc, error) {
	p, ok := ps[pid]
	if !ok {
		return Proc{}, fmt.Errorf("no process %d", pid)
	}
	p.PID = pid
	return p, nil
}

// The hook (500) runs under a shell (400) Claude Code (200) started; Claude
// runs in a shell (150) under login (100).
func claudeTable() procs {
	return procs{
		500: {PPID: 400},
		400: {PPID: 200},
		200: {PPID: 150, PGID: 200, TPGID: 200, TTY: "ttys004"},
		150: {PPID: 100, PGID: 150, TPGID: 200, TTY: "ttys004"},
		100: {PPID: 1, PGID: 100, TPGID: 200, TTY: "ttys004"},
	}
}

// rexExec answers rex's process call with the foreground pid and its
// parents, and records every run.
type rexExec struct {
	mu   sync.Mutex
	runs [][]string
	fg   int
	anc  []int
	out  map[string]string
}

func (x *rexExec) run(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.runs = append(x.runs, append([]string{name, "stdin=" + stdin}, args...))
	if slices.Contains(args, "process") {
		anc := make([]map[string]int, len(x.anc))
		for i, pid := range x.anc {
			anc[i] = map[string]int{"pid": pid}
		}
		return json.Marshal(map[string]any{"foreground": map[string]int{"pid": x.fg}, "ancestors": anc})
	}
	if len(args) > 1 {
		if out, ok := x.out[args[1]]; ok {
			return []byte(out), nil
		}
	}
	return nil, nil
}

func rexWith(x *rexExec, table procs, pid int) *rexPane {
	return &rexPane{sys: System{Exec: x.run, Proc: table.read, PID: pid}, bin: "rex", block: "block:0001"}
}

func TestRexVerify(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		table func(procs)
		pid   int
		fg    int
		anc   []int
		ok    bool
	}{
		{name: "claude in the foreground", pid: 500, fg: 200, anc: []int{150, 100}, ok: true},
		// Claude Code runs the hook with no shell between.
		{name: "hook under claude", pid: 400, fg: 200, anc: []int{150, 100}, ok: true},
		// The hook's shell in Claude's own group, on its terminal.
		{name: "shell in claude's group", pid: 500, fg: 200, anc: []int{150, 100}, ok: true, table: func(ps procs) {
			ps[400] = Proc{PPID: 200, PGID: 200, TPGID: 200, TTY: "ttys004"}
		}},
		// Claude started a program that holds the foreground.
		{name: "a program claude started", pid: 500, fg: 300, anc: []int{200, 150, 100}, ok: true},
		{name: "unrelated foreground", pid: 500, fg: 900, anc: []int{901, 100}},
		// Another job of the shell Claude runs in holds the terminal: the
		// shell is the hook's grandparent and the foreground's parent, but
		// it is not the agent.
		{name: "a job beside claude", pid: 400, fg: 250, anc: []int{150, 100}, table: func(ps procs) {
			ps[200] = Proc{PPID: 150, PGID: 200, TPGID: 250, TTY: "ttys004"}
		}},
		// Claude in tmux in the pane: the pane's foreground is tmux's
		// client; Claude descends from tmux's server.
		{name: "tmux in between", pid: 500, fg: 800, anc: []int{150, 100}, table: func(ps procs) {
			ps[200] = Proc{PPID: 210, PGID: 200, TPGID: 200, TTY: "ttys009"}
			ps[210] = Proc{PPID: 220, PGID: 210}
			ps[220] = Proc{PPID: 1}
		}},
		// A wrapper between the shell and the hook puts Claude out of reach.
		{name: "too far up", pid: 600, fg: 200, anc: []int{150, 100}, table: func(ps procs) {
			ps[600] = Proc{PPID: 550}
			ps[550] = Proc{PPID: 500}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			table := claudeTable()
			if c.table != nil {
				c.table(table)
			}
			x := &rexExec{fg: c.fg, anc: c.anc}
			err := rexWith(x, table, c.pid).Verify(ctx)
			if (err == nil) != c.ok {
				t.Fatalf("verify: %v", err)
			}
			want := []string{"rex", "stdin=", "--autostart=false", "block", "call", "-s", "block:0001", "-b", "block:0001", "process"}
			if len(x.runs) != 1 || !slices.Equal(x.runs[0], want) {
				t.Errorf("runs %q", x.runs)
			}
		})
	}
	// A process table that cannot be read verifies nothing.
	x := &rexExec{fg: 200}
	if err := rexWith(x, procs{}, 500).Verify(ctx); err == nil {
		t.Error("verified with no process table")
	}
}

func TestRexReadKeyPaste(t *testing.T) {
	ctx := context.Background()
	x := &rexExec{out: map[string]string{
		"do": `{"text":"half a line\nline 1\nline 2\n","cut":true}`,
	}}
	p := rexWith(x, nil, 1)
	text, err := p.Read(ctx)
	if err != nil || text != "line 1\nline 2" {
		t.Fatalf("read %q %v", text, err)
	}
	if r := x.runs[0]; !slices.Equal(r[2:], []string{"--autostart=false", "do", "-", "--json", "block=block:0001", "bytes=32768"}) || !strings.HasPrefix(r[1], "stdin=\nlocal a = rex.args") {
		t.Errorf("read run %q", r)
	}
	x.runs = nil
	if err := p.Key(ctx, "2"); err != nil {
		t.Fatal(err)
	}
	if err := p.Key(ctx, KeyEnter); err != nil {
		t.Fatal(err)
	}
	if err := p.Paste(ctx, "keep it short"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"rex", "stdin=2", "--autostart=false", "send", "-s", "block:0001", "-b", "block:0001"},
		{"rex", "stdin=", "--autostart=false", "send-key", "-s", "block:0001", "-b", "block:0001", "enter"},
		{"rex", "stdin=\x1b[200~keep it short\x1b[201~", "--autostart=false", "send", "-s", "block:0001", "-b", "block:0001"},
	}
	if !slices.EqualFunc(x.runs, want, slices.Equal) {
		t.Errorf("runs\n got %q\nwant %q", x.runs, want)
	}
}

func TestLastLines(t *testing.T) {
	for _, c := range []struct {
		text string
		n    int
		cut  bool
		want string
	}{
		{"a\nb\nc\n", 2, false, "b\nc"},
		{"a\nb\nc", 5, false, "a\nb\nc"},
		{"tail of a line\nb\nc", 5, true, "b\nc"},
		{"only part", 5, true, "only part"},
		{"\xa9bad start\nok", 5, false, "bad start\nok"},
	} {
		if got := lastLines(c.text, c.n, c.cut); got != c.want {
			t.Errorf("lastLines(%q, %d, %v) = %q, want %q", c.text, c.n, c.cut, got, c.want)
		}
	}
}

// cmuxServer answers requests on the far end of a pipe the way cmux's
// socket does, and records them.
type cmuxServer struct {
	mu       sync.Mutex
	requests []map[string]any
	lines    []string
	reply    func(method string, params map[string]any) string
}

func (s *cmuxServer) dial(context.Context, string) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			s.mu.Lock()
			s.lines = append(s.lines, strings.TrimSpace(line))
			s.mu.Unlock()
			if strings.HasPrefix(line, "auth ") {
				_, _ = server.Write([]byte("OK\n"))
				continue
			}
			var req struct {
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.Unmarshal([]byte(line), &req)
			s.mu.Lock()
			s.requests = append(s.requests, map[string]any{"method": req.Method, "params": req.Params})
			s.mu.Unlock()
			_, _ = server.Write([]byte(s.reply(req.Method, req.Params) + "\n"))
			return
		}
	}()
	return client, nil
}

const cmuxTopReply = `{"ok":true,"result":{"windows":[{"workspaces":[{"title":"web","panes":[{"surfaces":[
	{"id":"11AA","ref":"surface:1","type":"terminal","tty":"ttys002"},
	{"id":"8F2D","ref":"surface:2","type":"terminal","tty":"ttys004"}]}]}]}]}}`

func cmuxWith(s *cmuxServer, table procs, pid int, environ map[string]string) *cmuxPane {
	return &cmuxPane{sys: System{Getenv: env(environ), Dial: s.dial, Proc: table.read, PID: pid}, socket: "/tmp/cmux-test.sock", surface: "8F2D"}
}

func TestCmuxVerify(t *testing.T) {
	ctx := context.Background()
	s := &cmuxServer{reply: func(method string, _ map[string]any) string {
		if method == "system.top" {
			return strings.ReplaceAll(cmuxTopReply, "\n", "")
		}
		return `{"ok":false,"error":{"code":"method_not_found","message":"no"}}`
	}}
	for _, c := range []struct {
		name  string
		table func(procs)
		pid   int
		ok    bool
	}{
		{name: "claude in the foreground", ok: true},
		// Started in the background of the surface's shell.
		{name: "background job", table: func(ps procs) { ps[200] = Proc{PPID: 150, PGID: 200, TPGID: 250, TTY: "ttys004"} }},
		// Under tmux Claude has tmux's terminal.
		{name: "tmux in between", table: func(ps procs) { ps[200] = Proc{PPID: 210, PGID: 200, TPGID: 200, TTY: "ttys009"} }},
		// Another surface's Claude.
		{name: "another surface", table: func(ps procs) { ps[200] = Proc{PPID: 150, PGID: 200, TPGID: 200, TTY: "ttys002"} }},
		// Nothing with a terminal: a Claude with no terminal of its own.
		{name: "no terminal", table: func(ps procs) { ps[200] = Proc{PPID: 150} }},
		// The hook exec'd under Claude, which another job of its shell put
		// in the background: the shell above it holds the surface's
		// terminal, but it is not the agent.
		{name: "a job beside claude", pid: 400, table: func(ps procs) {
			ps[200] = Proc{PPID: 150, PGID: 200, TPGID: 250, TTY: "ttys004"}
			ps[150] = Proc{PPID: 100, PGID: 150, TPGID: 250, TTY: "ttys004"}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			table := claudeTable()
			if c.table != nil {
				c.table(table)
			}
			pid := 500
			if c.pid != 0 {
				pid = c.pid
			}
			err := cmuxWith(s, table, pid, nil).Verify(ctx)
			if (err == nil) != c.ok {
				t.Fatalf("verify: %v", err)
			}
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.requests[0]["params"].(map[string]any); s.requests[0]["method"] != "system.top" || p["include_processes"] != false || p["all_windows"] != true {
		t.Errorf("request %v", s.requests[0])
	}
}

// A surface cmux does not list verifies nothing.
func TestCmuxVerifyUnlistedSurface(t *testing.T) {
	s := &cmuxServer{reply: func(string, map[string]any) string { return `{"ok":true,"result":{"windows":[]}}` }}
	if err := cmuxWith(s, claudeTable(), 500, nil).Verify(context.Background()); err == nil {
		t.Error("verified a surface cmux does not list")
	}
}

func TestCmuxReadKeyPaste(t *testing.T) {
	ctx := context.Background()
	s := &cmuxServer{reply: func(method string, _ map[string]any) string {
		if method == "surface.read_text" {
			return `{"ok":true,"result":{"text":"line 1\nline 2\n"}}`
		}
		return `{"ok":true,"result":null}`
	}}
	p := cmuxWith(s, nil, 1, map[string]string{"CMUX_SOCKET_PASSWORD": "pw-test"})
	text, err := p.Read(ctx)
	if err != nil || text != "line 1\nline 2" {
		t.Fatalf("read %q %v", text, err)
	}
	for _, key := range []string{"3", KeyEnter} {
		if err := p.Key(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Paste(ctx, "keep it short"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	got, _ := json.Marshal(s.requests)
	want := `[{"method":"surface.read_text","params":{"lines":60,"scrollback":true,"surface_id":"8F2D"}},` +
		`{"method":"surface.send_text","params":{"surface_id":"8F2D","text":"3"}},` +
		`{"method":"surface.send_key","params":{"key":"enter","surface_id":"8F2D"}},` +
		`{"method":"surface.send_text","params":{"surface_id":"8F2D","text":"keep it short"}}]`
	if string(got) != want {
		t.Errorf("requests\n got %s\nwant %s", got, want)
	}
	// The password goes first on every connection, as its own line.
	if s.lines[0] != "auth pw-test" || s.lines[2] != "auth pw-test" {
		t.Errorf("lines %q", s.lines)
	}
}

func TestCmuxReply(t *testing.T) {
	big := strings.Repeat("x", 200_000)
	for _, c := range []struct {
		name, input, want, err string
	}{
		{"the auth answer first", "OK\n{\"ok\":true,\"result\":{\"text\":\"hi\"}}\n", `{"text":"hi"}`, ""},
		{"a long line", `{"ok":true,"result":"` + big + `"}` + "\n", `"` + big + `"`, ""},
		{"a failure", `{"ok":false,"error":{"code":"not_found","message":"no surface"}}` + "\n", "", "cmux m: not_found"},
		{"closed early", "OK\n", "", "no reply"},
		{"not JSON", "what\n", "", "not JSON"},
	} {
		got, err := cmuxReply(bufio.NewReader(strings.NewReader(c.input)), "m")
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: err %v", c.name, err)
			}
			continue
		}
		if err != nil || string(got) != c.want {
			t.Errorf("%s: got %.40s, %v", c.name, got, err)
		}
	}
}

func TestParseProcesses(t *testing.T) {
	p, err := parsePS(59265, []byte("58843 59265 59265 ttys005\n"))
	if err != nil || p != (Proc{PID: 59265, PPID: 58843, PGID: 59265, TPGID: 59265, TTY: "ttys005"}) {
		t.Errorf("ps %+v %v", p, err)
	}
	if p, err := parsePS(8183, []byte("59265 8183 0 ??")); err != nil || p.TTY != "" || p.PPID != 59265 {
		t.Errorf("ps with no terminal %+v %v", p, err)
	}
	if _, err := parsePS(1, []byte("")); err == nil {
		t.Error("an empty ps line parsed")
	}
	p, err = parseStat(42, []byte("42 (a (b) c) S 7 42 42 34816 42 4194560 0"))
	if err != nil || p != (Proc{PID: 42, PPID: 7, PGID: 42, TPGID: 42}) {
		t.Errorf("stat %+v %v", p, err)
	}
	if !sameTTY("/dev/ttys004", "ttys004") || sameTTY("", "") || sameTTY("ttys004", "ttys005") {
		t.Error("sameTTY")
	}
}
