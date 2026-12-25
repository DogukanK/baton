package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/state"
)

// signInItem is the Keychain item Claude Code uses with dir as its config folder.
func signInItem(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return "Claude Code-credentials-" + hex.EncodeToString(sum[:])[:8]
}

// signs is Claude Code's own sign-in as account k: where it keeps the login, and what it was asked for.
func (e *switchEnv) signs(t *testing.T, k state.AccountKey, dir, email *string) func(string, string) error {
	return func(d, m string) error {
		*dir, *email = d, m
		e.kc.Set(signInItem(d), "tester", []byte(newLogin(k)))
		return os.WriteFile(filepath.Join(d, ".claude.json"), []byte(newAccount(k)), 0o600)
	}
}

func newLogin(k state.AccountKey) string {
	return `{"claudeAiOauth":{"accessToken":"at-new","refreshToken":"rt-new-` + k.AccountUUID + `","expiresAt":` + strconv.FormatInt(time.Now().Add(8*time.Hour).UnixMilli(), 10) + `}}`
}

func newAccount(k state.AccountKey) string {
	return `{"oauthAccount":{"accountUuid":"` + k.AccountUUID + `","organizationUuid":"` + k.OrgUUID + `","emailAddress":"new@x.com","organizationName":"Org"}}`
}

// savedToken is the refresh token baton has for k, or "".
func (e *switchEnv) savedToken(k state.AccountKey) string {
	c, _ := codeauth.Load(e.kc, k)
	return c.RefreshToken
}

// liveLogin is all that Claude Code uses.
func (e *switchEnv) liveLogin(t *testing.T) string {
	b, _ := e.kc.Get("Claude Code-credentials", "tester")
	return string(b) + readFile(t, filepath.Join(e.dir, ".claude.json"))
}

// gone checks that nothing of the sign-in in dir is left.
func (e *switchEnv) gone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); dir == "" || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder %q is still there: %v", dir, err)
	}
	if b, err := e.kc.Get(signInItem(dir), "tester"); err == nil {
		t.Errorf("the Keychain item is still there: %s", b)
	}
}

func signInEnv(t *testing.T) *switchEnv {
	t.Setenv("TMPDIR", t.TempDir())
	return newSwitchEnv(t)
}

func TestSignIn(t *testing.T) {
	e := signInEnv(t)
	accts, _ := e.a.Store.Accounts()
	accts[1].Unhealthy, accts[1].RefreshFailures = true, 3
	e.a.Store.SaveAccounts(accts)
	if err := e.a.SwitchCode(t.Context(), keyB); err == nil || err.Error() != "home needs to sign in again. Run baton login 2." {
		t.Fatalf("%v", err)
	}
	dir, email := "", ""
	live, before := e.liveLogin(t), e.state(t)
	in, err := e.a.SignIn(t.Context(), keyB, e.signs(t, keyB, &dir, &email))
	if err != nil || in.Key != keyB || email != "b@x.com" {
		t.Fatalf("in %v, email %q, err %v", in.Key, email, err)
	}
	e.gone(t, dir)
	if st := e.state(t); *st.ActiveCode != keyA || st.PendingDesktop != nil || !st.LastSwitch.Equal(before.LastSwitch) || e.liveLogin(t) != live {
		t.Errorf("Claude Code's login or the state changed: %+v", st)
	}
	accts, _ = e.a.Store.Accounts()
	if x := accts[1]; len(accts) != 2 || x.Unhealthy || x.RefreshFailures != 0 || x.Alias != "home" || x.Email != "new@x.com" || x.OrgName != "Org" {
		t.Errorf("%+v", accts)
	}
	if err := e.a.SwitchCode(t.Context(), keyB); err != nil {
		t.Fatal(err)
	}
	if got, err := codeauth.ReadLive(e.kc); err != nil || got.Key != keyB || got.Creds.RefreshToken != "rt-new-"+acctB {
		t.Errorf("%v with %s, err %v", got.Key, got.Creds.RefreshToken, err)
	}
}

