package desktop

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/paths"
)

const (
	uuidA = "aaaaaaaa-0000-0000-0000-000000000001"
	uuidB = "bbbbbbbb-0000-0000-0000-000000000002"
)

// env points Desktop and baton at temp dirs; nothing real is touched.
func env(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BATON_DESKTOP_DIR", filepath.Join(dir, "Claude"))
	t.Setenv("BATON_HOME", filepath.Join(dir, ".baton"))
	t.Setenv("BATON_DESKTOP_LOG", filepath.Join(dir, "Logs", "main.log"))
	if err := os.MkdirAll(paths.DesktopDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return paths.DesktopDir()
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func config(t *testing.T, d string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(read(t, filepath.Join(d, "config.json"))), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// login lays down a full login set for one account, tagged so accounts are distinguishable.
func login(t *testing.T, d, uuid, tag string) {
	t.Helper()
	write(t, filepath.Join(d, "Cookies"), "cookies-"+tag)
	write(t, filepath.Join(d, "Cookies-journal"), "journal-"+tag)
	write(t, filepath.Join(d, "Local Storage", "leveldb", "000003.log"), "ls-"+tag)
	write(t, filepath.Join(d, "Session Storage", "CURRENT"), "ss-"+tag)
	write(t, filepath.Join(d, "IndexedDB", "https_claude.ai_0.indexeddb.leveldb", "LOG"), "idb-"+tag)
	write(t, filepath.Join(d, "WebStorage", "QuotaManager"), "ws-"+tag)
	cfg := map[string]any{
		"locale":                 "en-US",
		"darkMode":               "dark",
		"oauth:tokenCache":       "tc-" + tag,
		"oauth:tokenCacheV2":     "tc2-" + tag,
		"lastKnownAccountUuid":   uuid,
		"bootSideSessions":       []any{"s-" + tag},
		"bootSidebarPlaceholder": map[string]any{"tag": tag},
	}
	b, _ := json.Marshal(cfg)
	write(t, filepath.Join(d, "config.json"), string(b))
}

func setConfigKey(t *testing.T, d, k string, v any) {
	t.Helper()
	cfg := config(t, d)
	cfg[k] = v
	b, _ := json.Marshal(cfg)
	write(t, filepath.Join(d, "config.json"), string(b))
}

func TestSaveRestoreRoundTrip(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	if err := Save(uuidA); err != nil {
		t.Fatal(err)
	}
	if !HasSnapshot(uuidA) || HasSnapshot(uuidB) {
		t.Fatal("HasSnapshot wrong after save")
	}
	snap := filepath.Join(paths.Home(), "desktop", uuidA)
	if fi, err := os.Stat(snap); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("snapshot dir: %v %v", fi, err)
	}
	if got := read(t, filepath.Join(snap, "account-uuid")); got != uuidA {
		t.Fatalf("account-uuid = %q", got)
	}
	var keys map[string]any
	json.Unmarshal([]byte(read(t, filepath.Join(snap, "config-keys.json"))), &keys)
	if len(keys) != 5 || keys["locale"] != nil {
		t.Fatalf("config-keys.json holds %v", keys)
	}

	// switch to B by hand: B logs in, user changes an unrelated setting
	login(t, d, uuidB, "B")
	os.Remove(filepath.Join(d, "Cookies-journal"))
	write(t, filepath.Join(d, "Local Storage", "leveldb", "extra-B"), "only B")
	setConfigKey(t, d, "locale", "tr-TR")
	if err := Save(uuidB); err != nil {
		t.Fatal(err)
	}

	fresh, err := Restore(uuidA)
	if err != nil || fresh {
		t.Fatalf("Restore A: fresh=%v err=%v", fresh, err)
	}
	for p, want := range map[string]string{
		"Cookies":                          "cookies-A",
		"Cookies-journal":                  "journal-A",
		"Local Storage/leveldb/000003.log": "ls-A",
		"Session Storage/CURRENT":          "ss-A",
		"IndexedDB/https_claude.ai_0.indexeddb.leveldb/LOG": "idb-A",
		"WebStorage/QuotaManager":                           "ws-A",
	} {
		if got := read(t, filepath.Join(d, p)); got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "Local Storage", "leveldb", "extra-B")); !os.IsNotExist(err) {
		t.Error("B's extra file survived restore of A")
	}
	cfg := config(t, d)
	if cfg["lastKnownAccountUuid"] != uuidA || cfg["oauth:tokenCache"] != "tc-A" || cfg["oauth:tokenCacheV2"] != "tc2-A" {
		t.Errorf("login keys not restored: %v", cfg)
	}
	if b, _ := json.Marshal(cfg["bootSidebarPlaceholder"]); string(b) != `{"tag":"A"}` {
		t.Errorf("bootSidebarPlaceholder = %s", b)
	}
	if cfg["locale"] != "tr-TR" || cfg["darkMode"] != "dark" {
		t.Errorf("unrelated keys changed: %v", cfg)
	}
	if cur, _ := CurrentAccountUUID(); cur != uuidA {
		t.Errorf("CurrentAccountUUID = %q", cur)
	}

	// back to B: B never had a journal, so A's must be gone
	if fresh, err := Restore(uuidB); err != nil || fresh {
		t.Fatalf("Restore B: fresh=%v err=%v", fresh, err)
	}
	if _, err := os.Stat(filepath.Join(d, "Cookies-journal")); !os.IsNotExist(err) {
		t.Error("A's Cookies-journal survived restore of B")
	}
	if got := read(t, filepath.Join(d, "Cookies")); got != "cookies-B" {
		t.Errorf("Cookies = %q", got)
	}
}

func TestRestoreWithoutSnapshotClearsLogin(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	fresh, err := Restore(uuidB)
	if err != nil || !fresh {
		t.Fatalf("fresh=%v err=%v", fresh, err)
	}
	for _, p := range loginPaths {
		if _, err := os.Stat(filepath.Join(d, p)); !os.IsNotExist(err) {
			t.Errorf("%s still present", p)
		}
	}
	cfg := config(t, d)
	for _, k := range loginKeys {
		if _, ok := cfg[k]; ok {
			t.Errorf("key %s still present", k)
		}
	}
	if cfg["locale"] != "en-US" || cfg["darkMode"] != "dark" {
		t.Errorf("unrelated keys lost: %v", cfg)
	}

	// a snapshot dir tagged with another account must not be restored, nor treated as fresh
	login(t, d, uuidA, "A")
	write(t, filepath.Join(paths.Home(), "desktop", uuidB, "account-uuid"), uuidA)
	if _, err := Restore(uuidB); err == nil {
		t.Fatal("restored a snapshot tagged with another account")
	}
	if read(t, filepath.Join(d, "Cookies")) != "cookies-A" || config(t, d)["lastKnownAccountUuid"] != uuidA {
		t.Fatal("live login touched by a refused restore")
	}
}

func TestSaveRefusesForeignLogin(t *testing.T) {
	d := env(t)
	login(t, d, uuidB, "B") // user logged Desktop into B by hand; baton thinks A is active
	if err := Save(uuidA); !errors.Is(err, ErrForeignLogin) {
		t.Fatalf("err = %v, want ErrForeignLogin", err)
	}
	if HasSnapshot(uuidA) {
		t.Fatal("B's login was filed under A")
	}
	if _, err := os.Stat(filepath.Join(paths.Home(), "desktop", uuidA)); !os.IsNotExist(err) {
		t.Fatal("snapshot dir created for A")
	}

	// an existing good snapshot of A must survive a refused save
	login(t, d, uuidA, "A")
	if err := Save(uuidA); err != nil {
		t.Fatal(err)
	}
	login(t, d, uuidB, "B")
	if err := Save(uuidA); !errors.Is(err, ErrForeignLogin) {
		t.Fatalf("err = %v", err)
	}
	if got := read(t, filepath.Join(paths.Home(), "desktop", uuidA, "Cookies")); got != "cookies-A" {
		t.Fatalf("A's snapshot overwritten: %q", got)
	}

	// logged out (no uuid) is unknown, not ours
	setConfigKey(t, d, "lastKnownAccountUuid", "")
	if err := Save(uuidA); !errors.Is(err, ErrForeignLogin) {
		t.Fatalf("empty uuid: err = %v", err)
	}
	os.Remove(filepath.Join(d, "config.json"))
	if err := Save(uuidA); !errors.Is(err, ErrForeignLogin) {
		t.Fatalf("no config: err = %v", err)
	}
}

func TestBadUUIDRejected(t *testing.T) {
	env(t)
	for _, u := range []string{"", ".", "..", "../x", "a/b"} {
		if _, err := Restore(u); err == nil {
			t.Errorf("Restore(%q) accepted", u)
		}
		if HasSnapshot(u) {
			t.Errorf("HasSnapshot(%q) true", u)
		}
	}
}

// encryptCookie mirrors Chromium's macOS v10 scheme, meta version >= 24.
func encryptCookie(t *testing.T, password, host, value string) []byte {
	t.Helper()
	key, err := pbkdf2.Key(sha1.New, password, []byte("saltysalt"), 1003, 16)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte(host))
	plain := append(h[:], value...)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	plain = append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, _ := aes.NewCipher(key)
	out := make([]byte, len(plain))
	cipher.NewCBCEncrypter(block, bytes.Repeat([]byte(" "), 16)).CryptBlocks(out, plain)
	return append([]byte("v10"), out...)
}

