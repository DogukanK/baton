package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
)

// Claude Code stops an open session after a switch to ask whether it may go on with the other account. With "Keep open
// sessions going" on, the default, baton turns that question off in ~/.claude/settings.json. The daemon adds the
// setting once and never touches one that is there: a value the user wrote, or a line they took out, stays that way.

var errClaudeSettings = errors.New("baton can't read ~/.claude/settings.json, so it left the file alone")

// keepSessions adds the setting when it is due. Nothing is due before a second account is saved.
func (a *App) keepSessions() error {
	set, err := a.Store.Settings()
	if err != nil || !set.KeepSessions {
		return err
	}
	if st, err := a.Store.State(); err != nil || st.SessionsKept {
		return err
	}
	accts, err := a.Store.Accounts()
	if err != nil || len(accts) < 2 {
		return err
	}
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	// read again: the setting may have been turned off meanwhile
	if set, err = a.Store.Settings(); err != nil || !set.KeepSessions {
		return err
	}
	st, err := a.Store.State()
	if err != nil || st.SessionsKept {
		return err
	}
	wrote, err := editClaudeSettings(func(b []byte) ([]byte, error) {
		if _, there := claudeEnv(b)[doctor.AccountDialogEnv]; there {
			return b, nil
		}
		return addClaudeEnv(b, doctor.AccountDialogEnv, "1")
	})
	if err != nil || !wrote {
		return err
	}
	st.SessionsKept = true
	if err := a.Store.SaveState(st); err != nil {
		return err
	}
	a.logf("turned off Claude Code's account question in ~/.claude/settings.json")
	a.notify("Open Claude Code sessions now go on after a switch, so the account you switch to sees their conversation. To change that: Settings > Keep open sessions going.")
	return nil
}

// SetKeepSessions turns "Keep open sessions going" on or off, and Claude Code's question with it. Asked for by the
// user, so it also replaces a value that is there.
func (a *App) SetKeepSessions(on bool) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	set, err := a.Store.Settings()
	if err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	if _, err := editClaudeSettings(func(b []byte) ([]byte, error) {
		switch v, there := claudeEnv(b)[doctor.AccountDialogEnv]; {
		case on && v == "1", !on && !there:
			return b, nil
		case there:
			if b, err = dropClaudeEnv(b, doctor.AccountDialogEnv); err != nil || !on {
				return b, err
			}
		}
		return addClaudeEnv(b, doctor.AccountDialogEnv, "1")
	}); err != nil {
		return err
	}
	st.SessionsKept, set.KeepSessions = on, on
	return errors.Join(a.Store.SaveState(st), a.Store.SaveSettings(set))
}

// undoKeepSessions takes out the setting if baton added it, for uninstall.
func (a *App) undoKeepSessions() error {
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
	st.SessionsKept = false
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
	_ = json.Unmarshal(b, &s) // unreadable: the edit that follows fails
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
