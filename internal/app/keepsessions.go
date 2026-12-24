package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// Claude Code stops an open session after a switch to ask whether it may go on with the other account. "Keep open
// sessions going" turns that question off in ~/.claude/settings.json. It is off until the user turns it on, because the
// account they switch to then sees the conversation: the daemon asks once, when a second account is saved. That file is
// the only place it is in, so what baton shows holds whoever wrote it there.

var errClaudeSettings = errors.New("baton can't read ~/.claude/settings.json, so it left the file alone")

// ErrSettingStays is Uninstall's error when it is done but for the line it added to Claude Code's settings.
var ErrSettingStays = errors.New("The line baton added to ~/.claude/settings.json, " + doctor.AccountDialogEnv + ", is still there")

// KeepSessionsQuestion is what the daemon asks.
const KeepSessionsQuestion = "Should open Claude Code sessions go on by themselves after a switch?\n\nWithout this, Claude Code stops each one and asks first. With it, the account you switch to sees the conversation so far. baton sets this in ~/.claude/settings.json, for sessions you start from now on.\n\nYou can change it later in Settings > Chats and sessions."

// sessionsGoOn reports whether Claude Code's settings turn its question off.
func sessionsGoOn() bool {
	b, _ := os.ReadFile(filepath.Join(paths.ClaudeHome(), "settings.json"))
	return questionOff(claudeEnv(b)[doctor.AccountDialogEnv])
}

// questionOff reports whether v, the value of doctor.AccountDialogEnv, turns the question off.
func questionOff(v any) bool { return slices.Contains([]string{"1", "true"}, fmt.Sprint(v)) }

// askKeepSessions asks the question when it is due. It returns at once, since the dialog waits for the user, and calls
// refresh after an answer. A question that baton's end cut off comes back at the next start.
func (a *App) askKeepSessions(ctx context.Context, refresh func()) error {
	if a.AskKeepSessions == nil || a.keepAsked {
		return nil
	}
	due, err := a.keepSessionsDue()
	if err != nil || !due {
		return err
	}
	a.keepAsked = true
	go func() {
		on, ok := a.AskKeepSessions(ctx)
		if !ok || ctx.Err() != nil {
			return
		}
		if err := a.Work(func() error { return a.setKeepSessions(on, true) }); err != nil && ctx.Err() == nil {
			a.Report("keep open sessions going", err)
		}
		refresh()
	}()
	return nil
}

// keepSessionsDue reports whether to ask: there are two accounts to switch between and the user hasn't chosen yet. A
// value they wrote into Claude Code's settings is a choice too, and baton only takes note of it.
func (a *App) keepSessionsDue() (bool, error) {
	if st, err := a.Store.State(); err != nil || st.SessionsAsked {
		return false, err
	}
	if accts, err := a.Store.Accounts(); err != nil || len(accts) < 2 {
		return false, err
	}
	if _, err := os.Stat(paths.ClaudeHome()); err != nil { // no Claude Code to set up
		return false, nil
	}
	b, err := os.ReadFile(filepath.Join(paths.ClaudeHome(), "settings.json"))
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(bytes.TrimSpace(b)) == 0 {
		return true, nil
	}
	if err != nil || !json.Valid(b) {
		return false, errClaudeSettings
	}
	if _, there := claudeEnv(b)[doctor.AccountDialogEnv]; !there {
		return true, nil
	}
	return false, a.updateState(func(s *state.State) { s.SessionsAsked = true })
}

// SetKeepSessions turns "Keep open sessions going" on or off, and Claude Code's question with it. Asked for by the
// user, so it also replaces a value that is there.
func (a *App) SetKeepSessions(on bool) error { return a.setKeepSessions(on, false) }

// setKeepSessions is SetKeepSessions; answer says that on answers the daemon's question. A choice made in the menu or
// the CLI while the dialog was open wins over that, and a no leaves Claude Code's settings alone.
func (a *App) setKeepSessions(on, answer bool) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil || answer && st.SessionsAsked {
		return err
	}
	if _, err := os.Stat(paths.ClaudeHome()); on && errors.Is(err, fs.ErrNotExist) { // nowhere to put it
		return errors.New("there is no ~/.claude folder yet. Open Claude Code once, then try again.")
	}
	wrote := false
	if on || !answer {
		if wrote, err = dontAskInClaude(on); err != nil {
			return err
		}
	}
	st.SessionsAsked, st.SessionsKept = true, on && (wrote || st.SessionsKept) // a line the user wrote stays theirs
	return a.Store.SaveState(st)
}

// dontAskInClaude puts the setting that turns Claude Code's question off into its settings, or takes it out, and reports
// whether that changed them.
func dontAskInClaude(on bool) (wrote bool, err error) {
	return editClaudeSettings(func(b []byte) (_ []byte, err error) {
		switch v, there := claudeEnv(b)[doctor.AccountDialogEnv]; {
		case on && questionOff(v), !on && !there:
			return b, nil
		case there:
			if b, err = dropClaudeEnv(b, doctor.AccountDialogEnv); err != nil || !on {
				return b, err
			}
		}
		return addClaudeEnv(b, doctor.AccountDialogEnv, "1")
	})
}

