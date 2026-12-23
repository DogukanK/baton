// Package desktop saves and restores Claude Desktop's login per account, reads its cookies, and controls the app.
package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
)

var (
	// ErrForeignLogin: Desktop is logged into a different (or unknown) account than the one asked to save.
	ErrForeignLogin = errors.New("Desktop is logged into a different account")
	// ErrNotLoggedIn: config.json carries no oauth token cache, so there is no login worth saving.
	ErrNotLoggedIn = errors.New("Desktop is not logged in")
	// ErrInUse: Desktop kept writing its login files while they were copied, so the older snapshot was kept.
	ErrInUse = errors.New("Desktop is using its login files")
)

var (
	loginPaths = []string{"Cookies", "Cookies-journal", "Local Storage", "Session Storage", "IndexedDB", "WebStorage"}
	loginKeys  = []string{"lastKnownAccountUuid", "bootSideSessions", "bootSidebarPlaceholder"}
)

// tokenCacheKey starts every key Desktop keeps tokens under: oauth:tokenCache, oauth:tokenCacheV2 and any later one.
const tokenCacheKey = "oauth:tokenCache"

// isLoginKey reports whether config.json's key k belongs to the login rather than to the user's settings.
func isLoginKey(k string) bool {
	return slices.Contains(loginKeys, k) || strings.HasPrefix(k, tokenCacheKey)
}

// LoginPaths lists the files and dirs that make up Desktop's login.
func LoginPaths() []string { return slices.Clone(loginPaths) }

const (
	keysFile = "config-keys.json"
	uuidFile = "account-uuid"
)

// readConfig returns Desktop's config.json with values kept raw; a missing file is an empty config.
func readConfig() (map[string]json.RawMessage, error) { return readConfigIn(paths.DesktopDir()) }

func readConfigIn(dir string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return nil, err
	}
	cfg := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("Desktop config.json: %w", err)
	}
	if cfg == nil { // a literal null
		cfg = map[string]json.RawMessage{}
	}
	return cfg, nil
}

func accountUUID(cfg map[string]json.RawMessage) string {
	var s string
	json.Unmarshal(cfg["lastKnownAccountUuid"], &s) // absent or non-string means unknown
	return s
}

// CurrentAccountUUID is the account Desktop last logged into; "" when logged out or unknown.
func CurrentAccountUUID() (string, error) {
	cfg, err := readConfig()
	if err != nil {
		return "", err
	}
	return accountUUID(cfg), nil
}

// LoginState reads dir's config.json: the account Desktop last logged into and whether a login (token cache) is present.
func LoginState(dir string) (uuid string, signedIn bool, err error) {
	cfg, err := readConfigIn(dir)
	if err != nil {
		return "", false, err
	}
	return accountUUID(cfg), loggedIn(cfg), nil
}

func loggedIn(cfg map[string]json.RawMessage) bool {
	for k, v := range cfg {
		if strings.HasPrefix(k, tokenCacheKey) && string(bytes.TrimSpace(v)) != "null" {
			return true
		}
	}
	return false
}