// Claude Code gets the new login at once when it is on that account, also when it is logged out.
func TestSignInToTheAccountInUse(t *testing.T) {
	for name, before := range map[string]func(e *switchEnv){
		"on it":      func(e *switchEnv) {},
		"refreshed":  func(e *switchEnv) { e.login(t, acctA, orgA, hour()) },
		"logged out": func(e *switchEnv) { e.kc.Delete("Claude Code-credentials", "tester") },
		"refused by the server": func(e *switchEnv) {
			e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0,"accountUuid":"`+acctA+`","organizationUuid":"`+orgA+`"}}`))
		},
		"refused, no ids": func(e *switchEnv) {
			e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0}}`))
		},
		"no organization": func(e *switchEnv) {
			e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":{"accessToken":"x","refreshToken":"y","expiresAt":1,"accountUuid":"`+acctA+`"}}`))
		},
		"MCP logins only": func(e *switchEnv) {
			e.kc.Set("Claude Code-credentials", "tester", []byte(`{"mcpOAuth":{"x":1}}`))
			os.WriteFile(filepath.Join(e.dir, ".claude.json"), []byte(`{"theme":"dark"}`), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := signInEnv(t)
			before(e)
			old, _ := e.kc.Get("Claude Code-credentials", "tester")
			dir, email := "", ""
			if _, err := e.a.SignIn(t.Context(), keyA, e.signs(t, keyA, &dir, &email)); err != nil {
				t.Fatal(err)
			}
			if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyA || live.Creds.RefreshToken != "rt-new-"+acctA {
				t.Errorf("%v with %s, err %v", live.Key, live.Creds.RefreshToken, err)
			}
			if now, _ := e.kc.Get("Claude Code-credentials", "tester"); strings.Contains(string(old), "mcpOAuth") != strings.Contains(string(now), "mcpOAuth") {
				t.Errorf("the item's other logins: %s", now)
			}
		})
	}
}

// A Claude Code that has moved on, which baton hasn't seen yet, keeps its login.
func TestSignInWhileBatonIsBehind(t *testing.T) {
	e := signInEnv(t)
	e.login(t, acctB, orgB, hour())
	live := e.liveLogin(t)
	dir, email := "", ""
	if _, err := e.a.SignIn(t.Context(), keyA, e.signs(t, keyA, &dir, &email)); err != nil {
		t.Fatal(err)
	}
	if e.liveLogin(t) != live || e.savedToken(keyA) != "rt-new-"+acctA {
		t.Errorf("Claude Code has %s, saved is %s", e.liveLogin(t), e.savedToken(keyA))
	}
}

func TestSignInToAnotherAccount(t *testing.T) {
	e := signInEnv(t)
	keyC := state.AccountKey{AccountUUID: "c", OrgUUID: "c"}
	dir, email := "", ""
	in, err := e.a.SignIn(t.Context(), keyB, e.signs(t, keyC, &dir, &email))
	if err != nil || in.Key != keyC || in.Slot != 3 || e.savedToken(keyB) != "rt-B" || *e.state(t).ActiveCode != keyA {
		t.Errorf("in %+v, err %v, %s saved for the one asked for", in, err, e.savedToken(keyB))
	}
	if _, err := e.a.SignIn(t.Context(), state.AccountKey{AccountUUID: "x"}, nil); !errors.Is(err, errNotSaved) {
		t.Error(err)
	}
}

func TestSignInThatFails(t *testing.T) {
	stop := errors.New("exit status 1")
	for name, c := range map[string]struct {
		login func(e *switchEnv, dir string) error
		want  string // in the error; "" for none
	}{
		"stopped":  {func(e *switchEnv, dir string) error { return stop }, "exit status 1"},
		"no login": {func(e *switchEnv, dir string) error { return nil }, "couldn't find the new login"},
		"stopped half-way": {func(e *switchEnv, dir string) error {
			e.kc.Set(signInItem(dir), "tester", []byte(newLogin(keyB)))
			return stop
		}, "exit status 1"},
		"logged out": {func(e *switchEnv, dir string) error {
			return e.kc.Set(signInItem(dir), "tester", []byte(`{"claudeAiOauth":{}}`))
		}, "no refreshToken"},
		"another account's": {func(e *switchEnv, dir string) error {
			e.kc.Set(signInItem(dir), "tester", []byte(strings.Replace(newLogin(keyB), `{"accessToken"`, `{"accountUuid":"z","accessToken"`, 1)))
			return os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(newAccount(keyB)), 0o600)
		}, "different account"},
		"late error": {func(e *switchEnv, dir string) error {
			a, b := "", ""
			e.signs(t, keyB, &a, &b)(dir, "")
			return stop
		}, ""},
		"not in the Keychain": {func(e *switchEnv, dir string) error {
			os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(newLogin(keyB)), 0o600)
			return os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(newAccount(keyB)), 0o600)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := signInEnv(t)
			dir, live := "", e.liveLogin(t)
			_, err := e.a.SignIn(t.Context(), keyB, func(d, _ string) error { dir = d; return c.login(e, d) })
			token := "rt-new-" + acctB
			if c.want != "" {
				token = "rt-B"
			}
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) || e.savedToken(keyB) != token {
				t.Errorf("err %v, saved %s", err, e.savedToken(keyB))
			}
			if e.gone(t, dir); e.liveLogin(t) != live {
				t.Error("Claude Code's login changed")
			}
		})
	}
}

