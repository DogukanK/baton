package codeauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/state"
)

var (
	keyA = state.AccountKey{AccountUUID: "acct-a", OrgUUID: "org-a"}
	keyB = state.AccountKey{AccountUUID: "acct-b", OrgUUID: "org-b"}
	keyC = state.AccountKey{AccountUUID: "acct-c", OrgUUID: "org-c"}
)

const liveBlob = `{
  "claudeAiOauth": {"accessToken": "at-a", "refreshToken": "rt-a-1", "expiresAt": 1765000000123, "scopes": ["user:inference"], "subscriptionType": "max"},
  "mcpOAuth": {"srv|9f": {"serverName": "srv", "accessToken": "mcp-tok", "expiresAt": 1765000000999, "nested": {"x": [1, 2.5, "<&>"], "big": 12345678901234567890}}},
  "zExtra": "keep me"
}`

func oauthAccount(k state.AccountKey, email string) map[string]any {
	return map[string]any{"accountUuid": k.AccountUUID, "organizationUuid": k.OrgUUID, "emailAddress": email, "displayName": "D"}
}

func claudeJSON(k state.AccountKey) string {
	b, _ := json.Marshal(oauthAccount(k, k.AccountUUID+"@x.com"))
	return `{
  "numStartups": 42,
  "oauthAccount": ` + string(b) + `,
  "projects": {"/tmp/p": {"allowedTools": [], "history": [{"display": "<b>&</b>"}]}},
  "bigNumber": 12345678901234567890,
  "theme": "dark"
}`
}