// snapshotDir rejects anything that is not a single plain path element, since the result is removed and replaced.
func snapshotDir(uuid string) (string, error) {
	if uuid == "" || uuid == "." || uuid == ".." || strings.ContainsAny(uuid, `/\`) {
		return "", fmt.Errorf("invalid account uuid %q", uuid)
	}
	return filepath.Join(paths.Home(), "desktop", uuid), nil
}

// SnapshotDir is the saved login dir for an account, validated as a plain path element.
func SnapshotDir(uuid string) (string, error) { return snapshotDir(uuid) }

// HasSnapshot reports whether a saved login exists and is tagged with this account.
func HasSnapshot(uuid string) bool {
	dir, err := snapshotDir(uuid)
	if err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, uuidFile))
	return err == nil && string(b) == uuid
}

// Save copies Desktop's live login into ~/.baton/desktop/<uuid>/, replacing any older snapshot only on success.
// Desktop should be quit first so the copied databases are consistent; the caller enforces that. SaveLive is for a
// Desktop that may be running.
func Save(uuid string) error { return save(uuid, fsx.CopyTree, func() error { return nil }) }

// SaveLive is Save while Desktop may be running. A copy during which Desktop changed its files may not be
// consistent: it is retried, and if Desktop never holds still it is kept only when there is no older snapshot to
// lose. Otherwise the older one stays and the error is ErrInUse.
func SaveLive(uuid string) error { return saveLive(uuid, fsx.CopyLive) }

func saveLive(uuid string, copyTree func(src, dst string) error) error {
	const tries = 3
	for try := 1; ; try++ {
		before := loginStamp()
		err := save(uuid, copyTree, func() error {
			if maps.Equal(before, loginStamp()) {
				return nil
			}
			if cur, err := CurrentAccountUUID(); try < tries || HasSnapshot(uuid) || err != nil || cur != uuid {
				return ErrInUse
			}
			return nil
		})
		if try == tries || !errors.Is(err, ErrInUse) {
			return err
		}
	}
}

type fileStamp struct {
	size int64
	mod  time.Time
}

// loginStamp maps each of Desktop's login files, and config.json, to its size and change time.
func loginStamp() map[string]fileStamp {
	m := map[string]fileStamp{}
	for _, p := range append([]string{"config.json"}, loginPaths...) {
		filepath.WalkDir(filepath.Join(paths.DesktopDir(), p), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // missing or just deleted: not in the map
			}
			if fi, err := d.Info(); err == nil {
				m[p] = fileStamp{fi.Size(), fi.ModTime()}
			}
			return nil
		})
	}
	return m
}

// save is Save with the copy to use; check runs on the finished copy, and an error from it keeps the old snapshot.
func save(uuid string, copyTree func(src, dst string) error, check func() error) error {
	dst, err := snapshotDir(uuid)
	if err != nil {
		return err
	}
	cfg, err := readConfig()
	if err != nil {
		return err
	}
	if cur := accountUUID(cfg); cur != uuid {
		return fmt.Errorf("%w: expected %s, found %q", ErrForeignLogin, uuid, cur)
	}
	if !loggedIn(cfg) {
		return ErrNotLoggedIn
	}
	keys := map[string]json.RawMessage{}
	for k, v := range cfg {
		if isLoginKey(k) {
			keys[k] = v
		}
	}
	keysJSON, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return fsx.ReplaceDir(dst, func(tmp string) error {
		for _, p := range loginPaths {
			src := filepath.Join(paths.DesktopDir(), p)
			if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return err
			}
			if err := copyTree(src, filepath.Join(tmp, p)); err != nil {
				return err
			}
		}
		if err := check(); err != nil {
			return err
		}
		if err := fsx.WriteFileAtomic(filepath.Join(tmp, keysFile), keysJSON, 0o600); err != nil {
			return err
		}
		return fsx.WriteFileAtomic(filepath.Join(tmp, uuidFile), []byte(uuid), 0o600)
	})
}

// Restore replaces Desktop's live login with the account's snapshot, or clears it (fresh=true) when there is none.
// Call only while Desktop is quit, after saving the outgoing account; the caller enforces both.
func Restore(uuid string) (fresh bool, err error) {
	snap, err := snapshotDir(uuid)
	if err != nil {
		return false, err
	}
	fresh = !HasSnapshot(uuid)
	if _, err := os.Stat(snap); fresh && err == nil {
		return false, fmt.Errorf("snapshot %s is not tagged with account %s", snap, uuid)
	}
	if _, err := os.Lstat(snap + ".old"); fresh && err == nil {
		return false, fmt.Errorf("snapshot %s.old left by an interrupted save; refusing to treat the account as fresh", snap)
	}
	// read and parse everything before touching Desktop's files, so a bad input changes nothing
	cfg, err := readConfig()
	if err != nil {
		return false, err
	}
	saved := map[string]json.RawMessage{}
	if !fresh {
		b, err := os.ReadFile(filepath.Join(snap, keysFile))
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(b, &saved); err != nil {
			return false, fmt.Errorf("%s: %w", keysFile, err)
		}
	}
	cfgPath := filepath.Join(paths.DesktopDir(), "config.json")
	perm := os.FileMode(0o600)
	if fi, err := os.Stat(cfgPath); err == nil {
		perm = fi.Mode().Perm()
	}
	maps.DeleteFunc(cfg, func(k string, _ json.RawMessage) bool { return isLoginKey(k) })
	// strip the login keys first: if a file swap fails below, Desktop is left with no account uuid,
	// so a later Save refuses instead of filing a mixed login under the old account
	if err := writeConfig(cfgPath, cfg, perm); err != nil {
		return false, err
	}

	for _, p := range loginPaths {
		live, src := filepath.Join(paths.DesktopDir(), p), filepath.Join(snap, p)
		fi, err := os.Lstat(src)
		switch {
		case fresh || errors.Is(err, fs.ErrNotExist):
			err = fsx.RemoveAny(live)
		case err != nil:
		case fi.IsDir():
			err = fsx.ReplaceDir(live, func(tmp string) error { return fsx.CopyTree(src, tmp) })
		default:
			var b []byte
			if b, err = os.ReadFile(src); err == nil {
				err = fsx.WriteFileAtomic(live, b, fi.Mode().Perm())
			}
		}
		if err != nil {
			return false, fmt.Errorf("restore %s: %w", p, err)
		}
	}

	for k, v := range saved {
		if isLoginKey(k) {
			cfg[k] = v
		}
	}
	return fresh, writeConfig(cfgPath, cfg, perm)
}

func writeConfig(path string, cfg map[string]json.RawMessage, perm os.FileMode) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, buf.Bytes(), perm)
}

// BackupLogin copies Desktop's login set plus config.json into dst (a new directory), leaving nothing behind
// when it fails. Desktop may be running.
func BackupLogin(dst string) (err error) {
	defer func() {
		if err != nil {
			fsx.RemoveAny(dst)
		}
	}()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	for _, p := range append([]string{"config.json"}, loginPaths...) {
		src := filepath.Join(paths.DesktopDir(), p)
		if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := fsx.CopyLive(src, filepath.Join(dst, p)); err != nil {
			return err
		}
	}
	return nil
}

// RemoveSnapshot deletes the saved login for uuid, and the copies an interrupted save can leave next to it.
func RemoveSnapshot(uuid string) error {
	dir, err := snapshotDir(uuid)
	if err != nil {
		return err
	}
	errs := []error{fsx.RemoveAny(dir), fsx.RemoveAny(dir + ".tmp"), fsx.RemoveAny(dir + ".old")}
	ents, _ := os.ReadDir(filepath.Dir(dir))
	for _, e := range ents { // old copies ReplaceDir couldn't delete at the time
		if strings.HasPrefix(e.Name(), uuid+".old-") {
			errs = append(errs, fsx.RemoveAny(filepath.Join(filepath.Dir(dir), e.Name())))
		}
	}
	return errors.Join(errs...)
}