// undoKeepSessions takes the setting out if baton added it. With again the daemon asks about it once more.
func (a *App) undoKeepSessions(again bool) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil || !st.SessionsKept {
		return err
	}
	if _, err := editClaudeSettings(func(b []byte) ([]byte, error) {
		if claudeEnv(b)[doctor.AccountDialogEnv] != "1" {
			return b, nil
		}
		return dropClaudeEnv(b, doctor.AccountDialogEnv)
	}); err != nil {
		return err
	}
	st.SessionsKept, st.SessionsAsked = false, !again
	return a.Store.SaveState(st)
}

// editClaudeSettings passes ~/.claude/settings.json through edit and reports whether that changed it. Without a
// ~/.claude folder there is no Claude Code to set up.
func editClaudeSettings(edit func([]byte) ([]byte, error)) (wrote bool, err error) {
	path, perm := filepath.Join(paths.ClaudeHome(), "settings.json"), fs.FileMode(0o600)
	if _, err := os.Stat(paths.ClaudeHome()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, errClaudeSettings
	}
	in := old
	if len(bytes.TrimSpace(old)) == 0 {
		in = []byte("{\n}\n")
	}
	if !json.Valid(in) { // edit would find nothing in it, whatever is there
		return false, errClaudeSettings
	}
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	out, err := edit(in)
	if err != nil || bytes.Equal(in, out) {
		return false, err
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, old) {
		return false, errors.New("~/.claude/settings.json changed while baton was editing it. Try again.")
	}
	return true, fsx.WriteFileAtomic(path, out, perm)
}

// claudeEnv is the env block of Claude Code's settings b.
func claudeEnv(b []byte) map[string]any {
	var s struct {
		Env map[string]any `json:"env"`
	}
	_ = json.Unmarshal(b, &s) // unreadable: Claude Code can't go by it either
	return s.Env
}

// addClaudeEnv puts key first in b's env block, and dropClaudeEnv takes it out. They change only that spot, so the
// user's order and layout stay, and check that nothing else in the settings changed.
func addClaudeEnv(b []byte, key, value string) ([]byte, error) {
	k, _ := json.Marshal(key)
	v, _ := json.Marshal(value)
	entry, at := string(k)+": "+string(v), -1
	if _, val, ok := member(b, 0, "env"); ok {
		at = val
	} else if at = bytes.IndexByte(b, '{'); at >= 0 {
		entry = `"env": {` + entry + `}`
	}
	if at < 0 || at >= len(b) || b[at] != '{' {
		return nil, errClaudeSettings
	}
	rest := b[at+1:]
	space := rest[:len(rest)-len(bytes.TrimLeft(rest, " \t\r\n"))]
	switch {
	case !bytes.HasPrefix(rest[len(space):], []byte("}")):
		entry = string(space) + entry + ","
	case len(space) > 0: // an empty object over two lines
		entry = string(space) + "  " + entry
	}
	return checked(b, slices.Concat(b[:at+1], []byte(entry), rest), func(env map[string]any) { env[key] = value })
}

func dropClaudeEnv(b []byte, key string) ([]byte, error) {
	_, env, ok := member(b, 0, "env")
	if !ok {
		return nil, errClaudeSettings
	}
	start, val, ok := member(b, env, key)
	if !ok {
		return nil, errClaudeSettings
	}
	dec := json.NewDecoder(bytes.NewReader(b[val:]))
	var skip json.RawMessage
	if dec.Decode(&skip) != nil {
		return nil, errClaudeSettings
	}
	end := val + int(dec.InputOffset())
	start = len(bytes.TrimRight(b[:start], " \t\r\n"))
	if after := bytes.TrimLeft(b[end:], " \t\r\n"); bytes.HasPrefix(after, []byte(",")) {
		end = len(b) - len(after) + 1
	} else if b[start-1] == ',' { // the last of several
		start--
	}
	return checked(b, slices.Concat(b[:start], b[end:]), func(env map[string]any) { delete(env, key) })
}

// member finds name in the object that starts at or after b[from]: where its key and its value start.
func member(b []byte, from int, name string) (key, value int, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(b[from:]))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return 0, 0, false
	}
	for dec.More() {
		before := from + int(dec.InputOffset())
		t, err := dec.Token()
		if err != nil {
			return 0, 0, false
		}
		after := from + int(dec.InputOffset())
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return 0, 0, false
		}
		if t == name {
			return before + bytes.IndexByte(b[before:], '"'), after + bytes.Index(b[after:], v), true
		}
	}
	return 0, 0, false
}

// checked returns b once it says what a says after change to its env block, and nothing else.
func checked(a, b []byte, change func(env map[string]any)) ([]byte, error) {
	var want, got map[string]any
	if json.Unmarshal(a, &want) != nil || json.Unmarshal(b, &got) != nil {
		return nil, errClaudeSettings
	}
	env, _ := want["env"].(map[string]any)
	env = maps.Clone(env)
	if env == nil {
		env = map[string]any{}
	}
	change(env)
	want["env"] = env
	if !reflect.DeepEqual(want, got) {
		return nil, errClaudeSettings
	}
	return b, nil
}
