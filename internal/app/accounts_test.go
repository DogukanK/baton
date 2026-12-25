package app

import (
	"errors"

	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"

	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

const (
	acctA = "aaaaaaaa-0000-0000-0000-000000000001"
	orgA  = "org-a"
	acctB = "bbbbbbbb-0000-0000-0000-000000000002"
	orgB  = "org-b"
)

type env struct {
	a          *App
	kc         *keychain.Fake
	dir        string
	profile    int    // status for /api/oauth/profile
	profileOrg string // org the profile endpoint reports; "" means the one ~/.claude.json names
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{dir: t.TempDir(), profile: 200}
	t.Setenv("BATON_HOME", filepath.Join(e.dir, ".baton"))
	t.Setenv("BATON_CLAUDE_HOME", filepath.Join(e.dir, ".claude"))
	t.Setenv("BATON_CLAUDE_JSON", filepath.Join(e.dir, ".claude.json"))
	t.Setenv("BATON_DESKTOP_DIR", filepath.Join(e.dir, "Claude"))
	t.Setenv("BATON_DESKTOP_LOG", filepath.Join(e.dir, "main.log"))
	// keep the installed Claude Desktop's version out of the tests: an unreadable plist holds nothing back
	t.Setenv("BATON_DESKTOP_PLIST", filepath.Join(e.dir, "Claude.app", "Contents", "Info.plist"))
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "") // set when the tests run inside a Claude session
	t.Setenv(doctor.AccountDialogEnv, "")
	t.Setenv("USER", "tester")
	os.MkdirAll(filepath.Join(e.dir, ".claude"), 0o700)
	os.MkdirAll(paths.DesktopDir(), 0o700)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.profile != 200 {
			w.WriteHeader(e.profile)
			return
		}
		acct, org := liveKey(e)
		w.Write([]byte(`{"account":{"uuid":"` + acct + `","email":"me@x.com"},"organization":{"uuid":"` + org + `","name":"Org"}}`))
	}))
	t.Cleanup(srv.Close)
	st, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}
	e.kc = keychain.NewFake()
	e.a = NewForTest(st, e.kc, &oauth.Client{HTTP: srv.Client(), TokenURL: srv.URL, APIBase: srv.URL, Version: "test"})
	e.a.userHome = e.dir      // ~/Library/LaunchAgents and ~/.local/bin stay in the temp dir
	e.set(t, "notice", "off") // Desktop switches at once
	return e
}

// liveKey is the account and org ~/.claude.json names, which the fake profile endpoint reports as the token's owner.
func liveKey(e *env) (acct, org string) {
	b, _ := os.ReadFile(filepath.Join(e.dir, ".claude.json"))
	var m struct {
		OAuthAccount struct{ AccountUUID, OrganizationUUID string }
	}
	json.Unmarshal(b, &m)
	if e.profileOrg != "" {
		return m.OAuthAccount.AccountUUID, e.profileOrg
	}
	return m.OAuthAccount.AccountUUID, m.OAuthAccount.OrganizationUUID
}

// login makes Claude Code live as (acct, org) with a token valid for an hour.
func (e *env) login(t *testing.T, acct, org string, expiresAt time.Time) {
	t.Helper()
	blob := `{"claudeAiOauth":{"accessToken":"at-` + acct + `","refreshToken":"rt-` + acct + `","expiresAt":` +
		strconv.FormatInt(expiresAt.UnixMilli(), 10) + `},"mcpOAuth":{"x":1}}`
	e.kc.Set("Claude Code-credentials", "tester", []byte(blob))
	cj := `{"oauthAccount":{"accountUuid":"` + acct + `","organizationUuid":"` + org + `","emailAddress":"` + acct + `@x.com"}}`
	if err := os.WriteFile(filepath.Join(e.dir, ".claude.json"), []byte(cj), 0o600); err != nil {
		t.Fatal(err)
	}
}

// desktopLogin makes Desktop look logged in as uuid.
func (e *env) desktopLogin(t *testing.T, uuid string) {
	t.Helper()
	d := paths.DesktopDir()
	os.WriteFile(filepath.Join(d, "config.json"), []byte(`{"lastKnownAccountUuid":"`+uuid+`","oauth:tokenCache":"enc"}`), 0o600)
	os.WriteFile(filepath.Join(d, "Cookies"), []byte("cookies-"+uuid), 0o600)
}