// setup builds a temp HOME with Claude Code logged in as `live`, and a saved baton item for B.
func setup(t *testing.T, live state.AccountKey) *keychain.Fake {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BATON_CLAUDE_HOME", filepath.Join(dir, ".claude"))
	t.Setenv("BATON_CLAUDE_JSON", filepath.Join(dir, ".claude.json"))
	t.Setenv("USER", "tester")
	t.Setenv("BATON_HOME", filepath.Join(dir, ".baton"))
	if err := os.Mkdir(filepath.Join(dir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(claudeJSON(live)), 0o600); err != nil {
		t.Fatal(err)
	}
	kc := keychain.NewFake()
	kc.Set(codeServices[0], "tester", []byte(liveBlob))
	kc.Set(batonService, "acct-b:org-b:code", []byte(`{"accessToken":"at-b","refreshToken":"rt-b","expiresAt":1765000000456,"subscriptionType":"pro"}`))
	return kc
}

func rawTop(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func compact(t *testing.T, b []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestSwapPreservesMcpOAuth(t *testing.T) {
	kc := setup(t, keyA)
	if err := Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")); err != nil {
		t.Fatal(err)
	}
	after, _ := kc.Get(codeServices[0], "tester")
	before, got := rawTop(t, []byte(liveBlob)), rawTop(t, after)
	for _, k := range []string{"mcpOAuth", "zExtra"} {
		if compact(t, got[k]) != compact(t, before[k]) {
			t.Errorf("%s changed:\n got %s\nwant %s", k, got[k], before[k])
		}
	}
	if len(got) != len(before) {
		t.Errorf("top-level keys: got %d want %d", len(got), len(before))
	}
	var cao map[string]any
	json.Unmarshal(got["claudeAiOauth"], &cao)
	if cao["refreshToken"] != "rt-b" || cao["subscriptionType"] != "pro" {
		t.Errorf("claudeAiOauth not B's: %v", cao)
	}
	saved, err := Load(kc, keyA)
	if err != nil || saved.RefreshToken != "rt-a-1" || saved.AccessToken != "at-a" || saved.ExpiresAt != 1765000000123 || saved.Raw["subscriptionType"] != "max" {
		t.Errorf("A not saved: %+v %v", saved, err)
	}
	if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("journal left after successful swap")
	}
	live, err := ReadLive(kc)
	if err != nil || live.Key != keyB || live.Email != "b@x.com" || live.Creds.RefreshToken != "rt-b" {
		t.Errorf("live after swap: %+v %v", live, err)
	}
}

func TestSwapRewritesOnlyOauthAccount(t *testing.T) {
	kc := setup(t, keyA)
	before := rawTop(t, []byte(claudeJSON(keyA)))
	if err := Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON"))
	got := rawTop(t, b)
	if len(got) != len(before) {
		t.Errorf("top-level keys: got %d want %d", len(got), len(before))
	}
	for k, v := range before {
		if k == "oauthAccount" {
			continue
		}
		if compact(t, got[k]) != compact(t, v) {
			t.Errorf("%s changed:\n got %s\nwant %s", k, got[k], v)
		}
	}
	want, _ := json.Marshal(oauthAccount(keyB, "b@x.com"))
	if compact(t, got["oauthAccount"]) != compact(t, want) {
		t.Errorf("oauthAccount = %s", got["oauthAccount"])
	}
	if fi, _ := os.Stat(os.Getenv("BATON_CLAUDE_JSON")); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
}

func TestSwapRefusesForeignLogin(t *testing.T) {
	check := func(t *testing.T, kc *keychain.Fake, wantBlob, wantJSON string) {
		t.Helper()
		err := Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com"))
		if !errors.Is(err, ErrForeignLogin) {
			t.Fatalf("err = %v, want ErrForeignLogin", err)
		}
		if b, _ := kc.Get(codeServices[0], "tester"); string(b) != wantBlob {
			t.Error("blob touched")
		}
		if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != wantJSON {
			t.Error("~/.claude.json touched")
		}
		if _, err := Load(kc, keyA); !errors.Is(err, keychain.ErrNotFound) {
			t.Error("live creds were filed under A")
		}
	}
	t.Run("claude.json says another account", func(t *testing.T) {
		kc := setup(t, keyC)
		check(t, kc, liveBlob, claudeJSON(keyC))
	})
	t.Run("blob ids disagree with claude.json", func(t *testing.T) {
		kc := setup(t, keyA)
		var m map[string]any
		json.Unmarshal([]byte(liveBlob), &m)
		m["claudeAiOauth"].(map[string]any)["accountUuid"] = keyC.AccountUUID
		b, _ := json.Marshal(m)
		kc.Set(codeServices[0], "tester", b)
		check(t, kc, string(b), claudeJSON(keyA))
	})
	t.Run("target oauthAccount is not the target key", func(t *testing.T) {
		kc := setup(t, keyA)
		if err := Swap(kc, keyA, keyB, oauthAccount(keyC, "c@x.com")); err == nil {
			t.Fatal("mismatched toAccount accepted")
		}
		if b, _ := kc.Get(codeServices[0], "tester"); string(b) != liveBlob {
			t.Error("blob touched")
		}
	})
}

func TestSwapHoldsLocksAndSavesLatest(t *testing.T) {
	kc := setup(t, keyA)
	lockDir := filepath.Join(os.Getenv("BATON_CLAUDE_HOME"), ".oauth_refresh.lock")
	held, done := make(chan struct{}), make(chan error, 1)
	go func() { // Claude Code mid-refresh: holds the lock, rotates the refresh token, releases.
		release, err := AcquireProperLock(lockDir, time.Second)
		if err != nil {
			done <- err
			close(held)
			return
		}
		close(held)
		time.Sleep(300 * time.Millisecond)
		var m map[string]any
		json.Unmarshal([]byte(liveBlob), &m)
		m["claudeAiOauth"].(map[string]any)["refreshToken"] = "rt-a-2"
		b, _ := json.Marshal(m)
		kc.Set(codeServices[0], "tester", b)
		release()
		done <- nil
	}()
	<-held
	start := time.Now()
	if err := Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Error("Swap did not wait for the refresh lock")
	}
	saved, err := Load(kc, keyA)
	if err != nil || saved.RefreshToken != "rt-a-2" {
		t.Fatalf("saved %q (%v), want rotated rt-a-2", saved.RefreshToken, err)
	}
	for _, p := range []string{lockDir, os.Getenv("BATON_CLAUDE_HOME") + ".lock", os.Getenv("BATON_CLAUDE_JSON") + ".lock"} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock %s left behind", p)
		}
	}
}

