// Package fsx holds the atomic filesystem helpers every baton write goes through.
package fsx

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// WriteFileAtomic writes data to a temp file in the same dir, then renames over path. If path is a symlink (a
// dotfiles manager's ~/.claude.json, say), the file it points to is replaced and the link stays.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(perm)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// ReplaceDir builds dst.tmp via build, then swaps it in for dst. On any error dst is left as it was.
// A dst.old left without dst by an earlier interrupted call is moved back first. An old copy that can't be deleted
// (its folders belong to another user, say) is left behind: dst is already replaced by then.
func ReplaceDir(dst string, build func(tmp string) error) error {
	tmp, old := dst+".tmp", dst+".old"
	if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(old, dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	if err := build(tmp); err != nil {
		os.RemoveAll(tmp)
		return err
	}
	if os.RemoveAll(old) != nil { // left by an earlier call that couldn't delete it either: move it out of the way
		if err := os.Rename(old, old+"-"+strconv.FormatInt(time.Now().UnixNano(), 10)); err != nil {
			os.RemoveAll(tmp)
			return err
		}
	}
	hadOld := true
	if err := os.Rename(dst, old); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			os.RemoveAll(tmp)
			return err
		}
		hadOld = false
	}
	if err := os.Rename(tmp, dst); err != nil {
		if hadOld {
			os.Rename(old, dst)
		}
		os.RemoveAll(tmp)
		return err
	}
	os.RemoveAll(old)
	return nil
}

// CopyTree copies files and dirs from src to dst, keeping modes. Symlinks are recreated; sockets and other special files are skipped.
func CopyTree(src, dst string) error { return copyTree(src, dst, false) }

// CopyLive is CopyTree for files an app may be using: one that is deleted during the copy is skipped.
func CopyLive(src, dst string) error { return copyTree(src, dst, true) }

func copyTree(src, dst string, live bool) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) (rerr error) {
		defer func() {
			// about p itself, not the target; p may exist again already (a journal file)
			if pe := (*fs.PathError)(nil); live && errors.Is(rerr, fs.ErrNotExist) && errors.As(rerr, &pe) && pe.Path == p {
				rerr = nil
			}
		}()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		fi, err := d.Info()
		if err != nil {
			return err
		}
		switch m := fi.Mode(); {
		case m.IsDir():
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			return os.Chmod(target, m.Perm())
		case m&os.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, target)
		case m.IsRegular():
			return copyFile(p, target, m.Perm())
		}
		return nil
	})
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(dst, perm)
	}
	return err
}

// RemoveAny removes a file or directory tree; a missing path is not an error.
func RemoveAny(path string) error { return os.RemoveAll(path) }
