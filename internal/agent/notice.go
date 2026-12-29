package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// waitingText is the notice for a prompt left in the terminal.
const waitingText = "A prompt is waiting in the terminal"

// needsInput sends a notice when a background session starts waiting on the
// user, or a prompt is left in the terminal while the user is away. Claude
// Code sends permission_prompt once per dialog, 6 seconds after it asks,
// while the PermissionRequest hook may still be waiting. A dialog whose hook
// counted the user as away, or that already got its notice, left a dialog
// file, and permission_prompt takes it instead of pushing again: that hook
// tells the user itself if the prompt ends up in the terminal. A dialog that
// showed while the user was at the desk left none and stays silent after
// they leave, unless they left within those 6 seconds.
// idle_prompt, which an older install still asks for, is not passed on: it
// comes about a minute after Stop, and with the same collapse id its generic
// text would replace the finished notice and push a second time.
func (r *Runner) needsInput(ctx context.Context, in Input) {
	switch in.NotificationType {
	case "agent_needs_input":
		r.notice(ctx, in, Claude.Name()+" needs you", in.Message, "Waiting for your input")
	case "permission_prompt":
		if r.dialogs(in, true) {
			r.logf("%s: notice: left to the dialog's own hook", in.noticeID())
			return
		}
		// At the desk the user sees the dialog, even with --notices always.
		if r.Opts.Notices == "always" && r.atDesk(ctx) {
			return
		}
		r.notice(ctx, in, Claude.Name()+" needs you", in.Message, waitingText)
	}
}

// noticeWithin bounds a notice sent from a hook the agent waits on before it
// shows its own dialog, so a slow API does not hold the dialog up.
const noticeWithin = 5 * time.Second

// heldNotice is a "needs you" notice sent from such a hook.
func (r *Runner) heldNotice(ctx context.Context, agent Agent, in Input, text, fallback string) bool {
	ctx, cancel := context.WithTimeout(ctx, noticeWithin)
	defer cancel()
	return r.notice(ctx, in, agent.Name()+" needs you", text, fallback)
}

// dialogNotice sends the notice for a dialog the hook leaves to the terminal
// (a plan review, a question it cannot ask) and leaves a dialog file for it:
// Claude Code sends permission_prompt for that dialog 6 seconds after showing
// it, which would push a second time under the same collapse id.
func (r *Runner) dialogNotice(ctx context.Context, in Input, text, fallback string) {
	// The file goes first, so a slow send still finds it in place.
	r.leftNotice(ctx, in, r.addDialog(in), text, fallback)
}

// leftNotice sends the notice for a dialog left to the terminal, whose
// dialog file is at path. A notice that did not go out takes the file away
// and leaves the permission_prompt to try.
func (r *Runner) leftNotice(ctx context.Context, in Input, path, text, fallback string) {
	if !r.heldNotice(ctx, Claude, in, text, fallback) && path != "" {
		_ = os.Remove(path)
	}
}

// dialogFor is how long a dialog file stands for the permission_prompt that
// follows its dialog.
const dialogFor = time.Minute

// answeredFor is how long it stands once its hook has the answer, for a
// permission_prompt Claude Code sent just before it, whose hook may be slow
// to start. Under 6 seconds: the session's next dialog starts after the
// answer, so its permission_prompt comes 6 seconds later at the earliest.
const answeredFor = 5 * time.Second

// answerDialog writes the time of the answer into a dialog file the
// permission_prompt has not taken yet.
func (r *Runner) answerDialog(path string) {
	if path == "" {
		return
	}
	// No O_CREATE: a file already taken stays gone.
	f, err := os.OpenFile(path, os.O_WRONLY, 0) // #nosec G304 -- the file addDialog made in the Dialogs directory
	if err != nil {
		return
	}
	_, err = f.WriteString(strconv.FormatInt(time.Now().UnixNano(), 10))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		r.logf("dialog: %s", describe(err))
	}
}

// standing reports whether a dialog file made at made still stands at now:
// empty while its hook waits, it holds the time of the answer once there is
// one. Content that is no time after made is that time still being written.
func standing(path string, made, now time.Time) bool {
	b, err := os.ReadFile(path) // #nosec G304 -- a file listed in the Dialogs directory
	if err != nil {
		return false
	}
	if len(b) == 0 {
		return true
	}
	ns, err := strconv.ParseInt(string(b), 10, 64)
	at := time.Unix(0, ns)
	return err != nil || at.Before(made) || now.Sub(at) < answeredFor
}