func TestStaleLockIsBroken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "x.lock")
	os.Mkdir(dir, 0o755)
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(dir, old, old)
	start := time.Now()
	release, err := AcquireProperLock(dir, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Error("stale lock not broken promptly")
	}
	if fi, _ := os.Stat(dir); time.Since(fi.ModTime()) > 10*time.Second {
		t.Error("lock mtime not fresh after acquire")
	}
	release()
	release() // idempotent
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Error("release left lock dir")
	}

	// A fresh lock held by someone else is not broken; we time out.
	os.Mkdir(dir, 0o755)
	if _, err := AcquireProperLock(dir, 200*time.Millisecond); !errors.Is(err, ErrLockTimeout) {
		t.Errorf("fresh lock: err = %v, want ErrLockTimeout", err)
	}
}

func TestStaleLockRemoveFailureHonorsWait(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "x.lock")
	os.Mkdir(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "f"), nil, 0o600) // non-empty: os.Remove fails
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(dir, old, old)
	res := make(chan error, 1)
	go func() {
		_, err := AcquireProperLock(dir, 200*time.Millisecond)
		res <- err
	}()
	select {
	case err := <-res:
		if !errors.Is(err, ErrLockTimeout) {
			t.Fatalf("err = %v, want ErrLockTimeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("AcquireProperLock ignored wait (spinning on a stale lock it cannot remove)")
	}
}

// halfSwap leaves the state a crash after the blob write would: A saved, blob = B, ~/.claude.json = A, journal present.
func halfSwap(t *testing.T, kc *keychain.Fake, blobCreds string) {
	t.Helper()
	live, err := ReadLive(kc)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveTo(kc, keyA, live.Creds); err != nil {
		t.Fatal(err)
	}
	if blobCreds != "" {
		var m map[string]json.RawMessage
		json.Unmarshal([]byte(liveBlob), &m)
		m["claudeAiOauth"] = json.RawMessage(blobCreds)
		b, _ := json.Marshal(m)
		kc.Set(codeServices[0], "tester", b)
	}
	if err := writeJournal(journal{From: keyA, To: keyB, ToAccount: oauthAccount(keyB, "b@x.com"), StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func liveOAuthAccount(t *testing.T) state.AccountKey {
	t.Helper()
	cj, _, err := readClaudeJSON()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(cj["oauthAccount"], &m)
	k, _ := ids(m)
	return k
}

func TestRecoverFinishesHalfSwap(t *testing.T) {
	kc := setup(t, keyA)
	b, _ := kc.Get(batonService, "acct-b:org-b:code")
	halfSwap(t, kc, string(b))
	if err := Recover(kc); err != nil {
		t.Fatal(err)
	}
	if k := liveOAuthAccount(t); k != keyB {
		t.Errorf("~/.claude.json oauthAccount = %v, want B", k)
	}
	if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("journal not removed")
	}
	if live, err := ReadLive(kc); err != nil || live.Key != keyB {
		t.Errorf("live = %+v, %v", live, err)
	}
}

func TestRecoverNoopWhenBlobIsFrom(t *testing.T) {
	kc := setup(t, keyA)
	halfSwap(t, kc, "")
	if err := Recover(kc); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
		t.Error("~/.claude.json touched")
	}
	if b, _ := kc.Get(codeServices[0], "tester"); string(b) != liveBlob {
		t.Error("blob touched")
	}
	if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("journal not removed")
	}
	if err := Recover(kc); err != nil { // no journal: no-op
		t.Fatal(err)
	}
}

const unknownCreds = `{"accessToken":"at-x","refreshToken":"rt-x","expiresAt":1}`

func TestRecoverUnknownBlobKeepsJournal(t *testing.T) {
	kc := setup(t, keyA)
	halfSwap(t, kc, unknownCreds)
	if err := Recover(kc); !errors.Is(err, ErrSwapInterrupted) {
		t.Fatalf("err = %v, want ErrSwapInterrupted", err)
	}
	if _, err := os.Stat(journalPath()); err != nil {
		t.Errorf("journal removed: %v", err)
	}
	if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
		t.Error("~/.claude.json touched")
	}
}