func hour() time.Time { return time.Now().Add(time.Hour) }

func TestAddCapturesCodeAndDesktopWhenSameAccount(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.desktopLogin(t, acctA)
	acct, err := e.a.Add(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if acct.Slot != 1 || !acct.HasCode || !acct.HasDesktop || acct.Email != "me@x.com" || acct.OrgName != "Org" {
		t.Fatalf("account = %+v", acct)
	}
	if acct.OAuthAccount["emailAddress"] != acctA+"@x.com" {
		t.Fatalf("oauthAccount = %v", acct.OAuthAccount)
	}
	if _, err := e.kc.Get("baton", acctA+":"+orgA+":code"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(paths.Home(), "desktop", acctA, "Cookies"))
	if err != nil || string(b) != "cookies-"+acctA {
		t.Fatalf("snapshot: %q %v", b, err)
	}
	st, _ := e.a.Store.State()
	if st.ActiveCode == nil || st.ActiveCode.AccountUUID != acctA || st.ActiveDesktop == nil {
		t.Fatalf("state = %+v", st)
	}

	// A different Desktop login is skipped silently, Code is still captured.
	e.login(t, acctB, orgB, hour())
	acct, err = e.a.Add(context.Background())
	if err != nil || acct.Slot != 2 || !acct.HasCode || acct.HasDesktop {
		t.Fatalf("second add: %+v %v", acct, err)
	}
	// Claude Code is on B now: B must be active, or the daemon would refresh (rotate) the token Claude Code holds.
	// Desktop stays on A, since it wasn't captured.
	if st, _ := e.a.Store.State(); *st.ActiveCode != (state.AccountKey{AccountUUID: acctB, OrgUUID: orgB}) || st.ActiveDesktop.AccountUUID != acctA {
		t.Fatalf("second add: state = %+v", st)
	}
}

func TestAddTwiceUpdatesNotDuplicates(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := e.a.SetAlias("1", "work"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.SetDisabledKey(state.AccountKey{AccountUUID: acctA, OrgUUID: orgA}, true); err != nil {
		t.Fatal(err)
	}
	e.desktopLogin(t, acctA)
	acct, err := e.a.Add(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	accts, _ := e.a.Store.Accounts()
	if len(accts) != 1 || acct.Slot != 1 || acct.Alias != "work" || !acct.Disabled || !acct.HasDesktop {
		t.Fatalf("accounts = %+v", accts)
	}
}

// The saved Desktop login of an account stopped working. Signing Claude Code in again doesn't repair it, a Desktop that
// is signed in to the account does.
func TestAddAgainKeepsADeadDesktopLogin(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctB, orgB, hour())
	e.desktopLogin(t, acctB)
	if acct, err := e.a.Add(context.Background()); err != nil || !acct.HasDesktop {
		t.Fatalf("%+v %v", acct, err)
	}
	accts, _ := e.a.Store.Accounts()
	accts[0].HasDesktop = false
	e.a.Store.SaveAccounts(accts)

	e.desktopLogin(t, acctA)
	if acct, err := e.a.Add(context.Background()); err != nil || acct.HasDesktop {
		t.Fatalf("Desktop elsewhere: %+v %v", acct, err)
	}
	e.desktopLogin(t, acctB)
	e.a.updateState(func(s *state.State) { s.LoginCheck = &state.LoginCheck{To: keyB, SignedOut: true} })
	if acct, err := e.a.Add(context.Background()); err != nil || acct.HasDesktop {
		t.Fatalf("Desktop is at its login page: %+v %v", acct, err)
	}
	desktopLogs(t, leftSignIn, signedIn(keyB)) // no tick has seen it yet
	if acct, err := e.a.Add(context.Background()); err != nil || !acct.HasDesktop {
		t.Fatalf("Desktop signed in again: %+v %v", acct, err)
	}
}

// The list of accounts was lost, the saved logins were not.
func TestAddFindsASavedDesktopLogin(t *testing.T) {
	e := newEnv(t)
	e.desktopLogin(t, acctB)
	if err := desktop.Save(acctB); err != nil {
		t.Fatal(err)
	}
	e.desktopLogin(t, acctA)
	e.login(t, acctB, orgB, hour())
	if acct, err := e.a.Add(context.Background()); err != nil || !acct.HasDesktop {
		t.Fatalf("%+v %v", acct, err)
	}
}

// Desktop's login is per account, so another organization of it comes with the same one, working or not.
func TestAddAnotherOrgKeepsADeadDesktopLogin(t *testing.T) {
	for _, works := range []bool{true, false} {
		e := newEnv(t)
		e.login(t, acctB, orgB, hour())
		e.desktopLogin(t, acctB)
		e.a.Add(context.Background())
		accts, _ := e.a.Store.Accounts()
		accts[0].HasDesktop = works
		e.a.Store.SaveAccounts(accts)

		e.desktopLogin(t, acctA)
		e.login(t, acctB, "org-b2", hour())
		e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":`+credsJSON("b2", hour())+`}`)) // each organization has its own token
		if acct, err := e.a.Add(context.Background()); err != nil || acct.Slot != 2 || acct.HasDesktop != works {
			t.Errorf("works %v: %+v %v", works, acct, err)
		}

		e.desktopLogin(t, acctB) // Desktop is signed in to it again
		e.a.Add(context.Background())
		if accts, _ := e.a.Store.Accounts(); len(accts) != 2 || !accts[0].HasDesktop || !accts[1].HasDesktop {
			t.Errorf("signed in again: %+v", accts)
		}
		accts, _ = e.a.Store.Accounts()
		accts[0].HasDesktop = false // as an older baton left it
		e.a.Store.SaveAccounts(accts)
		e.desktopLogin(t, acctA)
		e.login(t, acctB, "org-b3", hour())
		e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":`+credsJSON("b3", hour())+`}`))
		if acct, err := e.a.Add(context.Background()); err != nil || acct.Slot != 3 || !acct.HasDesktop {
			t.Errorf("a third organization: %+v %v", acct, err)
		}
	}
}

func TestFirstAddTakesBackups(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.desktopLogin(t, acctB) // foreign Desktop login still gets backed up
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	var found string
	for _, k := range e.kc.Keys() {
		if k[0] == "baton" && strings.HasPrefix(k[1], "backup:") {
			found = k[1]
		}
	}
	if found == "" {
		t.Fatal("no backup keychain item")
	}
	raw, _ := e.kc.Get("baton", found)
	if !strings.Contains(string(raw), "mcpOAuth") || !strings.Contains(string(raw), "at-"+acctA) {
		t.Fatalf("backup is not the whole live blob: %s", raw)
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimPrefix(found, "backup:")); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(paths.Home(), "backups"))
	if err != nil || len(ents) != 1 {
		t.Fatalf("backups dir: %v %v", ents, err)
	}
	if b, err := os.ReadFile(filepath.Join(paths.Home(), "backups", ents[0].Name(), "desktop", "Cookies")); err != nil || string(b) != "cookies-"+acctB {
		t.Fatalf("desktop backup: %q %v", b, err)
	}
	// Second add takes no further backup.
	e.login(t, acctB, orgB, hour())
	e.a.Add(context.Background())
	n := 0
	for _, k := range e.kc.Keys() {
		if strings.HasPrefix(k[1], "backup:") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d backups", n)
	}
}

func TestRemoveDeletesKeychainItemAndSnapshot(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.a.Add(context.Background())
	e.login(t, acctB, orgB, hour())
	e.desktopLogin(t, acctB)
	e.a.Add(context.Background())

	if err := e.a.Remove("2"); err == nil || !strings.Contains(err.Error(), "active") {
		t.Fatalf("removing the active account: %v", err)
	}
	e.login(t, acctA, orgA, hour())
	e.desktopLogin(t, acctA)
	e.a.Add(context.Background())
	e.a.updateState(func(s *state.State) { s.PendingDesktop, s.PendingReason = &keyB, "session busy" })
	if err := e.a.Remove("2"); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.a.Store.State(); st.PendingDesktop != nil || st.PendingReason != "" {
		t.Fatalf("pending switch to the removed account kept: %+v", st)
	}
	if _, err := e.kc.Get("baton", acctB+":"+orgB+":code"); err != keychain.ErrNotFound {
		t.Fatalf("keychain item still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Home(), "desktop", acctB)); !os.IsNotExist(err) {
		t.Fatalf("snapshot still there: %v", err)
	}
	if accts, _ := e.a.Store.Accounts(); len(accts) != 1 {
		t.Fatalf("accounts = %+v", accts)
	}
}

func TestRemoveKeepsSnapshotSharedWithAnotherOrg(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.a.Add(context.Background())
	e.login(t, acctB, orgB, hour())
	e.desktopLogin(t, acctB)
	e.a.Add(context.Background())
	e.login(t, acctB, "org-b2", hour())
	e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":`+credsJSON("b2", hour())+`}`)) // each organization has its own token
	e.a.Add(context.Background())
	if err := e.a.Remove("2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Home(), "desktop", acctB)); err != nil {
		t.Fatalf("shared snapshot must stay: %v", err)
	}
}

func TestAddExpiredLoginErrors(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, time.Now().Add(-time.Hour))
	_, err := e.a.Add(context.Background())
	if err == nil || !strings.Contains(err.Error(), "looks expired") {
		t.Fatalf("expired token: %v", err)
	}
	e.login(t, acctA, orgA, hour())
	e.profile = 401
	if _, err = e.a.Add(context.Background()); err == nil || !strings.Contains(err.Error(), "looks expired") {
		t.Fatalf("401: %v", err)
	}
	if accts, _ := e.a.Store.Accounts(); len(accts) != 0 {
		t.Fatal("nothing may be saved on failure")
	}
	if len(e.kc.Keys()) != 1 {
		t.Fatalf("keychain touched: %v", e.kc.Keys())
	}
}

func TestAddInterruptedSwapErrors(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	// Journal names a swap A->B, but the live credential matches neither saved side.
	j := `{"from":"` + acctA + `:` + orgA + `","to":"` + acctB + `:` + orgB + `","toAccount":{"accountUuid":"` + acctB +
		`","organizationUuid":"` + orgB + `"},"startedAt":"2026-01-01T00:00:00Z"}`
	os.MkdirAll(paths.Home(), 0o700)
	journal := filepath.Join(paths.Home(), "swap-journal.json")
	os.WriteFile(journal, []byte(j), 0o600)
	// the token's profile can't be read: nothing vouches for the login, so the journal stays
	e.profile = http.StatusInternalServerError
	if _, err := e.a.Add(context.Background()); err == nil || !strings.Contains(err.Error(), "previous switch was interrupted") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(journal); err != nil {
		t.Fatal("journal removed")
	}
	// the profile names the account ~/.claude.json does: that login is the truth, so the dead end clears
	e.profile = 200
	acct, err := e.a.Add(context.Background())
	if err != nil || acct.Key != (state.AccountKey{AccountUUID: acctA, OrgUUID: orgA}) {
		t.Fatalf("Add = %+v, %v", acct, err)
	}
	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatal("journal kept")
	}
}

