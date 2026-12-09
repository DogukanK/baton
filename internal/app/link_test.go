package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinkCLI(t *testing.T) {
	e := newEnv(t)
	root := t.TempDir()
	locked, open, fallback := filepath.Join(root, "locked"), filepath.Join(root, "open"), filepath.Join(root, "home-bin")
	os.MkdirAll(locked, 0o555)
	os.MkdirAll(open, 0o755)
	e.a.binDirs = []string{locked, open, fallback}
	exe := "/Applications/baton.app/Contents/MacOS/baton"

	if link, err := e.a.LinkCLI(filepath.Join(root, "bin", "baton")); link != "" || err != nil {
		t.Fatalf("a build outside baton.app was linked: %q %v", link, err)
	}
	link, err := e.a.LinkCLI(exe)
	if err != nil || link != filepath.Join(open, "baton") {
		t.Fatalf("LinkCLI = %q %v, want the first writable folder", link, err)
	}
	if got, _ := os.Readlink(link); got != exe {
		t.Fatalf("link points at %q", got)
	}
	if again, err := e.a.LinkCLI(exe); again != link || err != nil {
		t.Fatalf("second LinkCLI = %q %v", again, err)
	}

	os.Remove(link)
	os.Symlink("/Old/baton.app/Contents/MacOS/baton", link) // an older install moves to the new one
	if _, err := e.a.LinkCLI(exe); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(link); got != exe {
		t.Fatalf("old baton.app link not replaced: %q", got)
	}

	os.Remove(link)
	os.Symlink("/usr/bin/true", link) // someone else's baton
	if _, err := e.a.LinkCLI(exe); err == nil {
		t.Fatal("replaced a link to something that isn't baton.app")
	}
	e.a.UnlinkCLI(exe)
	if got, _ := os.Readlink(link); got != "/usr/bin/true" {
		t.Fatalf("UnlinkCLI removed a link it didn't make: %q", got)
	}
	os.Remove(link)
	e.a.LinkCLI(exe)
	e.a.UnlinkCLI(exe)
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatal("UnlinkCLI left baton's link")
	}
}