// What a baton that was killed left behind goes with the next sign-in, one that is under way stays.
func TestSignInCleansUp(t *testing.T) {
	e := signInEnv(t)
	left, now := filepath.Join(os.TempDir(), "baton-signin-1"), filepath.Join(os.TempDir(), "baton-signin-2")
	for _, d := range []string{left, now} {
		os.Mkdir(d, 0o700)
		e.kc.Set(signInItem(d), "tester", []byte(newLogin(keyB)))
	}
	old := time.Now().Add(-2 * signInMax)
	os.Chtimes(left, old, old)
	dir, email := "", ""
	if _, err := e.a.SignIn(t.Context(), keyB, e.signs(t, keyB, &dir, &email)); err != nil {
		t.Fatal(err)
	}
	e.gone(t, left)
	if _, err := e.kc.Get(signInItem(now), "tester"); err != nil {
		t.Error("took the one under way")
	}
	e.a.dropSignIns(0)
	e.gone(t, now)
}

// Claude Code moved to B and lost that login, and state.json still says A.
func TestSignInFollowsClaudeCode(t *testing.T) {
	e := signInEnv(t)
	e.login(t, acctB, orgB, hour())
	dir, email := "", ""
	if _, err := e.a.SignIn(t.Context(), keyB, e.signs(t, keyB, &dir, &email)); err != nil {
		t.Fatal(err)
	}
	if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyB || live.Creds.RefreshToken != "rt-new-"+acctB || *e.state(t).ActiveCode != keyB {
		t.Errorf("%v with %s, err %v", live.Key, live.Creds.RefreshToken, err)
	}
}

// A login in use that doesn't say whose it is, while the server doesn't answer, is never replaced.
func TestSignInLeavesAnUnknownLogin(t *testing.T) {
	e := signInEnv(t)
	e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":{"accessToken":"at-?","refreshToken":"rt-?","expiresAt":1}}`))
	live := e.liveLogin(t)
	dir, email := "", ""
	in, err := e.a.SignIn(t.Context(), keyA, e.signs(t, keyA, &dir, &email))
	if !errors.Is(err, codeauth.ErrNotGiven) || in.Key != keyA || e.savedToken(keyA) != "rt-new-"+acctA || e.liveLogin(t) != live {
		t.Errorf("err %v, saved %s, live %s", err, e.savedToken(keyA), e.liveLogin(t))
	}
}

// The folder's path names the Keychain item, so it stays until that is deleted.
func TestSignInCleanupThatFails(t *testing.T) {
	e := signInEnv(t)
	dir, email := "", ""
	login := e.signs(t, keyB, &dir, &email)
	kc := &noDelete{Keychain: e.kc, on: true}
	e.a.KC = kc
	if _, err := e.a.SignIn(t.Context(), keyB, login); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	kc.on = false
	e.a.dropSignIns(0)
	e.gone(t, dir)
}

type noDelete struct {
	keychain.Keychain
	on bool
}

func (k *noDelete) Delete(service, account string) error {
	if k.on {
		return errors.New("User interaction is not allowed.")
	}
	return k.Keychain.Delete(service, account)
}

func TestSignInEnv(t *testing.T) {
	got := codeauth.SignInEnv([]string{"A=1", "CLAUDE_CONFIG_DIR=/x", "CLAUDE_SECURESTORAGE_CONFIG_DIR=/y", "B=2"}, "/new")
	if !slices.Equal(got, []string{"A=1", "B=2", "CLAUDE_CONFIG_DIR=/new"}) {
		t.Error(got)
	}
}

// emptied is what Claude Code leaves of a login the server refuses.
const emptied = `{"claudeAiOauth":{"accessToken":"","refreshToken":"","expiresAt":0%s},"mcpOAuth":{"x":1}}`

func idsOf(k state.AccountKey) string {
	return `,"accountUuid":"` + k.AccountUUID + `","organizationUuid":"` + k.OrgUUID + `"`
}

// useEmptied makes the login in use one that the server refused.
func (e *switchEnv) useEmptied(ids string) {
	e.kc.Set("Claude Code-credentials", "tester", []byte(fmt.Sprintf(emptied, ids)))
}