func TestListAndFormat(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.a.Add(context.Background())
	e.a.SetAlias("1", "work")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	e.a.now = func() time.Time { return now }
	k := state.AccountKey{AccountUUID: acctA, OrgUUID: orgA}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{k: {
		FiveHour: &state.Window{Pct: 2, ResetsAt: now.Add(4*time.Hour + 45*time.Minute + 20*time.Second)},
		SevenDay: &state.Window{Pct: 2, ResetsAt: now.Add(6*24*time.Hour + 18*time.Hour)},
	}})
	rows, err := e.a.List()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	want := "✓ 1  work  me@x.com  5h 2% (4h 45m) · 7d 2% (6d 18h)"
	if got := FormatRow(rows[0], now); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	// no countdown for an unknown or passed reset; flags say what is off
	r := rows[0]
	r.Usage.FiveHour.ResetsAt, r.Usage.SevenDay.ResetsAt = time.Time{}, now.Add(-time.Minute)
	r.Disabled, r.Unhealthy = true, true
	want = "✓ 1  work  me@x.com  5h 2% · 7d 2%  auto-switch off · needs sign-in"
	if got := FormatRow(r, now); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), "at-") || strings.Contains(string(b), "rt-") {
		t.Fatalf("json leaks secrets: %s", b)
	}
}

