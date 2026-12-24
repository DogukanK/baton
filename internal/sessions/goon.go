package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

// StoppedChat is a chat in Desktop's Code tab whose last turn a usage limit stopped.
type StoppedChat struct {
	ID    string // Desktop's own: local_<uuid>
	Limit Limit
}

// Stopped finds the chats in k's Code tab that a usage limit stopped after since and that nobody went on with. It leaves
// out archived ones, and those of scheduled tasks, which Desktop never goes on with.
func Stopped(desktopDir, claudeHome string, k state.AccountKey, since time.Time) ([]StoppedChat, error) {
	records, err := readRecords(filepath.Join(desktopDir, "claude-code-sessions", k.AccountUUID, k.OrgUUID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	transcripts := map[string][]string{} // by Claude Code's session id
	projects := filepath.Join(claudeHome, "projects")
	dirs, err := os.ReadDir(projects)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, d := range dirs {
		ents, _ := os.ReadDir(filepath.Join(projects, d.Name())) // not a folder, or unreadable: no chats
		for _, e := range ents {
			if id, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok {
				transcripts[id] = append(transcripts[id], filepath.Join(projects, d.Name(), e.Name()))
			}
		}
	}

	var out []StoppedChat
	for _, name := range slices.Sorted(maps.Keys(records)) {
		var r struct {
			Session  string `json:"cliSessionId"`
			Archived bool   `json:"isArchived"`
			Task     string `json:"scheduledTaskId"`
		}
		if json.Unmarshal(records[name].data, &r) != nil || r.Archived || r.Task != "" {
			continue
		}
		var path string
		changed := since // a chat that moved to another folder has a transcript in each: the newest one counts
		for _, p := range transcripts[r.Session] {
			if fi, err := os.Stat(p); err == nil && fi.ModTime().After(changed) {
				path, changed = p, fi.ModTime()
			}
		}
		if path == "" {
			continue
		}
		if l, ok := StoppedAtLimit(path); ok && l.At.After(since) {
			out = append(out, StoppedChat{strings.TrimSuffix(name, ".json"), l})
		}
	}
	return out, nil
}

// Desktop goes on by itself with a chat that the 5-hour limit stopped, once the limit resets. It keeps the chats that wait
// for that per account, so after a change of account nothing would ever wake them. Newer builds have them in listFile;
// older ones, and accounts Anthropic hasn't moved over yet, among their page's settings in prefsFile.
const (
	listFile   = "ccd-limit-auto-resume.json"
	prefsFile  = "claude_desktop_config.json"
	prefsChats = "autoResumeRateLimit."      // + account: its chats
	prefsOn    = "autoResumeRateLimitOptIn." // + account: false once the user switched it off
	// ListSpan is how long after its reset Desktop still goes on with a chat on its list. Then it drops the chat.
	ListSpan = 6 * time.Hour
)

// waiting is a chat's entry in either list.
type waiting struct {
	ResetsAt float64 `json:"resetsAt"`
	Attempt  *int    `json:"attempt"` // how often Desktop went on with it for this reset
	OptedIn  *bool   `json:"optedIn"`
	Armed    bool    `json:"armed"`        // not in prefsFile
	Capped   bool    `json:"personCapped"` // it went on three times without the user
}

// parseWaiting reads an entry. ok is false for one that Desktop can't read.
func parseWaiting(raw json.RawMessage) (w waiting, ok bool) {
	err := json.Unmarshal(raw, &w)
	return w, err == nil && w.OptedIn != nil && w.Attempt != nil
}

// kept reports whether Desktop keeps an entry with this reset at now. It drops those far from now either way.
func kept(reset float64, now time.Time) bool {
	return math.Abs(reset-float64(now.Unix())) < ListSpan.Seconds()
}

// GoOn makes the chats that a usage limit stopped go on by themselves under account to, which Desktop changes to: those
// that wait for their reset on another account, and also. at is when; the zero time leaves each its own reset and also
// out. A chat stays as it is when the user unticked it after that stop, has it open in a terminal (live), or has typed
// the next message already (Desktop keeps that with the account it was typed on). So does one on an account where the
// user switched all this off. Desktop looks at each chat once more before it sends anything. ids are those that go on.
// Call only while Desktop is quit.
func GoOn(desktopDir string, from, to state.AccountKey, also []StoppedChat, live []LiveSession, at, now time.Time) (ids []string, err error) {
	list, _, err := readObject(filepath.Join(desktopDir, listFile))
	if err != nil { // without knowing what the user unticked, nothing may start
		return nil, err
	}
	prefs, hasPrefs, err := readObject(filepath.Join(desktopDir, prefsFile))
	if err != nil {
		return nil, err
	}
	choices, windows, preferences := list.child("choices"), list.child("windows"), prefs.child("preferences")
	page := preferences.child("epitaxyPrefs")
	var migrated []string // the accounts whose list Desktop moved to listFile: it never looks at the page's again
	_ = json.Unmarshal(list.vals["migrated"], &migrated)
	off := func(account string) bool {
		return string(choices.vals[account]) == "false" || string(page.vals[prefsOn+account]) == "false"
	}
	if off(to.AccountUUID) {
		return nil, nil
	}

	going := map[string]waiting{}
	refused := map[string]float64{} // unticked, or Desktop gave up on it: the last reset that was about
	listed := map[string]float64{}  // the last reset in listFile
	mine := to.AccountUUID + "/" + to.OrgUUID
	look := func(id string, w waiting, moves bool) {
		switch {
		case !*w.OptedIn || w.Capped:
			refused[id] = max(refused[id], w.ResetsAt)
		case moves && kept(w.ResetsAt, now):
			going[id] = w
		}
	}
	for _, k := range windows.keys {
		chats := windows.child(k)
		account, _, _ := strings.Cut(k, "/")
		for _, id := range chats.keys {
			if w, ok := parseWaiting(chats.vals[id]); ok {
				listed[id] = max(listed[id], w.ResetsAt)
				look(id, w, w.Armed && k != mine && !off(account))
			}
		}
	}
	for _, k := range page.keys {
		account, ok := strings.CutPrefix(k, prefsChats)
		if !ok || slices.Contains(migrated, account) {
			continue
		}
		chats := page.child(k)
		for _, id := range chats.keys {
			// Desktop keeps only one of the lists up to date: the later stop is the true one, and an untick counts in either
			if w, ok := parseWaiting(chats.vals[id]); ok && (w.ResetsAt > listed[id] || !*w.OptedIn) {
				look(id, w, account != to.AccountUUID && !off(account))
			}
		}
	}
	maps.DeleteFunc(going, func(id string, w waiting) bool { return refused[id] >= w.ResetsAt })
	if !at.IsZero() && !off(from.AccountUUID) {
		for _, c := range also {
			_, ok := going[c.ID]
			if ok || refused[c.ID] >= float64(c.Limit.At.Unix()) || !c.Limit.Resets.IsZero() && now.Sub(c.Limit.Resets) >= ListSpan {
				continue // with room again for that long, Desktop would have let it go too
			}
			going[c.ID] = waiting{Attempt: new(int)}
		}
	}
	chats := os.DirFS(filepath.Join(desktopDir, "claude-code-sessions"))
	maps.DeleteFunc(going, func(id string, _ waiting) bool {
		var r struct {
			Session string `json:"cliSessionId"`
		}
		b, err := fs.ReadFile(chats, mine+"/"+id+".json")
		_ = json.Unmarshal(b, &r) // Desktop passes over a record it can't read
		typed, _ := fs.Glob(chats, "*/*/waiting-input/"+id+".json")
		return err != nil || inTerminal(live, r.Session) || slices.ContainsFunc(typed, func(p string) bool { return !strings.HasPrefix(p, mine+"/") })
	})
	if len(going) == 0 {
		return nil, nil
	}

	moveTo(&windows, "", mine, `{"resetsAt":%d,"attempt":%d,"optedIn":true,"armed":true}`, going, at, now)
	list.set("windows", windows.raw())
	err = list.write(filepath.Join(desktopDir, listFile), "\t")
	if hasPrefs {
		moveTo(&page, prefsChats, prefsChats+to.AccountUUID, `{"resetsAt":%d,"attempt":%d,"optedIn":true}`, going, at, now)
		preferences.set("epitaxyPrefs", page.raw())
		prefs.set("preferences", preferences.raw())
		err = errors.Join(err, prefs.write(filepath.Join(desktopDir, prefsFile), "  "))
	}
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(going)), nil
}

// moveTo enters the chats in going under mine, as entry with their reset (at, if set) and attempt, and takes them out of
// the other lists: the ones whose name starts with prefix. What Desktop would drop from mine goes too.
func moveTo(lists *object, prefix, mine, entry string, going map[string]waiting, at, now time.Time) {
	for _, k := range slices.Clone(lists.keys) {
		if !strings.HasPrefix(k, prefix) || k == mine {
			continue
		}
		c := lists.child(k)
		had := len(c.keys)
		for id := range going {
			c.del(id)
		}
		if len(c.keys) != had {
			lists.set(k, c.raw())
		}
	}
	c := lists.child(mine)
	for _, id := range slices.Clone(c.keys) {
		if w, ok := parseWaiting(c.vals[id]); !ok || !kept(w.ResetsAt, now) {
			c.del(id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(going)) {
		reset := int64(going[id].ResetsAt)
		if !at.IsZero() {
			reset = at.Unix()
		}
		c.set(id, fmt.Appendf(nil, entry, reset, *going[id].Attempt))
	}
	lists.set(mine, c.raw())
}