func TestSwapRefusesWhenRecoverFails(t *testing.T) {
	kc := setup(t, keyA)
	halfSwap(t, kc, unknownCreds)
	blob, _ := kc.Get(codeServices[0], "tester")
	savedA, _ := kc.Get(batonService, "acct-a:org-a:code")
	if err := Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")); !errors.Is(err, ErrSwapInterrupted) {
		t.Fatalf("err = %v, want ErrSwapInterrupted", err)
	}
	if b, _ := kc.Get(codeServices[0], "tester"); string(b) != string(blob) {
		t.Error("blob touched")
	}
	if b, _ := kc.Get(batonService, "acct-a:org-a:code"); string(b) != string(savedA) {
		t.Error("A's saved login overwritten")
	}
	if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
		t.Error("~/.claude.json touched")
	}
	for _, p := range []string{".oauth_refresh.lock", "../.claude.lock"} {
		if _, err := os.Stat(filepath.Join(os.Getenv("BATON_CLAUDE_HOME"), p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("lock %s left behind", p)
		}
	}
}

func TestSwapDefersSignalUntilWindowEnds(t *testing.T) {
	kc := setup(t, keyA)
	got := make(chan os.Signal, 4) // the caller's own handler; Go delivers to every registered channel
	signal.Notify(got, syscall.SIGINT)
	defer signal.Stop(got)

	// Hold ~/.claude.json.lock so Swap parks inside the window, after the blob write.
	release, err := AcquireProperLock(os.Getenv("BATON_CLAUDE_JSON")+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if live, _ := kc.Get(codeServices[0], "tester"); bytes.Contains(live, []byte("rt-b")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("swap never reached the window")
		}
	}

	syscall.Kill(os.Getpid(), syscall.SIGINT)
	select {
	case <-got: // original delivery
	case <-time.After(2 * time.Second):
		t.Fatal("SIGINT not delivered to caller's handler")
	}
	select {
	case <-got:
		t.Fatal("signal re-sent while swap is still in the window")
	case <-time.After(150 * time.Millisecond):
	}

	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if k := liveOAuthAccount(t); k != keyB {
		t.Fatalf("swap did not complete: oauthAccount = %v", k)
	}
	select {
	case <-got: // re-delivered after the window, so default handling or the caller's handler runs
	case <-time.After(2 * time.Second):
		t.Fatal("held signal not re-delivered after swap")
	}
}

