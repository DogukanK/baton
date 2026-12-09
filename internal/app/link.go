package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// cliDirs are where the baton command is linked, first writable one wins: /usr/local/bin and /opt/homebrew/bin
// are on the default PATH; ~/.local/bin is the fallback that needs no admin rights.
func (a *App) cliDirs() []string {
	if a.binDirs != nil {
		return a.binDirs
	}
	return []string{"/usr/local/bin", "/opt/homebrew/bin", filepath.Join(a.home(), ".local", "bin")}
}

// LinkCLI puts a "baton" symlink to exe, the binary inside baton.app, in the first writable folder of cliDirs, so
// Terminal finds the command. A "baton" that is not a link to a baton.app is left alone. It returns the link.
func (a *App) LinkCLI(exe string) (string, error) {
	if !strings.Contains(exe, ".app/Contents/MacOS/") {
		return "", nil // a build from source links itself (make install) or runs from bin/
	}
	dirs := a.cliDirs()
	for i, dir := range dirs {
		if i == len(dirs)-1 {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "", err
			}
		}
		if syscall.Access(dir, 2) != nil { // W_OK
			continue
		}
		link := filepath.Join(dir, "baton")
		if old, err := os.Readlink(link); err == nil {
			if old == exe {
				return link, nil
			}
			if !strings.Contains(old, ".app/Contents/MacOS/") {
				return "", errors.New(link + " already points elsewhere, so baton left it alone")
			}
			os.Remove(link) // an older baton.app
		} else if _, err := os.Lstat(link); err == nil {
			return "", errors.New(link + " already exists, so baton left it alone")
		}
		return link, os.Symlink(exe, link)
	}
	return "", errors.New("no folder for the baton command is writable")
}

// UnlinkCLI removes the links LinkCLI made to exe, and nothing else.
func (a *App) UnlinkCLI(exe string) {
	for _, dir := range a.cliDirs() {
		link := filepath.Join(dir, "baton")
		if old, err := os.Readlink(link); err == nil && old == exe {
			if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
				a.logf("couldn't remove %s: %v", link, err)
			}
		}
	}
}