// addDialog leaves a file for one dialog of this session in the Dialogs
// directory, named <notice id>-<unix nanos>-<random>, and returns its path.
// One file per dialog, so hooks running at the same time never rewrite each
// other's.
func (r *Runner) addDialog(in Input) (path string) {
	if r.Dialogs == "" {
		return ""
	}
	r.dialogs(in, false)
	err := os.MkdirAll(r.Dialogs, 0o700)
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(r.Dialogs, in.noticeID()+"-"+strconv.FormatInt(time.Now().UnixNano(), 10)+"-*"); err == nil {
			path = f.Name()
			err = f.Close()
		}
	}
	if err != nil {
		r.logf("%s: dialog: %s", in.noticeID(), describe(err))
	}
	return path
}

// dialogs removes the files older than dialogFor, of any session, and with
// take one fresh file of this session's, reporting whether it took one.
// Two hooks never take the same file.
func (r *Runner) dialogs(in Input, take bool) (took bool) {
	if r.Dialogs == "" {
		return false
	}
	entries, err := os.ReadDir(r.Dialogs)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.logf("%s: dialog: %s", in.noticeID(), describe(err))
		}
		return false
	}
	// Read after the listing: no file in it is younger than now.
	now := time.Now()
	mine := in.noticeID() + "-"
	for _, e := range entries {
		path := filepath.Join(r.Dialogs, e.Name())
		made := dialogTime(e.Name())
		switch age := now.Sub(made); {
		case age < 0 || age >= dialogFor:
			_ = os.Remove(path)
		case take && !took && strings.HasPrefix(e.Name(), mine) && standing(path, made, now):
			_, _, took = takeFile(path)
		}
	}
	return took
}

// dialogTime reads the time out of a dialog file's name; the zero time, which
// counts as stale, for a name that has none.
func dialogTime(name string) time.Time {
	f := strings.Split(name, "-")
	if len(f) != 4 {
		return time.Time{}
	}
	ns, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// finished sends a notice when a turn ends, with the agent's last message.
// A turn that ends with a subagent or a workflow still running has only
// paused: Claude goes on by itself once it reports, so nothing is sent until
// the turn after that. A shell command may as well be a server that runs all
// day, so the notice goes out and says what still runs.
func (r *Runner) finished(ctx context.Context, agent Agent, in Input) {
	if in.resumes() {
		// Back at the desk the last notice still goes.
		if r.Opts.Notices == "away" && r.atDesk(ctx) {
			r.takeBackNotice(ctx, in)
		}
		r.logf("%s: notice: the session goes on by itself, nothing sent", in.noticeID())
		return
	}
	msg := ""
	if in.LastAssistantMessage != nil {
		msg = *in.LastAssistantMessage
	}
	title := agent.Name() + " finished"
	if n := len(in.BackgroundTasks); n > 0 {
		title += ", " + plural(n, "background task") + " still running"
	}
	r.notice(ctx, in, title, msg, "Done")
}

// resumes reports whether the session goes on without the user: a subagent
// or a workflow of it still runs.
func (in Input) resumes() bool {
	return slices.ContainsFunc(in.BackgroundTasks, func(t backgroundTask) bool {
		return t.Type == "subagent" || t.Type == "workflow"
	})
}

// notice sends a plain notification, only while the user is away from the
// desk unless --notices always, and reports whether it went out. A session's
// notices share a collapse id, so the newest replaces the one before, until
// a turn that ends with the user at the desk takes the last one back.
func (r *Runner) notice(ctx context.Context, in Input, title, text, fallback string) bool {
	if r.Opts.Notices == "off" {
		return false
	}
	if r.Opts.Notices != "always" && r.atDesk(ctx) {
		if in.Event == "Stop" {
			r.takeBackNotice(ctx, in)
		}
		return false
	}
	if r.CheckKey(ctx) != nil {
		return false
	}
	body := cut(oneLine(maskSecrets(text)), 200)
	if body == "" {
		body = fallback
	}
	id, up := r.noticeCollapse(in)
	n := map[string]any{
		"title":       title,
		"body":        body,
		"level":       "active",
		"collapse_id": id,
		"thread_id":   threadID,
	}
	if repo := in.repo(); repo != "" {
		n["subtitle"] = repo
	}
	if err := ctx.Err(); err != nil {
		// Nothing would leave, and the marker would cost a take-back.
		r.logf("%s: notice: %s", in.noticeID(), describe(err))
		return false
	}
	// Marked before the send: one that timed out may still have been
	// delivered, and the next notice must replace it under the same id.
	r.markNotice(in, id)
	_, err := r.Call(ctx, "createNotification", nil, nil, n)
	r.logf("%s: notice: %s", in.noticeID(), describe(err))
	if !up && !mayHaveSent(err) {
		// Refused, or never sent: nothing went out under the new id, and a
		// take-back would spend one of the account's few retracts on it.
		path := r.noticeMarker(in)
		if b, _ := os.ReadFile(path); string(b) == id { // #nosec G304 -- this session's marker
			_ = os.Remove(path)
		}
	}
	return err == nil
}

// noticeFor is how long a notice marker stands: a session that ends no turn
// at the desk for that long keeps its last notice on the devices.
const noticeFor = 24 * time.Hour

// noticeMarker is the file that holds the collapse id of this session's
// notice while it may still be up, named by the session's notice id in a
// directory beside Dialogs; "" when there is no Dialogs directory.
func (r *Runner) noticeMarker(in Input) string {
	if r.Dialogs == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(r.Dialogs), "agent-notices", in.noticeID())
}