// While Swap waits for Claude Code's lock nothing has changed yet, so a signal must act at once, not be held and re-sent.
func TestSwapLockWaitIsInterruptible(t *testing.T) {
	kc := setup(t, keyA)
	got := make(chan os.Signal, 4)
	signal.Notify(got, syscall.SIGINT)
	defer signal.Stop(got)

	release, err := AcquireProperLock(filepath.Join(os.Getenv("BATON_CLAUDE_HOME"), ".oauth_refresh.lock"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")) }()
	time.Sleep(200 * time.Millisecond) // Swap is now polling the held lock

	syscall.Kill(os.Getpid(), syscall.SIGINT)
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("SIGINT not delivered")
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
		t.Fatal("signal was held during the lock wait and re-sent after Swap")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestSwapJournalCleanupErrorIsDistinct(t *testing.T) {
	kc := setup(t, keyA)
	release, err := AcquireProperLock(os.Getenv("BATON_CLAUDE_JSON")+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com")) }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if live, _ := kc.Get(codeServices[0], "tester"); bytes.Contains(live, []byte("rt-b")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("swap never reached the window")
		}
	}
	home := os.Getenv("BATON_HOME")
	os.Chmod(home, 0o500) // journal is written; its removal will now fail
	defer os.Chmod(home, 0o700)
	release()
	err = <-done
	if !errors.Is(err, ErrJournalCleanup) {
		t.Fatalf("err = %v, want ErrJournalCleanup", err)
	}
	if k := liveOAuthAccount(t); k != keyB {
		t.Fatalf("swap not done: %v", k)
	}
	os.Chmod(home, 0o700)
	if err := Recover(kc); err != nil { // leftover journal is harmless: blob is B, so Recover just clears it
		t.Fatal(err)
	}
	if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("journal not cleared by Recover")
	}
}

// A refreshed token matches neither saved side, but a /login to the target since leaves ~/.claude.json naming it.
func TestRecoverDoneWhenClaudeJSONNamesTarget(t *testing.T) {
	kc := setup(t, keyA)
	halfSwap(t, kc, unknownCreds)
	if err := os.WriteFile(os.Getenv("BATON_CLAUDE_JSON"), []byte(claudeJSON(keyB)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Recover(kc); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("journal not removed")
	}
	if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyB) {
		t.Error("~/.claude.json touched")
	}
}

func TestDropJournal(t *testing.T) {
	kc := setup(t, keyA)
	halfSwap(t, kc, unknownCreds)
	for range 2 { // the second call finds nothing to drop
		if err := DropJournal(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
		t.Error("journal still there")
	}
}

// Recover's guards leave ~/.claude.json byte-identical and keep the journal.
func TestRecoverGuardsKeepEverything(t *testing.T) {
	for name, prep := range map[string]func(t *testing.T, kc *keychain.Fake){
		"unreadable journal": func(t *testing.T, kc *keychain.Fake) {
			halfSwap(t, kc, "")
			os.WriteFile(journalPath(), []byte("{not json"), 0o600)
		},
		"toAccount names another account": func(t *testing.T, kc *keychain.Fake) {
			b, _ := kc.Get(batonService, "acct-b:org-b:code")
			halfSwap(t, kc, string(b))
			writeJournal(journal{From: keyA, To: keyB, ToAccount: oauthAccount(keyC, "c@x.com"), StartedAt: time.Now()})
		},
	} {
		t.Run(name, func(t *testing.T) {
			kc := setup(t, keyA)
			prep(t, kc)
			j, _ := os.ReadFile(journalPath())
			if err := Recover(kc); !errors.Is(err, ErrSwapInterrupted) {
				t.Fatalf("err = %v, want ErrSwapInterrupted", err)
			}
			if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
				t.Error("~/.claude.json touched")
			}
			if b, _ := os.ReadFile(journalPath()); string(b) != string(j) {
				t.Error("journal changed or removed")
			}
		})
	}
}

// failSetKC refuses writes to Claude Code's credential item and keeps the old value, like the real Keychain.
type failSetKC struct{ *keychain.Fake }

func (k failSetKC) Set(service, account string, data []byte) error {
	if service == codeServices[0] {
		return errors.New("keychain: write refused")
	}
	return k.Fake.Set(service, account, data)
}

// A failed swap rolls back: Claude Code's credential, ~/.claude.json and the journal end as they were.
func TestSwapRollsBack(t *testing.T) {
	for name, run := range map[string]func(t *testing.T, kc *keychain.Fake) error{
		"Keychain write fails": func(t *testing.T, kc *keychain.Fake) error {
			return Swap(failSetKC{kc}, keyA, keyB, oauthAccount(keyB, "b@x.com"))
		},
		"~/.claude.json lock times out": func(t *testing.T, kc *keychain.Fake) error {
			release, err := AcquireProperLock(os.Getenv("BATON_CLAUDE_JSON")+".lock", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			old := lockWait
			lockWait = 200 * time.Millisecond
			defer func() { lockWait = old }()
			return Swap(kc, keyA, keyB, oauthAccount(keyB, "b@x.com"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			kc := setup(t, keyA)
			if err := run(t, kc); err == nil || errors.Is(err, ErrSwapInterrupted) {
				t.Fatalf("err = %v, want a plain failure", err)
			}
			if b, _ := kc.Get(codeServices[0], "tester"); string(b) != liveBlob {
				t.Error("Claude Code's credential not restored")
			}
			if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
				t.Error("~/.claude.json touched")
			}
			if _, err := os.Stat(journalPath()); !errors.Is(err, os.ErrNotExist) {
				t.Error("journal left behind")
			}
		})
	}
}

// blobNaming is liveBlob with the credential naming k, as Claude Code writes it.
func blobNaming(t *testing.T, k state.AccountKey) []byte {
	t.Helper()
	var m map[string]any
	json.Unmarshal([]byte(liveBlob), &m)
	c := m["claudeAiOauth"].(map[string]any)
	c["accountUuid"], c["organizationUuid"] = k.AccountUUID, k.OrgUUID
	b, _ := json.Marshal(m)
	return b
}

func TestFixOAuthAccount(t *testing.T) {
	t.Run("credential names want, claude.json is stale", func(t *testing.T) {
		kc := setup(t, keyA)
		kc.Set(codeServices[0], "tester", blobNaming(t, keyB))
		wrote, err := FixOAuthAccount(kc, oauthAccount(keyB, "b@x.com"), "")
		if err != nil || !wrote {
			t.Fatalf("wrote %v, err %v", wrote, err)
		}
		live, err := ReadLive(kc)
		if err != nil || live.Key != keyB || live.Email != "b@x.com" {
			t.Fatalf("live %+v, err %v", live.Key, err)
		}
		b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON"))
		got, want := rawTop(t, b), rawTop(t, []byte(claudeJSON(keyA)))
		delete(got, "oauthAccount")
		delete(want, "oauthAccount")
		for k := range want {
			if compact(t, got[k]) != compact(t, want[k]) {
				t.Errorf("%s changed", k)
			}
		}
	})
	for name, blob := range map[string]func(t *testing.T) []byte{
		"credential names another account": func(t *testing.T) []byte { return blobNaming(t, keyC) },
		"credential names no account":      func(*testing.T) []byte { return []byte(liveBlob) },
	} {
		t.Run(name, func(t *testing.T) {
			kc := setup(t, keyA)
			kc.Set(codeServices[0], "tester", blob(t))
			if wrote, err := FixOAuthAccount(kc, oauthAccount(keyB, "b@x.com"), ""); err != nil || wrote {
				t.Fatalf("wrote %v, err %v", wrote, err)
			}
			if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
				t.Error("~/.claude.json touched")
			}
		})
	}
	t.Run("credential names the account but no organization", func(t *testing.T) {
		kc := setup(t, keyA)
		kc.Set(codeServices[0], "tester", blobNaming(t, state.AccountKey{AccountUUID: keyB.AccountUUID}))
		if wrote, err := FixOAuthAccount(kc, oauthAccount(keyB, "b@x.com"), ""); err != nil || !wrote {
			t.Fatalf("wrote %v, err %v", wrote, err)
		}
	})
	t.Run("plaintext login next to the Keychain", func(t *testing.T) {
		kc := setup(t, keyA)
		kc.Set(codeServices[0], "tester", blobNaming(t, keyB))
		os.WriteFile(filepath.Join(os.Getenv("BATON_CLAUDE_HOME"), ".credentials.json"), []byte(`{}`), 0o600)
		if wrote, err := FixOAuthAccount(kc, oauthAccount(keyB, "b@x.com"), ""); !errors.Is(err, ErrPlaintextLogin) || wrote {
			t.Fatalf("wrote %v, err %v", wrote, err)
		}
		if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyA) {
			t.Error("~/.claude.json touched")
		}
	})
	t.Run("already in step", func(t *testing.T) {
		kc := setup(t, keyB)
		kc.Set(codeServices[0], "tester", blobNaming(t, keyB))
		if wrote, err := FixOAuthAccount(kc, oauthAccount(keyB, "b@x.com"), ""); err != nil || wrote {
			t.Fatalf("wrote %v, err %v", wrote, err)
		}
		if b, _ := os.ReadFile(os.Getenv("BATON_CLAUDE_JSON")); string(b) != claudeJSON(keyB) {
			t.Error("~/.claude.json rewritten")
		}
	})
}