// The login in use can stop working too: baton says so, and the other accounts go on. Its own copy of that login gets one
// try once Claude Code is elsewhere.
func TestLoginInUseStopsWorking(t *testing.T) {
	for name, ids := range map[string]string{"names its account": idsOf(keyA), "doesn't": ""} {
		t.Run(name, func(t *testing.T) {
			for _, works := range []bool{true, false} {
				e := signInEnv(t)
				api := &fakeAPI{usage: map[string]int{"at-B": 5, "at-B2": 5}, refresh: 400}
				api.serve(t, e)
				tick := func() []state.Account {
					e.skew += 10 * time.Minute
					if err := e.a.Tick(t.Context()); err != nil {
						t.Fatal(err)
					}
					accts, _ := e.a.Store.Accounts()
					return accts
				}
				codeauth.SaveTo(e.kc, keyA, oauth.Creds{AccessToken: "at-old", RefreshToken: "rt-old"})
				e.useEmptied(ids)
				var accts []state.Account
				for range unhealthyAfter + 1 {
					accts = tick()
				}
				if !accts[0].Unhealthy || accts[1].Unhealthy || !slices.Equal(e.notes, []string{"work needs to sign in again. Run baton login 1."}) {
					t.Errorf("%+v, said %q", accts, e.notes)
				}
				if err := e.a.CheckCode(keyA); err == nil || err.Error() != "work needs to sign in again. Run baton login 1." {
					t.Error(err)
				}
				if err := e.a.SwitchCode(t.Context(), keyB); err != nil {
					t.Fatal(err)
				}
				if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyB || e.savedToken(keyA) != "rt-old" || !strings.Contains(e.liveLogin(t), "mcpOAuth") {
					t.Errorf("on %v, err %v, saved for the other %q", live.Key, err, e.savedToken(keyA))
				}
				ticks := 3
				if works {
					api.set(func() { api.refresh = 200 })
					ticks = 1
				}
				calls := api.refreshCalls
				for range ticks {
					accts = tick()
				}
				if accts[0].Unhealthy == works || api.refreshCalls != calls+1 {
					t.Errorf("works %v: %+v after %d refreshes", works, accts[0], api.refreshCalls-calls)
				}
			}
		})
	}
}

// While the login in use is refused, the others' are still refreshed.
func TestRefreshWhileTheLoginInUseIsRefused(t *testing.T) {
	e := signInEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-B2": 5}, refresh: 200}
	api.serve(t, e)
	codeauth.SaveTo(e.kc, keyB, oauth.Creds{AccessToken: "at-B", RefreshToken: "rt-B"})
	e.useEmptied(idsOf(keyA))
	if err := e.a.Tick(t.Context()); err != nil || api.refreshCalls != 1 || e.savedToken(keyB) == "rt-B" {
		t.Errorf("err %v, %d refreshes, saved %s", err, api.refreshCalls, e.savedToken(keyB))
	}
}

// Claude Code was on an account state.json doesn't say when its login was refused.
func TestRefusedLoginOfAnotherAccount(t *testing.T) {
	keyC := state.AccountKey{AccountUUID: "c", OrgUUID: "c"}
	for name, on := range map[string]state.AccountKey{"saved": keyB, "not saved": keyC} {
		t.Run(name, func(t *testing.T) {
			e := signInEnv(t)
			codeauth.SaveTo(e.kc, keyA, oauth.Creds{AccessToken: "at-A", RefreshToken: "rt-A", ExpiresAt: hour().UnixMilli()})
			to := keyA
			if on == keyC {
				to = keyB
			}
			e.useEmptied(idsOf(on))
			if err := e.a.SwitchCode(t.Context(), to); err != nil {
				t.Fatal(err)
			}
			if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != to || *e.state(t).ActiveCode != to {
				t.Errorf("on %v, err %v", live.Key, err)
			}

			e.useEmptied(idsOf(on))
			dir, email := "", ""
			if on == keyC {
				on = to
			}
			if _, err := e.a.SignIn(t.Context(), on, e.signs(t, on, &dir, &email)); err != nil {
				t.Fatal(err)
			}
			if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != on || live.Creds.RefreshToken != "rt-new-"+on.AccountUUID {
				t.Errorf("on %v with %s, err %v", live.Key, live.Creds.RefreshToken, err)
			}
		})
	}
}

