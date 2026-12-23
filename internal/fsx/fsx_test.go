package fsx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileAtomicNoPartial(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "f")
	os.WriteFile(p, []byte("old"), 0o600)
	if err := WriteFileAtomic(p, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("got %q", b)
	}
	os.Chmod(d, 0o500)
	defer os.Chmod(d, 0o700)
	if err := WriteFileAtomic(p, []byte("newer"), 0o600); err == nil {
		t.Fatal("expected error on read-only dir")
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("original damaged: %q", b)
	}
}

func TestReplaceDirBuildErrorKeepsOld(t *testing.T) {
	d := t.TempDir()
	dst := filepath.Join(d, "x")
	os.Mkdir(dst, 0o700)
	os.WriteFile(filepath.Join(dst, "a"), []byte("1"), 0o600)
	err := ReplaceDir(dst, func(tmp string) error {
		os.WriteFile(filepath.Join(tmp, "b"), nil, 0o600)
		return os.ErrInvalid
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a")); string(b) != "1" {
		t.Fatal("old dir changed")
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatal(".tmp left behind")
	}
	// success path replaces content and cleans up
	if err := ReplaceDir(dst, func(tmp string) error {
		return os.WriteFile(filepath.Join(tmp, "b"), []byte("2"), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a")); !os.IsNotExist(err) {
		t.Fatal("old content survived")
	}
	for _, s := range []string{".tmp", ".old"} {
		if _, err := os.Stat(dst + s); !os.IsNotExist(err) {
			t.Fatal(s + " left behind")
		}
	}
}

// A crash between moving dst aside and moving tmp in leaves only dst.old: the next call puts it back.
func TestReplaceDirRestoresLeftoverOld(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "x")
	os.Mkdir(dst+".old", 0o700)
	os.WriteFile(filepath.Join(dst+".old", "a"), []byte("1"), 0o600)
	if err := ReplaceDir(dst, func(string) error { return os.ErrInvalid }); err == nil {
		t.Fatal("expected error")
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a")); string(b) != "1" {
		t.Fatal("dst.old not moved back")
	}
}

// An old copy that can't be deleted must not turn a finished replacement into a failure, now or the next time.
func TestReplaceDirKeepsUndeletableOld(t *testing.T) {
	d := t.TempDir()
	dst := filepath.Join(d, "x")
	os.MkdirAll(filepath.Join(dst, "ro"), 0o700)
	os.WriteFile(filepath.Join(dst, "ro", "a"), []byte("0"), 0o600)
	os.Chmod(filepath.Join(dst, "ro"), 0o500)
	t.Cleanup(func() {
		ro, _ := filepath.Glob(filepath.Join(d, "*", "ro"))
		for _, p := range ro {
			os.Chmod(p, 0o700)
		}
	})
	for _, want := range []string{"1", "2"} {
		if err := ReplaceDir(dst, func(tmp string) error {
			return os.WriteFile(filepath.Join(tmp, "a"), []byte(want), 0o600)
		}); err != nil {
			t.Fatalf("replacement %s: %v", want, err)
		}
		if b, _ := os.ReadFile(filepath.Join(dst, "a")); string(b) != want {
			t.Fatalf("content = %q, want %q", b, want)
		}
	}
	if _, err := os.Lstat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Fatal(".tmp left behind")
	}
}

func TestCopyTreeRoundTrip(t *testing.T) {
	d := t.TempDir()
	src, dst := filepath.Join(d, "src"), filepath.Join(d, "dst")
	os.MkdirAll(filepath.Join(src, "a", "b"), 0o700)
	os.WriteFile(filepath.Join(src, "a", "b", "s"), []byte("secret"), 0o600)
	os.WriteFile(filepath.Join(src, "r"), []byte("pub"), 0o644)
	if err := CopyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	for p, m := range map[string]os.FileMode{"a/b/s": 0o600, "r": 0o644} {
		fi, err := os.Stat(filepath.Join(dst, p))
		if err != nil || fi.Mode().Perm() != m {
			t.Fatalf("%s: %v %v", p, err, fi)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a", "b", "s")); string(b) != "secret" {
		t.Fatal("content")
	}
}

func TestRemoveAny(t *testing.T) {
	d := t.TempDir()
	if err := RemoveAny(filepath.Join(d, "missing")); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(d, "x", "y"), 0o700)
	if err := RemoveAny(filepath.Join(d, "x")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "x")); !os.IsNotExist(err) {
		t.Fatal("not removed")
	}
}

func TestWriteFileAtomicKeepsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "dotfiles", "claude.json")
	os.MkdirAll(filepath.Dir(target), 0o700)
	os.WriteFile(target, []byte("old"), 0o600)
	link := filepath.Join(dir, ".claude.json")
	os.Symlink(target, link)
	if err := WriteFileAtomic(link, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink was replaced by a file")
	}
	if b, _ := os.ReadFile(target); string(b) != "new" {
		t.Fatalf("target = %q", b)
	}
}

// CopyLive skips what is missing by the time it gets there; CopyTree reports it.
func TestCopyLiveSkipsMissing(t *testing.T) {
	d := t.TempDir()
	src := filepath.Join(d, "gone")
	if err := CopyTree(src, filepath.Join(d, "x")); err == nil {
		t.Fatal("CopyTree ignored a missing source")
	}
	if err := CopyLive(src, filepath.Join(d, "x")); err != nil {
		t.Fatal(err)
	}
	// a missing destination is still an error
	os.WriteFile(src, []byte("1"), 0o600)
	if err := CopyLive(src, filepath.Join(d, "no", "dir")); err == nil {
		t.Fatal("CopyLive ignored a missing destination")
	}
}
