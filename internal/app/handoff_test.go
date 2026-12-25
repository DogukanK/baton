package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
	_ "modernc.org/sqlite"
)

func TestOfferHandoffNamesAccountAndMarks(t *testing.T) {
	t.Setenv("BATON_HOME", t.TempDir())
	st, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}
	key := state.AccountKey{AccountUUID: "a", OrgUUID: "o"}
	st.SaveAccounts([]state.Account{{Key: key, Email: "jane@example.com"}})
	a := NewForTest(st, keychain.NewFake(), nil)
	var got string
	a.Notify = func(s string) { got = s }
	a.OfferHandoff(key) // chat handoff is off by default: no offer, no notification
	if _, ok := a.HandoffOffer(); ok || got != "" {
		t.Fatalf("offered with handoff off: %q", got)
	}
	a.Configure("handoff", "on")
	a.Notify = nil
	a.OfferHandoff(key) // nil Notify must not panic
	a.Notify = func(s string) { got = s }
	a.OfferHandoff(key)
	if got != "Continue a chat from jane? Pick it from the baton menu." {
		t.Fatalf("got %q", got)
	}
	if k, ok := a.HandoffOffer(); !ok || k != key {
		t.Fatal("offer not marked")
	}
	if err := a.Handoff(context.Background(), key, "../x"); err == nil {
		t.Fatal("path traversal uuid accepted")
	}
}

// --- end to end ---

type fakeDesktop struct {
	running, inside            bool
	runErr, quitErr, cmdErr    error
	activated, quits, launches int
	commands                   int
	forced                     []bool // of each quit
}

func (f *fakeDesktop) Running() (bool, error) { return f.running, f.runErr }
func (f *fakeDesktop) Inside() (bool, error)  { return f.inside, nil }
func (f *fakeDesktop) Commands() (int, error) { return f.commands, f.cmdErr }
func (f *fakeDesktop) Quit(ctx context.Context, force bool) error {
	f.quits, f.forced = f.quits+1, append(f.forced, force)
	if f.quitErr != nil {
		return f.quitErr
	}
	if ctx.Err() != nil {
		return desktop.ErrQuitRefused
	}
	f.running = false
	return nil
}
func (f *fakeDesktop) Launch() error   { f.launches++; f.running = true; return nil }
func (f *fakeDesktop) Activate() error { f.activated++; return nil }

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