// ~/.claude/.credentials.json makes it unclear which login Claude Code uses, which matters only for the account in use.
func TestSignInWithAPlaintextLogin(t *testing.T) {
	for _, c := range []struct {
		file string
		k    state.AccountKey
		told bool
	}{
		{newLogin(keyA), keyA, true},
		{newLogin(keyA), keyB, false},
		{`{"mcpOAuth":{"x":1}}`, keyA, false},
	} {
		e := signInEnv(t)
		p := filepath.Join(os.Getenv("BATON_CLAUDE_HOME"), ".credentials.json")
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(c.file), 0o600)
		dir, email := "", ""
		_, err := e.a.SignIn(t.Context(), c.k, e.signs(t, c.k, &dir, &email))
		if errors.Is(err, codeauth.ErrNotGiven) != c.told || !c.told && err != nil || e.savedToken(c.k) != "rt-new-"+c.k.AccountUUID {
			t.Errorf("%s: err %v, saved %s", c.file[:12], err, e.savedToken(c.k))
		}
	}
}

// The daemon says which account it was, too.
func TestDaemonFollowsARefusedLogin(t *testing.T) {
	e := signInEnv(t)
	e.useEmptied(idsOf(keyB))
	for range unhealthyAfter {
		e.skew += 10 * time.Minute
		if err := e.a.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if *e.state(t).ActiveCode != keyB || !slices.Contains(e.notes, "home needs to sign in again. Run baton login 2.") {
		t.Errorf("on %v, said %q", *e.state(t).ActiveCode, e.notes)
	}
}

// ~/.claude.json can be behind, so it doesn't say whose a refused login without a name was.
func TestRefusedLoginWithAStaleClaudeJSON(t *testing.T) {
	e := signInEnv(t)
	e.pendingB(t)
	os.WriteFile(os.Getenv("BATON_CLAUDE_JSON"), []byte(newAccount(keyA)), 0o600)
	e.useEmptied("")
	e.notes = nil
	for range unhealthyAfter {
		e.skew += 10 * time.Minute
		if err := e.a.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if *e.state(t).ActiveCode != keyB || e.account(t, keyA).Unhealthy || !e.account(t, keyB).Unhealthy {
		t.Errorf("on %v, said %q", *e.state(t).ActiveCode, e.notes)
	}
	dir, email := "", ""
	if _, err := e.a.SignIn(t.Context(), keyB, e.signs(t, keyB, &dir, &email)); err != nil {
		t.Fatal(err)
	}
	if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyB {
		t.Errorf("on %v, err %v", live.Key, err)
	}
}

// A switch to the account whose login was refused can't work, and says what does.
func TestSwitchToTheRefusedLogin(t *testing.T) {
	for _, ids := range []string{idsOf(keyA), idsOf(state.AccountKey{AccountUUID: "c", OrgUUID: "c"}), ""} {
		e := signInEnv(t)
		e.useEmptied(ids)
		if err := e.a.SwitchCode(t.Context(), keyA); err == nil || err.Error() != "work needs to sign in again. Run baton login 1." {
			t.Errorf("%q: %v", ids, err)
		}
	}
}

// Claude Code was on an account baton doesn't have, and that is the one they sign in to.
func TestSignInToTheRefusedAccountThatIsNew(t *testing.T) {
	e := signInEnv(t)
	keyC := state.AccountKey{AccountUUID: "c", OrgUUID: "c"}
	e.useEmptied(idsOf(keyC))
	dir, email := "", ""
	if _, err := e.a.SignIn(t.Context(), keyA, e.signs(t, keyC, &dir, &email)); err != nil {
		t.Fatal(err)
	}
	if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyC {
		t.Errorf("on %v, err %v", live.Key, err)
	}
}

// Claude Code is logged out of B, which ~/.claude.json still says and state.json never knew.
func TestSignInToTheAccountInClaudeJSON(t *testing.T) {
	for name, out := range map[string]func(e *switchEnv){
		"logged out": func(e *switchEnv) { e.kc.Delete("Claude Code-credentials", "tester") },
		"refused":    func(e *switchEnv) { e.useEmptied("") },
	} {
		e := signInEnv(t)
		os.WriteFile(os.Getenv("BATON_CLAUDE_JSON"), []byte(newAccount(keyB)), 0o600)
		out(e)
		dir, email := "", ""
		if _, err := e.a.SignIn(t.Context(), keyB, e.signs(t, keyB, &dir, &email)); err != nil {
			t.Fatal(err)
		}
		if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyB {
			t.Errorf("%s: on %v, err %v", name, live.Key, err)
		}
	}
}