// While a failed check pauses Desktop switching, status says so instead of an old waiting reason, like the menu.
func TestStatusSaysDesktopIsPaused(t *testing.T) {
	e := newEnv(t)
	e.a.Store.SaveState(state.State{PendingDesktop: &keyB, PendingReason: "you're active"})
	if s, err := e.a.Status(); err != nil || s.PendingReason != "you're active" || s.DesktopPaused != "" {
		t.Fatalf("Status = %+v %v", s, err)
	}
	e.a.updateState(func(s *state.State) { s.DesktopDisabled, s.DesktopDisabledReason = true, "Desktop config" })
	s, err := e.a.Status()
	if err != nil || s.PendingReason != "" || s.DesktopPaused != "Desktop switching paused: the Desktop config check failed. Run doctor." {
		t.Fatalf("Status = %+v %v", s, err)
	}
}

func TestAliasRules(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.a.Add(context.Background())
	e.login(t, acctB, orgB, hour())
	e.a.Add(context.Background())
	if err := e.a.SetAlias("1", "work"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.SetAlias("2", "work"); err == nil {
		t.Fatal("duplicate alias accepted")
	}
	if err := e.a.SetAlias("2", "7"); err == nil {
		t.Fatal("numeric alias accepted")
	}
	if err := e.a.SetAlias("work", ""); err != nil {
		t.Fatal(err)
	}
	if a, _ := e.a.Store.Find("1"); a.Alias != "" {
		t.Fatal("alias not cleared")
	}
}

func TestAddSkipsDesktopWhileDesktopSwitches(t *testing.T) {
	e := newEnv(t)
	var notes []string
	e.a.Notify = func(s string) { wantTurkish(t, s); notes = append(notes, s) }
	e.login(t, acctA, orgA, hour())
	e.desktopLogin(t, acctA)
	unlock, ok, err := e.a.Store.TryLock("desktop.lock")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer unlock()

	acct, err := e.a.Add(context.Background())
	if err != nil || !acct.HasCode || acct.HasDesktop {
		t.Fatalf("Add = %+v %v", acct, err)
	}
	if _, err := os.Stat(filepath.Join(paths.Home(), "desktop", acctA)); !os.IsNotExist(err) {
		t.Fatal("Desktop saved while a Desktop switch held its lock")
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "wasn't saved") {
		t.Fatalf("notes = %q", notes)
	}
}

// A Desktop login that can't be copied doesn't fail the add: Claude Code's login is saved, and a note says so.
func TestAddSurvivesAnUnreadableDesktopLogin(t *testing.T) {
	e := newEnv(t)
	var notes []string
	e.a.Notify = func(s string) { wantTurkish(t, s); notes = append(notes, s) }
	e.login(t, acctA, orgA, hour())
	if _, err := e.a.Add(context.Background()); err != nil { // past the first add, whose backup must succeed
		t.Fatal(err)
	}
	e.desktopLogin(t, acctA)
	os.Chmod(filepath.Join(paths.DesktopDir(), "Cookies"), 0)
	acct, err := e.a.Add(context.Background())
	if err != nil || !acct.HasCode || acct.HasDesktop {
		t.Fatalf("Add = %+v %v", acct, err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "couldn't copy Claude Desktop's login") {
		t.Fatalf("notes = %q", notes)
	}
	// Desktop is on this very account: the text after that note must not say otherwise
	if DesktopElsewhere(acct) || strings.Contains(e.a.AddedText(acct), "another account") {
		t.Fatalf("text = %q", e.a.AddedText(acct))
	}
}

// Add capturing Desktop on the pending account means Desktop is already there: nothing is left to switch.
func TestAddClearsPendingDesktopWhenCaptured(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	kA := state.AccountKey{AccountUUID: acctA, OrgUUID: orgA}
	st, _ := e.a.Store.State()
	st.PendingDesktop, st.PendingReason = &kA, "you're active"
	e.a.Store.SaveState(st)

	e.desktopLogin(t, acctA)
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.a.Store.State(); st.PendingDesktop != nil || st.PendingReason != "" || *st.ActiveDesktop != kA {
		t.Fatalf("state = %+v", st)
	}
}

func TestAddWhenClaudeCodeLoggedOut(t *testing.T) {
	e := newEnv(t)
	if _, err := e.a.Add(context.Background()); err == nil || !strings.Contains(err.Error(), "isn't logged in") {
		t.Fatalf("err = %v", err)
	}
}

func TestSetOrderRenumbers(t *testing.T) {
	e := newSwitchEnv(t) // 1 work (A), 2 home (B)
	if err := e.a.SetOrder([]string{"home"}); err != nil {
		t.Fatal(err)
	}
	accts, _ := e.a.Store.Accounts()
	if len(accts) != 2 || accts[0].Key != keyB || accts[0].Slot != 1 || accts[1].Key != keyA || accts[1].Slot != 2 {
		t.Fatalf("accounts = %+v", accts)
	}
	if err := e.a.SetOrder([]string{"home", "1"}); err == nil {
		t.Fatal("naming the same account twice was accepted")
	}
}

func TestAddRefusesLoginThatIsNotTheNamedAccount(t *testing.T) {
	e := newEnv(t)
	e.login(t, "acct-1", "org-1", hour())
	e.profileOrg = "org-2" // the token belongs elsewhere: ~/.claude.json is stale
	if _, err := e.a.Add(context.Background()); !errors.Is(err, codeauth.ErrForeignLogin) {
		t.Fatalf("Add = %v, want ErrForeignLogin", err)
	}
	if accts, _ := e.a.Store.Accounts(); len(accts) != 0 {
		t.Fatalf("saved %+v", accts)
	}
}

// A fresh install must switch on its own, as the README says; a choice the user made later must survive more adds.
func TestFirstAddTurnsAutoSwitchOn(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.a.Store.State(); !st.AutoSwitch {
		t.Fatal("auto-switch is off after the first account was added")
	}
	if err := e.a.Configure("autoswitch", "off"); err != nil {
		t.Fatal(err)
	}
	e.login(t, acctB, orgB, hour())
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.a.Store.State(); st.AutoSwitch {
		t.Fatal("adding a second account turned auto-switch back on")
	}
}

// What the user sets before there is an account counts too, and until then the setting shows what the first one brings.
func TestAutoSwitchChosenBeforeTheFirstAccount(t *testing.T) {
	for _, c := range []struct {
		before string // setting=value, or reset
		on     bool
	}{{"", true}, {"threshold=80", true}, {"autoswitch=off", false}, {"autoswitch=off autoswitch=on", true}, {"autoswitch=off threshold=80", false}, {"autoswitch=off reset", true}} {
		e := newEnv(t)
		for _, set := range strings.Fields(c.before) {
			name, value, _ := strings.Cut(set, "=")
			if name == "reset" {
				if err := e.a.ResetConfig(); err != nil {
					t.Fatal(err)
				}
				continue
			}
			e.set(t, name, value)
		}
		before := e.config(t).AutoSwitch
		e.login(t, acctA, orgA, hour())
		if _, err := e.a.Add(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s, err := e.a.Status(); err != nil || before != c.on || s.AutoSwitch != c.on || e.config(t).AutoSwitch != c.on {
			t.Errorf("%q: before %v, after %v, err %v, want %v", c.before, before, s.AutoSwitch, err, c.on)
		}
	}
	e := newSwitchEnv(t) // off since baton 0.3.0, which didn't note who had turned it off
	if e.config(t).AutoSwitch {
		t.Error("an update turned it on")
	}
}

// A window whose reset has passed shows 0%, as the switching logic counts it; labels round down; a row whose reads
// keep failing says how old its numbers are.
func TestListShowsResetWindowsAndStaleReads(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.a.Add(context.Background())
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	e.a.now = func() time.Time { return now }
	k := state.AccountKey{AccountUUID: acctA, OrgUUID: orgA}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{k: {
		FiveHour:  &state.Window{Pct: 98, ResetsAt: now.Add(-2 * time.Hour)},
		SevenDay:  &state.Window{Pct: 94.6, ResetsAt: now.Add(48 * time.Hour)},
		FetchedAt: now.Add(-45 * time.Minute),
		Err:       "GET /api/oauth/usage: HTTP 429",
	}})
	rows, err := e.a.List()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if got := MenuTitle(rows, "account"); got != "me 0%" {
		t.Errorf("title = %q", got)
	}
	if got := RowLabel(rows[0], e.a.clock()); got != "✓ me  5h 0% · 7d 94% (resets "+clockLabel(now.Add(48*time.Hour), now)+")  usage not updated in 45m" {
		t.Errorf("row = %q", got)
	}
}