// A Console API key is stored raw in the item "Claude Code"; it is no subscription login, like an item with only MCP
// logins left. Both must read as logged out, not as a broken credential.
func TestNoSubscriptionLoginIsNotFound(t *testing.T) {
	for name, item := range map[string][2]string{
		"Console API key": {"Claude Code", "sk-ant-api03-xyz"},
		"only MCP logins": {codeServices[0], `{"mcpOAuth":{"x":1}}`},
	} {
		t.Run(name, func(t *testing.T) {
			kc := setup(t, keyA)
			kc.Delete(codeServices[0], "tester")
			kc.Set(item[0], "tester", []byte(item[1]))
			if _, err := ReadLive(kc); !errors.Is(err, keychain.ErrNotFound) {
				t.Fatalf("err = %v, want ErrNotFound", err)
			}
		})
	}
	kc := setup(t, keyA)
	kc.Set(codeServices[0], "tester", []byte("broken"))
	if _, err := ReadLive(kc); err == nil || errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("broken credential: err = %v", err)
	}
}

// With ~/.claude a symlink, Claude Code locks the folder it points to, so baton must wait on that lock.
func TestLockCredentialsFollowsASymlinkedHome(t *testing.T) {
	setup(t, keyA)
	home := os.Getenv("BATON_CLAUDE_HOME")
	real := filepath.Join(t.TempDir(), "dotclaude")
	if err := os.Rename(home, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	hold, err := AcquireProperLock(real+".lock", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	old := lockWait
	lockWait = 100 * time.Millisecond
	defer func() { lockWait = old }()
	if release, err := lockCredentials(); !errors.Is(err, ErrLockTimeout) {
		if err == nil {
			release()
		}
		t.Fatalf("err = %v, want ErrLockTimeout", err)
	}
}

// Claude Code refreshed the token after the cut, so it matches neither saved side, but the credential names its
// account itself: To finishes the switch, From clears it, anything less than a full match changes nothing.
func TestRecoverTrustsTheCredentialsOwnIDs(t *testing.T) {
	creds := func(k state.AccountKey) string {
		return `{"accessToken":"at-x","refreshToken":"rt-x","expiresAt":1,"accountUuid":"` + k.AccountUUID + `","organizationUuid":"` + k.OrgUUID + `"}`
	}
	for name, c := range map[string]struct {
		names, config state.AccountKey
		stuck         bool
	}{
		"target":                  {names: keyB, config: keyB},
		"old account":             {names: keyA, config: keyA},
		"another account":         {names: keyC, config: keyA, stuck: true},
		"target, no organization": {names: state.AccountKey{AccountUUID: keyB.AccountUUID}, config: keyA, stuck: true},
	} {
		t.Run(name, func(t *testing.T) {
			kc := setup(t, keyA)
			halfSwap(t, kc, creds(c.names))
			if err := Recover(kc); errors.Is(err, ErrSwapInterrupted) != c.stuck {
				t.Fatalf("err = %v", err)
			}
			if k := liveOAuthAccount(t); k != c.config {
				t.Errorf("~/.claude.json names %v", k)
			}
			if _, err := os.Stat(journalPath()); errors.Is(err, os.ErrNotExist) == c.stuck {
				t.Errorf("journal: %v", err)
			}
		})
	}
}

// The server refused the login in use and Claude Code emptied it: a swap cut off just before or after that.
func TestRecoverWithAnEmptiedLogin(t *testing.T) {
	emptied := func(k state.AccountKey) string {
		return `{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0,"accountUuid":"` + k.AccountUUID + `","organizationUuid":"` + k.OrgUUID + `"}}`
	}
	for name, c := range map[string]struct {
		blob string
		want state.AccountKey // in ~/.claude.json
	}{
		"nothing installed yet": {emptied(keyA), keyA},
		"installed":             {emptied(keyB), keyB},
		"no ids":                {`{"claudeAiOauth":{"accessToken":"","refreshToken":""}}`, keyA},
	} {
		t.Run(name, func(t *testing.T) {
			kc := setup(t, keyA)
			kc.Set(codeServices[0], "tester", []byte(c.blob))
			writeJournal(journal{From: keyA, To: keyB, ToAccount: oauthAccount(keyB, "b@x.com"), StartedAt: time.Now()})
			if err := Recover(kc); err != nil {
				t.Fatal(err)
			}
			if k, _ := ConfigKey(); k != c.want {
				t.Errorf("~/.claude.json names %v", k)
			}
			if _, unfinished := SwapTarget(); unfinished {
				t.Error("the journal is still there")
			}
		})
	}
}
