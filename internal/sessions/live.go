// Package sessions reports live Claude sessions and shares Desktop's Code tab index across accounts.
package sessions

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type LiveSession struct {
	PID                int
	Entrypoint, Status string
	ID                 string // Claude Code's session id
}

const desktopEntrypoint = "claude-desktop"

// PidAlive reports whether a process with pid exists (EPERM still means it exists).
func PidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Live lists sessions from <claudeHome>/sessions/*.json, dropping dead pids and unreadable files.
func Live(claudeHome string, alive func(pid int) bool) ([]LiveSession, error) {
	dir := filepath.Join(claudeHome, "sessions")
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []LiveSession
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var v struct {
			PID        int    `json:"pid"`
			Entrypoint string `json:"entrypoint"`
			Status     string `json:"status"`
			ID         string `json:"sessionId"`
		}
		if json.Unmarshal(b, &v) != nil || v.PID <= 0 || !alive(v.PID) {
			continue
		}
		out = append(out, LiveSession{v.PID, v.Entrypoint, v.Status, v.ID})
	}
	return out, nil
}

// DesktopBusy is true when a Desktop session is busy or waiting on the user.
func DesktopBusy(s []LiveSession) bool {
	for _, x := range s {
		if x.Entrypoint == desktopEntrypoint && (x.Status == "busy" || x.Status == "waiting") {
			return true
		}
	}
	return false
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