// noticeCollapse is the collapse id for this session's next notice, and
// whether a notice may be up under it: the one in its marker, so the notice
// replaces the one up, else a new one. An id that was taken back is never
// sent again: its retract, a delayed silent push, could take the new notice
// down. With no marker nothing is taken back, and the session keeps its
// notice id.
func (r *Runner) noticeCollapse(in Input) (string, bool) {
	path := r.noticeMarker(in)
	if path == "" {
		return in.noticeID(), false
	}
	b, _ := os.ReadFile(path) // #nosec G304 -- this session's marker
	if id := string(b); strings.HasPrefix(id, in.noticeID()+"-") && len(id) <= 64 {
		return id, true
	}
	return in.noticeID() + "-" + rand.Text(), false
}

// markNotice leaves this session's marker holding id, rewritten so its time
// is the last notice's, and removes the markers older than noticeFor, of any
// session.
func (r *Runner) markNotice(in Input, id string) {
	path := r.noticeMarker(in)
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) >= noticeFor {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		err = os.WriteFile(path, []byte(id), 0o600)
	}
	if err != nil {
		r.logf("%s: notice marker: %s", in.noticeID(), describe(err))
	}
}

// takeBackNotice retracts this session's notice when its marker says one
// went out within noticeFor. Only the hook that takes the marker retracts.
// The retract has the cleanup budget, like the prompt's. A take-back
// PushWard turned away for its rate limit took nothing back, so the marker
// goes back with its time: the next Stop at the desk tries again and the next
// notice replaces the one up, unless a newer notice marked the session
// meanwhile. Any other refusal would come again, and is not retried.
func (r *Runner) takeBackNotice(ctx context.Context, in Input) {
	path := r.noticeMarker(in)
	if path == "" {
		return
	}
	// An older marker goes as the sweep would take it, with no retract.
	id, written, took := takeFile(path)
	if !took || len(id) == 0 || time.Since(written) >= noticeFor {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWithin)
	defer cancel()
	_, err := r.Call(ctx, "retractNotifications", nil, nil, map[string]any{"collapse_id": string(id)})
	r.logf("%s: retracted the notice: %s", in.noticeID(), describe(err))
	if isStatus(err, http.StatusTooManyRequests) {
		putBack(path, id, written)
	}
}

// putBack writes a taken marker back unless one is there again.
func putBack(path string, id []byte, written time.Time) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- this session's marker
	if err != nil {
		return
	}
	_, err = f.Write(id)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chtimes(path, written, written)
	}
	if err != nil {
		_ = os.Remove(path)
	}
}