// writeCookies creates dir/Cookies holding an encrypted sessionKey tagged with who.
func writeCookies(t *testing.T, dir, pw, who string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []string{
		`create table meta(key text not null unique primary key, value text)`,
		`insert into meta values('version','24')`,
		`create table cookies(host_key text, name text, value text, encrypted_value blob)`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	db.Exec(`insert into cookies values(?,?,?,?)`, ".claude.ai", "sessionKey", "", encryptCookie(t, pw, ".claude.ai", "sk-"+who))
}

type handoffEnv struct {
	a        *App
	srv      *httptest.Server
	hits     atomic.Int32
	sessions []string // sessionKey seen per request
	clip     string
	notes    []string
	dt       *fakeDesktop
	key      state.AccountKey
}

func newHandoffEnv(t *testing.T) *handoffEnv {
	e := &handoffEnv{key: state.AccountKey{AccountUUID: "acct-1", OrgUUID: "org-1"}, dt: &fakeDesktop{}}
	root := t.TempDir()
	t.Setenv("BATON_HOME", filepath.Join(root, ".baton"))
	t.Setenv("BATON_DESKTOP_DIR", filepath.Join(root, "Claude"))
	t.Setenv("BATON_DESKTOP_LOG", filepath.Join(root, "main.log"))
	const pw = "pw"
	writeCookies(t, filepath.Join(root, ".baton", "desktop", "acct-1"), pw, "snap")
	writeCookies(t, filepath.Join(root, "Claude"), pw, "live")
	kc := keychain.NewFake()
	kc.Set("Claude Safe Storage", "Claude", []byte(pw))

	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		e.sessions = append(e.sessions, r.Header.Get("Cookie"))
		switch {
		case r.URL.Path == "/api/organizations":
			w.Write([]byte(`[{"uuid":"o1","capabilities":["chat"]}]`))
		case strings.HasSuffix(r.URL.Path, "/chat_conversations"):
			w.Write([]byte(`[{"uuid":"c1","name":"Plan","updated_at":"2026-01-02T03:04:05Z"}]`))
		case strings.HasSuffix(r.URL.Path, "/c1"):
			w.Write([]byte(`{"name":"Plan","chat_messages":[{"sender":"human","content":[{"type":"text","text":"hello"}]},{"sender":"assistant","content":[{"type":"text","text":"hi"}]}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(e.srv.Close)

	st, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}
	e.a = NewForTest(st, kc, nil)
	e.a.Configure("handoff", "on")
	e.a.Desktop = e.dt
	e.a.Notify = func(s string) { e.notes = append(e.notes, s) }
	e.a.copyToClip = func(s string) error { e.clip = s; return nil }
	e.a.chatClient = func(c map[string]string) *chats.Client {
		return &chats.Client{HTTP: e.srv.Client(), Base: e.srv.URL, Cookies: c}
	}
	return e
}

func TestHandoffEndToEnd(t *testing.T) {
	e := newHandoffEnv(t)
	if err := e.a.Handoff(context.Background(), e.key, "c1"); err != nil {
		t.Fatal(err)
	}
	want := chats.Render(map[string]any{"chat_messages": []any{
		map[string]any{"sender": "human", "content": []any{map[string]any{"type": "text", "text": "hello"}}},
		map[string]any{"sender": "assistant", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
	}}, "Plan", 150_000)
	p := filepath.Join(paths.Home(), "handoff", "c1.md")
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(p); string(b) != want {
		t.Fatalf("file text wrong:\n%s", b)
	}
	if e.clip != want {
		t.Fatal("clipboard text differs")
	}
	if e.dt.activated != 1 {
		t.Fatalf("activate called %d times", e.dt.activated)
	}
	if len(e.notes) != 1 || e.notes[0] != "“Plan” is on your clipboard. Paste it into a new chat." {
		t.Fatalf("notes %q", e.notes)
	}
	if !strings.Contains(e.sessions[0], "sessionKey=sk-snap") {
		t.Fatal("cookies did not come from the snapshot dir")
	}
}

func TestHandoffUsesLiveCookiesForActiveDesktop(t *testing.T) {
	e := newHandoffEnv(t)
	st, _ := e.a.Store.State()
	st.ActiveDesktop = &e.key
	e.a.Store.SaveState(st)
	if err := e.a.Handoff(context.Background(), e.key, "c1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.sessions[0], "sessionKey=sk-live") {
		t.Fatal("cookies did not come from the live Desktop dir")
	}
}

func TestRecentChatsCachedAndCopied(t *testing.T) {
	e := newHandoffEnv(t)
	first, err := e.a.RecentChats(context.Background(), e.key)
	if err != nil || len(first) != 1 {
		t.Fatalf("%v %v", first, err)
	}
	hits := e.hits.Load()
	first[0].Name = "mutated"
	second, err := e.a.RecentChats(context.Background(), e.key)
	if err != nil {
		t.Fatal(err)
	}
	if e.hits.Load() != hits {
		t.Fatal("second call hit the server")
	}
	if second[0].Name != "Plan" {
		t.Fatal("cache shares its slice with callers")
	}
}

func TestRecentChatsDoesNotCacheCancellation(t *testing.T) {
	e := newHandoffEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.a.RecentChats(ctx, e.key); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fetch: %v", err)
	}
	if convs, err := e.a.RecentChats(context.Background(), e.key); err != nil || len(convs) != 1 {
		t.Fatalf("a canceled fetch was cached: %v %v", convs, err)
	}
}

func TestPbcopyGetsAUTF8Locale(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	if env := pbcopyCmd("ğ").Environ(); !slices.Contains(env, "LC_ALL=en_US.UTF-8") || slices.Contains(env, "LC_ALL=C") {
		t.Fatal("pbcopy would read the text in another encoding")
	}
}

func TestDaemonStartPrunesOldHandoffs(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(paths.Home(), "handoff")
	old, recent := filepath.Join(dir, "old.md"), filepath.Join(dir, "new.md")
	writeAll(t, map[string]string{old: "x", recent: "x"})
	at := func(p string, age time.Duration) {
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	at(old, 31*24*time.Hour)
	at(recent, 29*24*time.Hour)
	if err := e.a.RunDaemon(context.Background(), quitFrontend{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("a transcript older than 30 days was kept")
	}
	if _, err := os.Stat(recent); err != nil {
		t.Fatal("a recent transcript was removed")
	}
}

// How long baton keeps the copies it puts aside is the user's choice.
func TestCopiesAreKeptAsLongAsSet(t *testing.T) {
	e := newEnv(t)
	handoff := filepath.Join(paths.Home(), "handoff", "c1.md")
	when := time.Now().Add(-40 * 24 * time.Hour)
	chats := filepath.Join(paths.Home(), "backups", when.UTC().Format(time.RFC3339)+"-chats", "local_1.json")
	writeAll(t, map[string]string{handoff: "x", chats: "{}"})
	if err := os.Chtimes(handoff, when, when); err != nil {
		t.Fatal(err)
	}
	pruned := func() (gone int) {
		e.a.pruneOld()
		for _, p := range []string{handoff, chats} {
			if _, err := os.Stat(p); os.IsNotExist(err) {
				gone++
			}
		}
		return gone
	}
	e.set(t, "keep", "90d")
	if n := pruned(); n != 0 {
		t.Fatalf("%d of 2 copies gone after 40 of 90 days", n)
	}
	e.a.prunedAt = time.Time{}                                                                 // a day later
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"keepCopies"`), 0o600) // it may say a year
	if n := pruned(); n != 0 {
		t.Fatalf("%d of 2 copies gone without knowing the setting", n)
	}
	if err := e.a.ResetConfig(); err != nil {
		t.Fatal(err)
	}
	e.set(t, "keep", "39d")
	if n := pruned(); n != 2 { // at once: that wasn't today's turn
		t.Fatalf("%d of 2 copies gone after 40 of 39 days", n)
	}
}

// A daemon that stays up for weeks prunes from its poll loop, once a day.
func TestLoopPrunesOldHandoffsDaily(t *testing.T) {
	e := newEnv(t)
	start := time.Now()
	now := start
	e.a.now = func() time.Time { return now }
	p := filepath.Join(paths.Home(), "handoff", "old.md")
	writeAll(t, map[string]string{p: "x"})
	written := start.Add(-30*24*time.Hour + time.Hour) // passes 30 days in an hour
	if err := os.Chtimes(p, written, written); err != nil {
		t.Fatal(err)
	}
	e.a.pruneOld() // daemon start
	oneRound := func() {
		// no update check: it would go to the network
		if err := e.a.updateState(func(s *state.State) { s.UpdateCheckedAt = now }); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		e.a.loop(ctx, cancel)
	}
	now = start.Add(23 * time.Hour)
	oneRound()
	if _, err := os.Stat(p); err != nil {
		t.Fatal("pruned twice within a day")
	}
	now = start.Add(25 * time.Hour)
	oneRound()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("a running daemon kept a transcript older than 30 days")
	}
}
