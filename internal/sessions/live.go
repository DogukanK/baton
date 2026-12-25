// Package sessions reports live Claude sessions and shares Desktop's Code tab index across accounts.
package sessions

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type LiveSession struct {
	PID                int
	Entrypoint, Status string
	ID                 string    // Claude Code's session id
	Since              time.Time // when Status last changed
}

const desktopEntrypoint = "claude-desktop"

// PidAlive reports whether a process with pid exists (EPERM still means it exists).
func PidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Live lists sessions from <claudeHome>/sessions/<pid>.json, dropping dead pids. One whose record can't be read, as while
// Claude Code writes it, has only its PID. Without that folder, which Claude Code makes for its first record, the list is nil.
func Live(claudeHome string, alive func(pid int) bool) ([]LiveSession, error) {
	dir := filepath.Join(claudeHome, "sessions")
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []LiveSession{}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if e.IsDir() || !ok {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(dir, e.Name())) // unreadable: as if empty
		var v struct {
			PID        int    `json:"pid"`
			Entrypoint string `json:"entrypoint"`
			Status     string `json:"status"`
			ID         string `json:"sessionId"`
			Since      int64  `json:"statusUpdatedAt"` // ms
		}
		if json.Unmarshal(b, &v) != nil {
			v.PID, _ = strconv.Atoi(name)
			v.Entrypoint, v.Status, v.ID, v.Since = "", "", "", 0
		}
		if v.PID <= 0 || !alive(v.PID) {
			continue
		}
		x := LiveSession{PID: v.PID, Entrypoint: v.Entrypoint, Status: v.Status, ID: v.ID}
		if v.Since > 0 {
			x.Since = time.UnixMilli(v.Since)
		}
		out = append(out, x)
	}
	return out, nil
}

// IsOpen reports whether the session with this id is among s, which Live returned. known is false when that can't be told.
func IsOpen(s []LiveSession, id string) (open, known bool) {
	if open = slices.ContainsFunc(s, func(x LiveSession) bool { return x.ID == id }); open {
		return true, true
	}
	return false, s != nil && !slices.ContainsFunc(s, func(x LiveSession) bool { return x.ID == "" })
}

// CodeTab is what the sessions in Desktop's Code tab are at, taken together.
type CodeTab struct {
	Busy    bool      // Claude is at work in one, or one has a status baton doesn't know
	Waiting bool      // one waits for the user's answer
	Asked   time.Time // since when, by the newest of these questions; zero when that isn't known
	Running bool      // one is done, but a command it started still runs
	Changed time.Time // the last time any of them changed its status
	Unknown string    // the status baton doesn't know, "none" for one without
}

// CodeTabOf sums up the sessions among s that run in Desktop's Code tab.
func CodeTabOf(s []LiveSession) (t CodeTab) {
	for _, x := range s {
		if x.Entrypoint != desktopEntrypoint {
			continue
		}
		if x.Since.After(t.Changed) {
			t.Changed = x.Since
		}
		switch x.Status {
		case "idle":
		case "shell":
			t.Running = true
		case "waiting":
			t.Waiting = true
			if x.Since.After(t.Asked) {
				t.Asked = x.Since
			}
		case "busy":
			t.Busy = true
		default: // Claude Code changed something: better to wait than to cut work off
			t.Busy, t.Unknown = true, cmp.Or(x.Status, "none")
		}
	}
	return t
}

// inTerminal reports whether the session with this id is open outside Desktop.
func inTerminal(s []LiveSession, id string) bool {
	return id != "" && slices.ContainsFunc(s, func(x LiveSession) bool { return x.ID == id && x.Entrypoint != desktopEntrypoint })
}

// InDesktop reports whether the session with this id runs in Claude Desktop's Code tab. The live sessions decide; when
// none has the id, or both apps have it open, env (CLAUDE_CODE_ENTRYPOINT where a hook of the session runs) does.
// Neither is documented, so a session it can't place counts as a terminal one.
func InDesktop(s []LiveSession, id, env string) bool {
	in, out := false, false
	for _, x := range s {
		if id != "" && x.ID == id && x.Entrypoint != "" {
			in, out = in || x.Entrypoint == desktopEntrypoint, out || x.Entrypoint != desktopEntrypoint
		}
	}
	if in != out {
		return in
	}
	return env == desktopEntrypoint
}