func TestReadCookiesDecryptsV24(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Application Support") // the real path has a space; the sqlite URI must escape it
	os.Mkdir(dir, 0o700)
	db, err := sql.Open("sqlite", filepath.Join(dir, "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	const pw = "fake-safe-storage-password"
	stmts := []string{
		`create table meta(key text not null unique primary key, value text)`,
		`insert into meta values('version','24')`,
		`create table cookies(host_key text, name text, value text, encrypted_value blob)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	ins := `insert into cookies values(?,?,?,?)`
	db.Exec(ins, ".claude.ai", "sessionKey", "", encryptCookie(t, pw, ".claude.ai", "sk-ant-sid01-secret"))
	db.Exec(ins, "claude.ai", "lastActiveOrg", "", encryptCookie(t, pw, "claude.ai", "org-123"))
	db.Exec(ins, "claude.ai", "plain", "unencrypted", []byte{})
	db.Exec(ins, "evilclaude.ai", "sessionKey", "not-claude", []byte{}) // a lookalike host must not be read
	db.Exec(ins, ".example.com", "other", "", encryptCookie(t, pw, ".example.com", "nope"))
	db.Close()

	kc := keychain.NewFake()
	if _, err := ReadCookies(dir, kc); err == nil {
		t.Fatal("expected error without keychain password")
	}
	kc.Set("Claude Safe Storage", "Claude", []byte(pw))
	got, err := ReadCookies(dir, kc)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"sessionKey": "sk-ant-sid01-secret", "lastActiveOrg": "org-123", "plain": "unencrypted"}
	if len(got) != len(want) {
		t.Fatalf("got %d cookies, want %d", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("cookie %s wrong", k) // never print values
		}
	}

	kc.Set("Claude Safe Storage", "Claude", []byte("wrong password"))
	if _, err := ReadCookies(dir, kc); err == nil {
		t.Fatal("wrong key decrypted")
	}
}

func TestReadCookiesLive(t *testing.T) {
	if os.Getenv("BATON_LIVE") != "1" {
		t.Skip("set BATON_LIVE=1 to read the real Desktop cookie DB (copied, read-only)")
	}
	home, _ := os.UserHomeDir()
	src := filepath.Join(home, "Library", "Application Support", "Claude", "Cookies")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Cookies"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCookies(dir, keychain.System())
	if err != nil {
		t.Fatal(err)
	}
	if got["sessionKey"] == "" {
		t.Fatalf("no sessionKey among %d claude.ai cookies", len(got))
	}
}

// exitErr mimics *exec.ExitError's ExitCode.
type exitErr int

func (e exitErr) Error() string { return "exit " + strconv.Itoa(int(e)) }
func (e exitErr) ExitCode() int { return int(e) }

// fakeRunner scripts pgrep results and records every command.
type fakeRunner struct {
	alive int   // pgrep calls that still report Running
	fail  error // returned by pgrep once alive runs out; nil means exit 1 (not running)
	calls []string
	slept time.Duration
}

func (f *fakeRunner) proc() sysProcess {
	return sysProcess{
		run: func(_ context.Context, name string, args ...string) error {
			f.calls = append(f.calls, name+" "+strings.Join(args, " "))
			if strings.HasSuffix(name, "pgrep") {
				switch {
				case f.alive > 0:
					f.alive--
					return nil
				case f.fail != nil:
					return f.fail
				}
				return exitErr(1)
			}
			return nil
		},
		sleep: func(d time.Duration) { f.slept += d },
	}
}

func TestQuitWaitsThenFlushes(t *testing.T) {
	ctx := context.Background()
	f := &fakeRunner{alive: 4} // one pre-check, then 3 polls while alive
	if err := f.proc().Quit(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.calls[1], `quit app "Claude"`) {
		t.Fatalf("second call %q", f.calls[1])
	}
	if f.slept != 4*time.Second { // 3 polls while alive + 1 s flush
		t.Fatalf("slept %v", f.slept)
	}

	// what Desktop finishes before it is gone can take it 100 s
	f = &fakeRunner{alive: 1000}
	if err := f.proc().Quit(ctx, true); !errors.Is(err, ErrQuitRefused) {
		t.Fatalf("err = %v", err)
	}
	if f.slept != 2*time.Minute {
		t.Fatalf("slept %v on refusal", f.slept)
	}

	// exits right at the deadline: the final check must see it
	f = &fakeRunner{alive: 1 + 120}
	if err := f.proc().Quit(ctx, true); err != nil {
		t.Fatalf("exit at deadline: %v", err)
	}
	if f.slept != 121*time.Second {
		t.Fatalf("slept %v", f.slept)
	}

	f = &fakeRunner{}
	if err := f.proc().Quit(ctx, true); err != nil || len(f.calls) != 1 || f.slept != 0 {
		t.Fatalf("not running: err=%v calls=%v slept=%v", err, f.calls, f.slept)
	}
}

// launchd kills a baton that was told to stop after a minute, and the switch still has to be finished by then.
func TestQuitGivesUpSoonerWhenBatonHasToEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeRunner{alive: 1000}
	p := f.proc()
	p.sleep = func(d time.Duration) {
		if f.slept += d; f.slept == 45*time.Second {
			cancel()
		}
	}
	if err := p.Quit(ctx, true); !errors.Is(err, ErrQuitRefused) {
		t.Fatalf("err = %v", err)
	}
	if f.slept != 75*time.Second {
		t.Fatalf("slept %v, want 30 s more than the 45 before baton had to end", f.slept)
	}
	f = &fakeRunner{alive: 1000} // told to stop just before the quit
	if err := f.proc().Quit(ctx, true); !errors.Is(err, ErrQuitRefused) || f.slept != 30*time.Second {
		t.Fatalf("err = %v, slept %v", err, f.slept)
	}
}

func TestQuitSendsTermWhenAppleScriptFails(t *testing.T) {
	var calls []string
	termed := false
	p := sysProcess{
		run: func(_ context.Context, name string, args ...string) error {
			calls = append(calls, name+" "+strings.Join(args, " "))
			switch {
			case strings.HasSuffix(name, "osascript"):
				return exitErr(1) // -128 user canceled
			case strings.HasSuffix(name, "pkill"):
				termed = true
			case strings.HasSuffix(name, "pgrep") && termed:
				return exitErr(1)
			}
			return nil
		},
		sleep: func(time.Duration) {},
	}
	if err := p.Quit(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	want := "/usr/bin/pkill -TERM -a -U " + strconv.Itoa(os.Getuid()) + " -x Claude"
	if !termed || calls[len(calls)-2] != want {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
}

func TestQuitSendsTermAfterGracePeriod(t *testing.T) {
	f := &fakeRunner{alive: 1000}
	f.proc().Quit(context.Background(), true)
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, "pkill -TERM") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("TERM sent %d times", n)
	}
}

// Without force Desktop decides: it asks the user when something is running, and SIGTERM would skip that question.
func TestQuitWithoutForceOnlyAsks(t *testing.T) {
	for name, script := range map[string]error{"asked": nil, "answered with an error": exitErr(1)} {
		f := &fakeRunner{alive: 1000}
		p := f.proc()
		run := p.run
		p.run = func(ctx context.Context, name string, args ...string) error {
			if err := run(ctx, name, args...); err != nil || !strings.HasSuffix(name, "osascript") {
				return err
			}
			return script
		}
		if err := p.Quit(context.Background(), false); !errors.Is(err, ErrQuitRefused) || f.slept != 2*time.Minute {
			t.Errorf("%s: err = %v after %v", name, err, f.slept)
		}
		if slices.ContainsFunc(f.calls, func(c string) bool { return strings.Contains(c, "pkill") }) {
			t.Errorf("%s: SIGTERM sent", name)
		}
	}
	f := &fakeRunner{alive: 20} // it quits by itself: nothing was running, or the user said yes
	if err := f.proc().Quit(context.Background(), false); err != nil {
		t.Fatal(err)
	}
}

// osascript blocks while Desktop shows a dialog or macOS asks for permission: that time counts too, and SIGTERM
// still goes out.
func TestQuitDoesNotWaitForAStuckAppleScript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var termed time.Duration
		start := time.Now()
		p := sysProcess{
			run: func(ctx context.Context, name string, args ...string) error {
				switch {
				case strings.HasSuffix(name, "osascript"):
					<-ctx.Done()
					return ctx.Err()
				case strings.HasSuffix(name, "pkill"):
					termed = time.Since(start)
				}
				return nil
			},
			sleep: time.Sleep,
		}
		if err := p.Quit(t.Context(), true); !errors.Is(err, ErrQuitRefused) {
			t.Fatalf("err = %v", err)
		}
		if d := time.Since(start); d != 2*time.Minute || termed != 3*time.Second {
			t.Fatalf("Quit took %v, SIGTERM after %v", d, termed)
		}
	})
}

func TestQuitNoTermWhenAppleScriptWorks(t *testing.T) {
	f := &fakeRunner{alive: 3} // pre-check + 2 polls, gone before the 3 s grace ends
	if err := f.proc().Quit(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "pkill") {
			t.Fatalf("unexpected TERM: %v", f.calls)
		}
	}
}

func TestRunningErrorIsNotSuccess(t *testing.T) {
	boom := exitErr(3)
	f := &fakeRunner{fail: boom}
	if running, err := f.proc().Running(); err == nil || running {
		t.Fatalf("pgrep failure: running=%v err=%v", running, err)
	}
	if err := f.proc().Quit(context.Background(), true); !errors.Is(err, boom) {
		t.Fatalf("Quit before: err = %v", err)
	}
	f = &fakeRunner{alive: 2, fail: errors.New("pgrep missing")} // fails mid-poll
	if err := f.proc().Quit(context.Background(), true); err == nil || errors.Is(err, ErrQuitRefused) {
		t.Fatalf("Quit mid-poll: err = %v", err)
	}
}

func TestProcessCommands(t *testing.T) {
	f := &fakeRunner{alive: 1}
	p := f.proc()
	if r, err := p.Running(); !r || err != nil {
		t.Fatalf("Running = %v %v", r, err)
	}
	if r, err := p.Running(); r || err != nil {
		t.Fatalf("Running = %v %v", r, err)
	}
	p.Launch()
	p.Activate()
	pg := "/usr/bin/pgrep -a -U " + strconv.Itoa(os.Getuid()) + " -x Claude"
	want := []string{pg, pg, "/usr/bin/open -g -a Claude", `/usr/bin/osascript -e tell application "Claude" to activate`}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(f.calls, "\n"))
	}
}

// macOS's pgrep leaves out its own ancestors: without -a, a baton started from Desktop's Code tab doesn't see the Desktop
// it runs in, and would swap the login files under it.
func TestInsideDesktop(t *testing.T) {
	for name, c := range map[string]struct{ all, others, want bool }{
		"started by Desktop": {true, false, true},
		"Desktop beside it":  {true, true, false},
		"no Desktop":         {false, false, false},
	} {
		p := sysProcess{run: func(_ context.Context, name string, args ...string) error {
			if match := c.others || c.all && slices.Contains(args, "-a"); !match {
				return exitErr(1)
			}
			return nil
		}}
		if in, err := p.Inside(); in != c.want || err != nil {
			t.Errorf("%s: Inside = %v %v", name, in, err)
		}
		if running, err := p.Running(); running != c.all || err != nil {
			t.Errorf("%s: Running = %v %v", name, running, err)
		}
	}
	p := sysProcess{run: func(context.Context, string, ...string) error { return exitErr(3) }}
	if in, err := p.Inside(); in || err == nil {
		t.Errorf("pgrep failed: Inside = %v %v", in, err)
	}
}

func TestPartialRestoreBlocksSave(t *testing.T) {
	d := env(t)
	login(t, d, uuidB, "B")
	if err := Save(uuidB); err != nil {
		t.Fatal(err)
	}
	login(t, d, uuidA, "A")
	if err := Save(uuidA); err != nil {
		t.Fatal(err)
	}
	// IndexedDB comes after Cookies in the restore order, so Cookies is already B's when it fails
	locked := filepath.Join(paths.Home(), "desktop", uuidB, "IndexedDB")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	if _, err := Restore(uuidB); err == nil {
		t.Fatal("Restore with unreadable snapshot succeeded")
	}
	if err := Save(uuidA); !errors.Is(err, ErrForeignLogin) {
		t.Fatalf("Save after partial restore: err = %v, want ErrForeignLogin", err)
	}
	if got := read(t, filepath.Join(paths.Home(), "desktop", uuidA, "Cookies")); got != "cookies-A" {
		t.Fatalf("A's snapshot overwritten after partial restore")
	}
	if config(t, d)["locale"] != "en-US" {
		t.Fatal("unrelated keys lost by partial restore")
	}
}

// busyCopy copies like SaveLive while Desktop writes: Cookies changes during every copy.
func busyCopy(d string) func(src, dst string) error {
	return func(src, dst string) error {
		p := filepath.Join(d, "Cookies")
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(p, append(b, 'x'), 0o600); err != nil {
			return err
		}
		return fsx.CopyLive(src, dst)
	}
}

// Saving while Desktop writes never fails on a file that vanishes, and never replaces a snapshot taken at rest.
func TestSaveLiveKeepsTheSnapshotWhileDesktopWrites(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	if err := SaveLive(uuidA); err != nil {
		t.Fatal(err)
	}
	if err := saveLive(uuidA, busyCopy(d)); !errors.Is(err, ErrInUse) {
		t.Fatalf("err = %v, want ErrInUse", err)
	}
	if got := read(t, filepath.Join(paths.Home(), "desktop", uuidA, "Cookies")); got != "cookies-A" {
		t.Fatalf("snapshot replaced by an inconsistent copy: %q", got)
	}
	// at rest again: a new sign-in replaces it
	login(t, d, uuidA, "A2")
	if err := SaveLive(uuidA); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(paths.Home(), "desktop", uuidA, "Cookies")); got != "cookies-A2" {
		t.Fatalf("snapshot = %q", got)
	}
}

func TestSaveLiveTakesABusyCopyWhenNothingIsSaved(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	if err := saveLive(uuidA, busyCopy(d)); err != nil || !HasSnapshot(uuidA) {
		t.Fatalf("saved = %v, err %v", HasSnapshot(uuidA), err)
	}
}

// Files Desktop deletes and recreates during the copy (LevelDB tables, the cookie journal) don't fail it.
func TestLiveCopiesSurviveVanishingFiles(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	done, stopped := make(chan struct{}), make(chan struct{})
	ldb := filepath.Join(d, "Local Storage", "leveldb", "000009.ldb")
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
				os.WriteFile(ldb, []byte("x"), 0o600)
				os.Remove(ldb)
			}
		}
	}()
	defer func() { close(done); <-stopped }()
	for i := range 20 {
		if err := BackupLogin(filepath.Join(t.TempDir(), "b")); err != nil {
			t.Fatalf("backup %d: %v", i, err)
		}
		os.RemoveAll(paths.Home())
		if err := SaveLive(uuidA); err != nil {
			t.Fatalf("save %d: %v", i, err)
		}
	}
}

func TestFailedBackupLeavesNothing(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	locked := filepath.Join(d, "IndexedDB")
	os.Chmod(locked, 0)
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	dst := filepath.Join(t.TempDir(), "b")
	if err := BackupLogin(dst); err == nil {
		t.Fatal("unreadable login backed up")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("partial backup left: %v", err)
	}
}

// A token cache key baton has never seen still belongs to the login: it is saved with it and never left behind
// next to another account's.
func TestUnknownTokenCacheKeyMovesWithTheLogin(t *testing.T) {
	d := env(t)
	login(t, d, uuidB, "B")
	if err := Save(uuidB); err != nil {
		t.Fatal(err)
	}
	login(t, d, uuidA, "A")
	setConfigKey(t, d, "oauth:tokenCacheV3", "tc3-A")
	if err := Save(uuidA); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(uuidB); err != nil {
		t.Fatal(err)
	}
	if v, ok := config(t, d)["oauth:tokenCacheV3"]; ok {
		t.Fatalf("A's %v left next to B's login", v)
	}
	if _, err := Restore(uuidA); err != nil {
		t.Fatal(err)
	}
	if v := config(t, d)["oauth:tokenCacheV3"]; v != "tc3-A" {
		t.Fatalf("tokenCacheV3 = %v", v)
	}
	write(t, filepath.Join(d, "config.json"), `{"lastKnownAccountUuid":"`+uuidA+`","oauth:tokenCacheV3":"x"}`)
	if _, signedIn, err := LoginState(d); !signedIn || err != nil {
		t.Fatalf("signedIn = %v, %v", signedIn, err)
	}
}

// An interrupted save leaves copies of the login next to the snapshot; removing the account removes them too.
func TestRemoveSnapshotRemovesInterruptedCopies(t *testing.T) {
	d := env(t)
	login(t, d, uuidB, "B")
	snap := filepath.Join(paths.Home(), "desktop", uuidB)
	for _, p := range []string{snap, snap + ".old", snap + ".old-1700000000", snap + ".tmp"} {
		write(t, filepath.Join(p, "Cookies"), "cookies-B")
	}
	if err := RemoveSnapshot(uuidB); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(snap + "*"); len(left) != 0 {
		t.Fatalf("left: %v", left)
	}
}

func TestNullConfig(t *testing.T) {
	d := env(t)
	write(t, filepath.Join(d, "config.json"), "null")
	if u, err := CurrentAccountUUID(); u != "" || err != nil {
		t.Fatalf("CurrentAccountUUID = %q %v", u, err)
	}
	if err := Save(uuidA); !errors.Is(err, ErrForeignLogin) {
		t.Fatalf("Save: %v", err)
	}
	if fresh, err := Restore(uuidA); !fresh || err != nil {
		t.Fatalf("Restore: fresh=%v err=%v", fresh, err)
	}
	// restoring a real snapshot onto a null config writes keys into the map
	login(t, d, uuidA, "A")
	if err := Save(uuidA); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(d, "config.json"), "null")
	if fresh, err := Restore(uuidA); fresh || err != nil {
		t.Fatalf("Restore snapshot: fresh=%v err=%v", fresh, err)
	}
	if config(t, d)["lastKnownAccountUuid"] != uuidA {
		t.Fatal("keys not restored onto null config")
	}
}

func TestRestoreRefusesInterruptedSave(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	write(t, filepath.Join(paths.Home(), "desktop", uuidB+".old", "account-uuid"), uuidB)
	if _, err := Restore(uuidB); err == nil {
		t.Fatal("treated an interrupted save as fresh")
	}
	if read(t, filepath.Join(d, "Cookies")) != "cookies-A" || config(t, d)["lastKnownAccountUuid"] != uuidA {
		t.Fatal("live login touched")
	}
}

func TestSaveRequiresTokenCache(t *testing.T) {
	d := env(t)
	login(t, d, uuidA, "A")
	if err := Save(uuidA); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(d, "Cookies"), "cookies-logged-out")
	cfg := config(t, d)
	delete(cfg, "oauth:tokenCacheV2")
	cfg["oauth:tokenCache"] = nil
	b, _ := json.Marshal(cfg)
	write(t, filepath.Join(d, "config.json"), string(b))
	if err := Save(uuidA); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v, want ErrNotLoggedIn", err)
	}
	if got := read(t, filepath.Join(paths.Home(), "desktop", uuidA, "Cookies")); got != "cookies-A" {
		t.Fatal("snapshot overwritten by a logged-out save")
	}
}

// Quitting Desktop ends what Claude left running in the background and what runs in the Code tab's terminals. Desktop
// itself asks about the first only, so baton looks for both before a restart that nobody waits for.
func TestCommands(t *testing.T) {
	const tree = `
    1     0 ??       /sbin/launchd
  501     1 ??       /Applications/Claude.app/Contents/MacOS/Claude
  502   501 ??       /Applications/Claude.app/Contents/Frameworks/Claude Helper (Renderer).app/Contents/MacOS/Claude Helper (Renderer) --type=renderer
  510   501 ??       /Applications/Claude.app/Contents/Frameworks/Claude Helper.app/Contents/MacOS/Claude Helper --type=utility --utility-sub-type=node.mojom.NodeService
  520   501 ??       /Applications/Claude.app/Contents/Helpers/disclaimer /Users/me/Library/Application Support/Claude/claude-code/2.1.355/claude.app/Contents/MacOS/claude --output-format stream-json
  521   520 ??       /Users/me/Library/Application Support/Claude/claude-code/2.1.355/claude.app/Contents/MacOS/claude --output-format stream-json
  522   521 ??       npm exec some-mcp-server
  523   522 ??       node some-mcp-server
  550   510 ttys001  /bin/zsh -l
  560   510 ttys002  /bin/zsh -l
  900     1 ??       /Applications/iTerm.app/Contents/MacOS/iTerm2
  901   900 ttys003  -zsh
  902   901 ttys003  claude
  903   902 ttys003  /bin/zsh -c source /Users/me/.claude/shell-snapshots/snapshot-zsh-9.sh 2>/dev/null || true && eval 'make'
`
	const background = "  530   521 ??       /bin/zsh -c source /Users/me/.claude/shell-snapshots/snapshot-zsh-1.sh 2>/dev/null || true && eval 'npm run dev'\n" +
		"  531   530 ??       npm run dev\n"
	const inTab = "  561   560 ttys002  vim notes.txt\n"
	for _, c := range []struct {
		name, ps string
		pids     string
		want     int
	}{
		{"nothing but idle chats, their servers and open terminals", tree, "501\n", 0},
		{"a command Claude left running", tree + background, "501\n", 1},
		{"one in a terminal of the Code tab", tree + inTab, "501\n", 1},
		{"both", tree + inTab + background, "501\n", 2},
		{"a second Desktop", tree + "  700     1 ??       /Applications/Claude.app/Contents/MacOS/Claude\n  701   700 ??  sh -c . shell-snapshots/x\n", "501\n700\n", 1},
	} {
		var calls []string
		p := sysProcess{out: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			if strings.HasSuffix(name, "pgrep") {
				return []byte(c.pids), nil
			}
			return []byte(c.ps), nil
		}}
		if n, err := p.Commands(); n != c.want || err != nil {
			t.Errorf("%s: %d %v, want %d", c.name, n, err, c.want)
		}
		uid := strconv.Itoa(os.Getuid())
		if want := []string{"/usr/bin/pgrep -a -U " + uid + " -x Claude", "/bin/ps -axww -U " + uid + " -o pid=,ppid=,tty=,command="}; !slices.Equal(calls, want) {
			t.Fatalf("calls %q", calls)
		}
	}

	for name, c := range map[string]struct {
		failing string
		err     error
		ok      bool
	}{
		"Desktop doesn't run": {"pgrep", exitErr(1), true},
		"pgrep fails":         {"pgrep", exitErr(3), false},
		"ps fails":            {"ps", exitErr(1), false},
	} {
		p := sysProcess{out: func(_ context.Context, name string, _ ...string) ([]byte, error) {
			if filepath.Base(name) == c.failing {
				return nil, c.err
			}
			return []byte("501\n"), nil
		}}
		if n, err := p.Commands(); n != 0 || (err == nil) != c.ok {
			t.Errorf("%s: %d %v", name, n, err)
		}
	}
}

// Desktop's sign-in ends four weeks after its last use, and the cookie says when: nobody has to open Desktop to find out.
func TestSessionExpires(t *testing.T) {
	at := time.Date(2027, 1, 20, 8, 43, 12, 0, time.UTC)
	const chromium = 13444908192 * 1000000 // that moment in microseconds since 1601
	type cookie struct {
		host, name string
		expires    int64
	}
	for name, c := range map[string]struct {
		jar  []cookie
		want time.Time
	}{
		"signed in":              {[]cookie{{".claude.ai", "sessionKey", chromium}, {".claude.ai", "sessionKeyV3", chromium + 9e6}, {"claude.ai", "other", 1}}, at},
		"until Desktop quits":    {[]cookie{{".claude.ai", "sessionKey", 0}}, time.Time{}},
		"no sign-in":             {[]cookie{{".claude.ai", "other", chromium}}, time.Time{}},
		"another site's cookie":  {[]cookie{{"evilclaude.ai", "sessionKey", chromium}}, time.Time{}},
		"nothing baton can read": {nil, time.Time{}},
	} {
		dir := t.TempDir()
		if c.jar != nil {
			db, err := sql.Open("sqlite", filepath.Join(dir, "Cookies"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`create table cookies(host_key text, name text, expires_utc integer)`); err != nil {
				t.Fatal(err)
			}
			for _, k := range c.jar {
				db.Exec(`insert into cookies values(?,?,?)`, k.host, k.name, k.expires)
			}
			db.Close()
		}
		if got := SessionExpires(dir); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// What Desktop logs when it starts: signed in within two seconds, or its login page.
func TestSignInSince(t *testing.T) {
	const (
		start = "2026-12-23 04:50:44 [info] Starting app {\n  version: '2.1.19',\n}\n"
		page  = "2026-12-23 19:41:02 [info] [signin] window 1 at the login page (stepUp: no; reauth=1: no; from=logout: no)\n"
		left  = "2026-12-23 19:41:12 [info] [signin] window 1 left the sign in pages\n"
	)
	in := func(uuid string) string {
		return "2026-12-23 04:50:45 [info] claude.ai account active and logged in\n" +
			"2026-12-23 04:50:45 [info] [LocalSessionManager] Initialization succeeded — accountId=" + uuid + ", orgId=cccccccc-0000-0000-0000-000000000009, existingSessions=0\n"
	}
	for name, c := range map[string]struct {
		before, since string
		want          SignIn
	}{
		"not opened yet":                    {start + in(uuidA), "", SignIn{}},
		"opening":                           {start + in(uuidA), start, SignIn{}},
		"signed in":                         {start + page, start + in(uuidB), SignIn{Account: uuidB}},
		"at its login page":                 {start + in(uuidA), start + page, SignIn{Page: true}},
		"signing in":                        {"", start + page + left, SignIn{}},
		"signed in by hand":                 {"", start + page + left + in(uuidB), SignIn{Account: uuidB}},
		"signed out later":                  {"", start + in(uuidB) + page, SignIn{Page: true}},
		"asked to sign in anew, and did":    {"", start + in(uuidB) + page + left, SignIn{Account: uuidB}},
		"opened again":                      {"", start + in(uuidB) + start, SignIn{}},
		"a chat's text that looks like one": {"", start + "2026-12-23 04:51:00 [info] title: [signin] window 1 at the login page (\n", SignIn{}},
	} {
		env(t)
		write(t, paths.DesktopLog(), c.before)
		from := LogEnd()
		write(t, paths.DesktopLog(), c.before+c.since)
		if got, err := SignInSince(from); got != c.want || err != nil {
			t.Errorf("%s: %+v %v, want %+v", name, got, err, c.want)
		}
	}

	env(t)
	if from := LogEnd(); from != 0 {
		t.Fatalf("no log ends at %d", from)
	}
	if got, err := SignInSince(0); got != (SignIn{}) || err != nil {
		t.Fatalf("no log: %+v %v", got, err)
	}
	write(t, paths.DesktopLog(), strings.Repeat(start, 20))
	from := LogEnd()
	write(t, paths.DesktopLog(), start+in(uuidA)) // a full log is put aside, and a new one started
	if got, err := SignInSince(from); got != (SignIn{Account: uuidA}) || err != nil {
		t.Fatalf("new log: %+v %v", got, err)
	}
}
