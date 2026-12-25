package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// Claude Code on a Console API key holds no subscription login, so inactive accounts keep being refreshed.
func TestRefreshWorksWhileClaudeCodeUsesAnAPIKey(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{refresh: 200}
	api.serve(t, e)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", time.Now().Add(-time.Minute))))
	e.kc.Delete("Claude Code-credentials", "tester")
	e.kc.Set("Claude Code", "tester", []byte("sk-ant-api03-xyz"))
	if tok, err := e.a.freshToken(context.Background(), keyB, true); err != nil || tok != "at-B2" {
		t.Fatalf("token %q, err %v", tok, err)
	}
}

func (e *switchEnv) savedRT(t *testing.T, k state.AccountKey) string {
	t.Helper()
	c, err := codeauth.Load(e.kc, k)
	if err != nil {
		t.Fatal(err)
	}
	return c.RefreshToken
}

// swapBlob replaces Claude Code's Keychain credential; ids are left out unless withIDs.
func (e *switchEnv) swapBlob(token string, k state.AccountKey, withIDs bool) {
	creds := credsJSON(token, hour())
	if withIDs {
		creds = strings.TrimSuffix(creds, "}") + `,"accountUuid":"` + k.AccountUUID + `","organizationUuid":"` + k.OrgUUID + `"}`
	}
	e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":`+creds+`}`))
}

// After a switch A->B an older Claude Code process can write its old state back: ~/.claude.json (A again, while the
// Keychain holds B) or the whole Keychain item from its cache (A's login again, while ~/.claude.json says B). No
// saved login may end up holding another account's token, and baton must get going again by itself, with the daemon
// or with nothing but the next `baton switch`.
func TestStaleWriteBackNeverCostsALogin(t *testing.T) {
	for _, withIDs := range []bool{false, true} {
		for _, daemon := range []bool{false, true} {
			for name, c := range map[string]struct {
				writeBack func(e *switchEnv)
				on        state.AccountKey // where Claude Code really is afterwards
			}{
				"claude.json": {func(e *switchEnv) { e.swapBlob("B", keyB, withIDs); e.configBackToA(t) }, keyB},
				"keychain":    {func(e *switchEnv) { e.swapBlob("A", keyA, withIDs) }, keyA},
			} {
				t.Run(fmt.Sprintf("%s ids=%v daemon=%v", name, withIDs, daemon), func(t *testing.T) {
					e := newSwitchEnv(t)
					api := &fakeAPI{usage: map[string]int{"at-A": 20, "at-B": 30}, refresh: 200}
					api.serve(t, e)
					e.swapBlob("A", keyA, withIDs)
					if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
						t.Fatal(err)
					}
					c.writeBack(e)
					if daemon {
						for range 2 {
							if err := e.a.Tick(context.Background()); err != nil {
								t.Fatal(err)
							}
						}
						if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != c.on || *e.state(t).ActiveCode != c.on {
							t.Fatalf("live %v, err %v, ActiveCode %v; want %v", live.Key, err, e.state(t).ActiveCode, c.on)
						}
					}
					for _, to := range []state.AccountKey{keyA, keyB, keyA, keyB} {
						if err := e.a.SwitchCode(context.Background(), to); err != nil {
							t.Fatal(err)
						}
						if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != to || *e.state(t).ActiveCode != to {
							t.Fatalf("switch to %v: live %v, err %v", to, live.Key, err)
						}
						if a, b := e.savedRT(t, keyA), e.savedRT(t, keyB); a != "rt-A" || b != "rt-B" {
							t.Fatalf("saved A %s, B %s", a, b)
						}
					}
					if api.refreshCalls != 0 {
						t.Errorf("refreshed %d times", api.refreshCalls)
					}
				})
			}
		}
	}
}

// Claude Code refreshed B's token, so it is none baton saved, and an old process put A back in ~/.claude.json. The
// server says whose the token is, so it is saved as B's and A's login stays.
func TestRefreshedLoginWithoutIDsIsNotFiledUnderAStaleAccount(t *testing.T) {
	for _, daemon := range []bool{false, true} {
		t.Run(fmt.Sprintf("daemon=%v", daemon), func(t *testing.T) {
			e := newSwitchEnv(t)
			(&fakeAPI{usage: map[string]int{"at-A": 20, "at-B9": 30}, owner: map[string]state.AccountKey{"at-B9": keyB}, refresh: 200}).serve(t, e)
			e.swapBlob("A", keyA, false)
			if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
				t.Fatal(err)
			}
			e.swapBlob("B9", keyB, false)
			e.configBackToA(t)
			if daemon {
				e.a.Tick(context.Background())
				e.a.Tick(context.Background())
				if e.configAcct() != acctB || *e.state(t).ActiveCode != keyB {
					t.Fatalf("~/.claude.json %s, ActiveCode %v", e.configAcct(), e.state(t).ActiveCode)
				}
			}
			if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
				t.Fatal(err)
			}
			if a, b := e.savedRT(t, keyA), e.savedRT(t, keyB); a != "rt-A" || b != "rt-B9" || e.configAcct() != acctA {
				t.Fatalf("saved A %s, B %s, ~/.claude.json %s", a, b, e.configAcct())
			}
		})
	}
}

// learnLogin asks once per token, never replaces a newer saved login, and saves nothing for an unknown account.
func TestLearnLoginLimits(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{owner: map[string]state.AccountKey{"at-old": keyB, "at-X": {AccountUUID: "acct-x", OrgUUID: "org-x"}}}
	api.serve(t, e)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", hour().Add(time.Hour))))
	n := len(e.kc.Keys())
	for _, tok := range []string{"old", "X"} {
		e.swapBlob(tok, keyA, false)
		for range 3 {
			e.a.learnLogin(context.Background(), false)
		}
		if api.profileCalls != 1 {
			t.Errorf("%s: asked %d times", tok, api.profileCalls)
		}
		api.profileCalls = 0
	}
	if e.savedRT(t, keyB) != "rt-B" || len(e.kc.Keys()) != n {
		t.Fatalf("saved B %s, items %v", e.savedRT(t, keyB), e.kc.Keys())
	}
}

// Two requests for the same login at once: the one that fails last must not erase the answer the other got.
func TestAFailedRequestKeepsTheOwner(t *testing.T) {
	e := newSwitchEnv(t)
	x := state.AccountKey{AccountUUID: "acct-x", OrgUUID: "org-x"}
	c, _ := codeauthCreds(credsJSON("X", time.Now().Add(time.Hour)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.a.mu.Lock()
		e.a.learned = learnedLogin{token: c.RefreshToken, owner: x}
		e.a.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	e.a.Client.HTTP, e.a.Client.APIBase = srv.Client(), srv.URL
	if got := e.a.askOwner(context.Background(), c, true); got != x || e.a.owner(c) != x {
		t.Fatalf("owner %v, then %v", got, e.a.owner(c))
	}
}

// slowProfile makes the profile endpoint run during once per request, before it answers with k.
func (e *switchEnv) slowProfile(t *testing.T, k state.AccountKey, during func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if during != nil {
			during()
		}
		w.Write([]byte(`{"account":{"uuid":"` + k.AccountUUID + `","email":"me@x.com"},"organization":{"uuid":"` + k.OrgUUID + `"}}`))
	}))
	t.Cleanup(srv.Close)
	e.a.Client.HTTP, e.a.Client.APIBase, e.a.Client.TokenURL = srv.Client(), srv.URL, srv.URL
}

// A switch that lands while add waits for the profile must not mix the two accounts.
func TestAddRefusesALoginThatChangedMeanwhile(t *testing.T) {
	e := newSwitchEnv(t)
	e.slowProfile(t, keyA, func() {
		if codeauth.Swap(e.kc, keyA, keyB, e.account(t, keyB).OAuthAccount) != nil {
			t.Error("switch failed")
		}
		e.a.updateState(func(s *state.State) { s.ActiveCode = &keyB })
	})
	if _, err := e.a.Add(context.Background()); !errors.Is(err, errLoginChanged) {
		t.Fatalf("err = %v, want errLoginChanged", err)
	}
	if got := e.account(t, keyA).OAuthAccount["accountUuid"]; got != acctA {
		t.Errorf("A's oauthAccount names %v", got)
	}
	if *e.state(t).ActiveCode != keyB {
		t.Error("ActiveCode moved off B")
	}
	e.slowProfile(t, keyB, nil)
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Errorf("switch back to A: %v", err)
	}
}

// Logging in again and running baton add is what baton tells the user to do, so it must clear the mark by itself.
func TestAddClearsNeedsSignIn(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.update(keyB, func(x *state.Account, _ []state.Account) error {
		x.Unhealthy, x.RefreshFailures = true, unhealthyAfter
		return nil
	})
	e.login(t, acctB, orgB, hour())
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if x := e.account(t, keyB); x.Unhealthy || x.RefreshFailures != 0 {
		t.Fatalf("still needs sign-in: %+v", x)
	}
}

// Run with -race: the menu's add runs next to the daemon's tick, and both repair ~/.claude.json.
func TestAddAndFollowLiveShareTheRepairSafely(t *testing.T) {
	e := newSwitchEnv(t)
	e.staleClaudeJSON(t, "acct-x", "org-x") // stays mismatched, so every call goes through fixClaudeJSON
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 20 {
			e.a.followLive()
			e.a.updateState(func(*state.State) { e.a.lastLoginErr = "" }) // so the next repair writes it again
		}
	})
	for range 20 {
		e.a.Add(context.Background())
	}
	wg.Wait()
}

// baton dies, or can't write state.json, right after Claude Code moved. The next tick, or the next switch by hand,
// must remember the switch: its time (late limit reports, cooldown, a waiting --resume hook) and Desktop.
func TestCutOffSwitchIsRemembered(t *testing.T) {
	for name, next := range map[string]func(e *switchEnv) error{
		"daemon": func(e *switchEnv) error { e.a.followLive(); return nil },
		"switch": func(e *switchEnv) error { return e.a.SwitchCode(context.Background(), keyB) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			before := time.Now()
			var cutOff state.State
			e.a.swap = func(kc keychain.Keychain, from, to state.AccountKey, acct map[string]any) error {
				cutOff = e.state(t)
				return codeauth.Swap(kc, from, to, acct)
			}
			if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
				t.Fatal(err)
			}
			if err := e.a.Store.SaveState(cutOff); err != nil { // as if nothing after the swap had run
				t.Fatal(err)
			}
			if err := next(e); err != nil {
				t.Fatal(err)
			}
			st := e.state(t)
			if *st.ActiveCode != keyB || st.LastSwitch.Before(before) || st.Switching != nil {
				t.Fatalf("state = %+v", st)
			}
			if st.PendingDesktop == nil || *st.PendingDesktop != keyB || !st.PendingManual {
				t.Fatalf("Desktop doesn't follow: %+v", st)
			}
		})
	}
}

// A switch that failed is over at once, daemon or not, and a /login by hand is no switch: neither sets LastSwitch.
func TestFailedSwitchLeavesNoTrace(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.swap = func(keychain.Keychain, state.AccountKey, state.AccountKey, map[string]any) error {
		return errors.New("refused")
	}
	if err := e.a.SwitchCode(context.Background(), keyB); err == nil {
		t.Fatal("no error")
	}
	if st := e.state(t); st.Switching != nil || *st.ActiveCode != keyA {
		t.Fatalf("state = %+v", st)
	}
	e.login(t, acctB, orgB, hour())
	e.a.followLive()
	if st := e.state(t); *st.ActiveCode != keyB || !st.LastSwitch.IsZero() || st.PendingDesktop != nil {
		t.Fatalf("state = %+v", st)
	}
}

// The server says Claude Code's login is an account baton doesn't manage, while ~/.claude.json names A again: the
// switch is refused, and no saved login is touched.
func TestSwitchRefusesALoginTheServerSaysIsSomeoneElses(t *testing.T) {
	for _, auto := range []bool{false, true} {
		for _, ticks := range []int{0, 3} {
			t.Run(fmt.Sprintf("auto=%v ticks=%d", auto, ticks), func(t *testing.T) {
				e := newSwitchEnv(t)
				x := state.AccountKey{AccountUUID: "acct-x", OrgUUID: "org-x"}
				api := &fakeAPI{usage: map[string]int{"at-X": 10, "at-B": 10}, owner: map[string]state.AccountKey{"at-X": x}, refresh: 200}
				api.serve(t, e)
				savedA := e.savedLogin(t, "A", keyA)
				e.swapBlob("X", x, false)
				for range ticks {
					e.a.Tick(context.Background())
				}
				var from *autoFrom
				if auto {
					e.autoSwitch(t)
					from = &autoFrom{code: keyA, lastSwitch: e.state(t).LastSwitch}
				}
				err := e.a.switchCode(context.Background(), keyB, from, false)
				if !errors.Is(err, codeauth.ErrForeignLogin) || !strings.Contains(err.Error(), "/login") {
					t.Errorf("err = %v", err)
				}
				if a, b := e.savedRT(t, keyA), e.savedRT(t, keyB); a != savedA || b != "rt-B" {
					t.Errorf("saved A %s, B %s", a, b)
				}
				if c, _ := codeauth.UnknownLogin(e.kc); c.RefreshToken != "rt-X" || e.configAcct() != acctA {
					t.Errorf("Claude Code's login changed: %s, ~/.claude.json %s", c.RefreshToken, e.configAcct())
				}
				if api.profileCalls != 1 || e.state(t).Switching != nil {
					t.Errorf("asked %d times, state %+v", api.profileCalls, e.state(t))
				}
			})
		}
	}
}

// savedLogin saves a login without ids for k and returns its refresh token.
func (e *switchEnv) savedLogin(t *testing.T, token string, k state.AccountKey) string {
	t.Helper()
	if err := e.kc.Set("baton", k.AccountUUID+":"+k.OrgUUID+":code", []byte(credsJSON(token, hour()))); err != nil {
		t.Fatal(err)
	}
	return e.savedRT(t, k)
}

// lockedKeychain refuses the next n writes to baton's own items.
type lockedKeychain struct {
	keychain.Keychain
	n int
}

func (k *lockedKeychain) Set(service, account string, b []byte) error {
	if service == "baton" && k.n > 0 {
		k.n--
		return errors.New("keychain locked")
	}
	return k.Keychain.Set(service, account, b)
}

// One refused Keychain write must not make baton forget whose the login is. The answer is kept and the save retried.
func TestLearnedLoginSurvivesAFailedSave(t *testing.T) {
	for _, ticks := range []int{0, 1, 4} {
		t.Run(fmt.Sprintf("ticks=%d", ticks), func(t *testing.T) {
			e := newSwitchEnv(t)
			api := &fakeAPI{usage: map[string]int{"at-A": 20, "at-B9": 30}, owner: map[string]state.AccountKey{"at-B9": keyB}, refresh: 200}
			api.serve(t, e)
			e.swapBlob("A", keyA, false)
			if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
				t.Fatal(err)
			}
			e.swapBlob("B9", keyB, false)
			e.configBackToA(t)
			e.a.KC = &lockedKeychain{e.kc, 1}
			api.profileCalls = 0
			for range ticks {
				e.a.Tick(context.Background())
			}
			for _, to := range []state.AccountKey{keyB, keyA} {
				if err := e.a.SwitchCode(context.Background(), to); err != nil {
					t.Fatal(err)
				}
				if a, b := e.savedRT(t, keyA), e.savedRT(t, keyB); a != "rt-A" || (to == keyA && b != "rt-B9") || e.configAcct() != to.AccountUUID {
					t.Fatalf("saved A %s, B %s, ~/.claude.json %s", a, b, e.configAcct())
				}
			}
			if api.profileCalls != 1 || api.refreshCalls != 0 {
				t.Errorf("asked %d times, refreshed %d times", api.profileCalls, api.refreshCalls)
			}
		})
	}
}

// Claude Code put back a B login older than the one baton saved, next to a ~/.claude.json that names A. Neither A's
// login nor B's newer one may be replaced by it.
func TestOldLoginPutBackNeverReplacesTheNewerSavedOne(t *testing.T) {
	for _, pending := range []bool{false, true} { // the newer one is saved, or still waits for the Keychain
		t.Run(fmt.Sprintf("pending=%v", pending), func(t *testing.T) {
			e := newSwitchEnv(t)
			(&fakeAPI{owner: map[string]state.AccountKey{"at-old": keyB}}).serve(t, e)
			e.savedLogin(t, "A", keyA)
			newer := []byte(credsJSON("new", hour().Add(time.Hour)))
			if pending {
				tmp := keychain.NewFake()
				tmp.Set("baton", acctB+":"+orgB+":code", newer)
				c, err := codeauth.Load(tmp, keyB)
				if err != nil {
					t.Fatal(err)
				}
				e.a.unsaved = map[state.AccountKey]oauth.Creds{keyB: c}
				markUnsaved(keyB)
			} else {
				e.kc.Set("baton", acctB+":"+orgB+":code", newer)
			}
			e.swapBlob("old", keyB, false)
			if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
				t.Fatal(err)
			}
			if a, b := e.savedRT(t, keyA), e.savedRT(t, keyB); a != "rt-A" || b != "rt-new" {
				t.Fatalf("saved A %s, B %s", a, b)
			}
			if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyA || live.Creds.RefreshToken != "rt-A" {
				t.Fatalf("live %v, err %v", live.Key, err)
			}
		})
	}
}

// Without an answer the ticks back off, and keep to Retry-After. A switch asks anyway unless the server said when.
func TestLearnLoginBacksOff(t *testing.T) {
	ask := func(t *testing.T, retryAfter string) (e *switchEnv, calls *int, now *time.Time) {
		e = newSwitchEnv(t)
		calls = new(int)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*calls++
			if retryAfter == "" {
				w.WriteHeader(500)
				return
			}
			w.Header().Set("Retry-After", retryAfter)
			w.WriteHeader(429)
		}))
		t.Cleanup(srv.Close)
		e.a.Client.HTTP, e.a.Client.APIBase, e.a.Client.TokenURL = srv.Client(), srv.URL, srv.URL
		n := time.Now()
		now = &n
		e.a.now = func() time.Time { return *now }
		e.swapBlob("A7", keyA, false)
		return e, calls, now
	}
	t.Run("failing", func(t *testing.T) {
		e, calls, now := ask(t, "")
		for range 11 { // minutes 0 to 10: asked at 0, 2 and 6
			e.a.learnLogin(context.Background(), false)
			*now = now.Add(time.Minute)
		}
		if *calls != 3 {
			t.Errorf("asked %d times in 10 minutes", *calls)
		}
		e.a.learnLogin(context.Background(), true)
		if *calls != 4 {
			t.Error("a switch didn't ask")
		}
		e.swapBlob("A8", keyA, false)
		e.a.learnLogin(context.Background(), false)
		if *calls != 5 {
			t.Error("a new token waited for the old one's backoff")
		}
	})
	t.Run("rate limited", func(t *testing.T) {
		e, calls, now := ask(t, "600")
		for range 10 {
			e.a.learnLogin(context.Background(), false)
			e.a.learnLogin(context.Background(), true)
			*now = now.Add(time.Minute)
		}
		if *calls != 1 {
			t.Errorf("asked %d times before Retry-After", *calls)
		}
		e.a.learnLogin(context.Background(), false)
		if *calls != 2 {
			t.Error("not asked again after Retry-After")
		}
	})
}

// A switch that never started (Claude Code is logged out) is forgotten, so a later /login to that account is not it.
func TestLoginAfterAFailedSwitchIsNoSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	e.kc.Delete("Claude Code-credentials", "tester")
	if err := e.a.SwitchCode(context.Background(), keyB); err == nil {
		t.Fatal("switched while logged out")
	}
	if st := e.state(t); st.Switching != nil {
		t.Fatalf("still switching: %+v", st.Switching)
	}
	e.login(t, acctB, orgB, hour())
	e.a.followLive()
	if st := e.state(t); *st.ActiveCode != keyB || !st.LastSwitch.IsZero() || st.PendingDesktop != nil {
		t.Fatalf("state = %+v", st)
	}
}

// A switch refused because an earlier one is still unfinished doesn't take that one's place in state.json.
func TestRefusedSwitchKeepsTheUnfinishedOne(t *testing.T) {
	e := newSwitchEnv(t)
	at := time.Now().Add(-time.Minute).Round(0)
	e.a.updateState(func(s *state.State) { s.Switching = &state.Switching{To: keyA, At: at} })
	// Claude Code's login matches neither side of the journal
	os.WriteFile(filepath.Join(paths.Home(), "swap-journal.json"),
		[]byte(`{"from":"acct-x:org-x","to":"acct-y:org-y","toAccount":{}}`), 0o600)
	for _, to := range []state.AccountKey{keyB, keyA} { // A: where baton's state already is, which says nothing now
		if err := e.a.SwitchCode(context.Background(), to); !errors.Is(err, errSwapped) {
			t.Fatalf("err = %v", err)
		}
	}
	e.autoSwitch(t)
	if err := e.a.switchCode(context.Background(), keyB, &autoFrom{code: keyA}, false); !errors.Is(err, errSwapped) {
		t.Fatalf("auto-switch: %v", err)
	}
	if sw := e.state(t).Switching; sw == nil || sw.To != keyA || !sw.At.Equal(at) {
		t.Fatalf("switching = %+v", sw)
	}
}

// baton add says which account Claude Code is on, so a switch noted before it is over.
func TestAddDropsAnOldSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	e.slowProfile(t, keyB, nil)
	e.login(t, acctB, orgB, hour())
	e.a.updateState(func(s *state.State) { s.Switching = &state.Switching{To: keyB, At: time.Now()} })
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); st.Switching != nil || !st.LastSwitch.IsZero() {
		t.Fatalf("state = %+v", st)
	}
}

// baton switch starts from the account the Keychain login belongs to at once, not a daemon tick later: with ~/.claude.json
// and baton's state behind on A, the best target would otherwise be the account Claude Code is on already.
func TestCommandsFollowAStaleClaudeJSONAtOnce(t *testing.T) {
	e := newSwitchEnv(t)
	e.staleClaudeJSON(t, acctB, orgB)
	if s, err := e.a.Status(); err != nil || s.ActiveCode != "b@x.com" || s.Accounts[0].Active || !s.Accounts[1].Active {
		t.Fatalf("status = %+v %v", s, err)
	}
	if *e.state(t).ActiveCode != keyA || e.configAcct() != acctA {
		t.Fatal("status changed something")
	}
	e.a.FollowCodeLogin(context.Background())
	if st := e.state(t); *st.ActiveCode != keyB || e.configAcct() != acctB {
		t.Fatalf("state %+v, ~/.claude.json on %s", st, e.configAcct())
	}
	if err := e.a.CheckCode(keyB); err != nil {
		t.Fatal(err)
	}
	if err := e.a.CheckCode(keyA); !errors.Is(err, codeauth.ErrForeignLogin) {
		t.Fatalf("CheckCode(A) = %v", err)
	}
}

func TestStatusSaysWhenClaudeCodeIsOnNoSavedAccount(t *testing.T) {
	e := newSwitchEnv(t)
	e.login(t, "acct-x", "org-x", hour())
	if s, err := e.a.Status(); err != nil || s.ActiveCode != "" || !strings.Contains(s.CodeNote, "isn't saved") || s.Accounts[0].Active {
		t.Fatalf("another account: %+v %v", s, err)
	}
	e.kc.Delete("Claude Code-credentials", "tester")
	if s, err := e.a.Status(); err != nil || s.ActiveCode != "" || !strings.Contains(s.CodeNote, "isn't logged in") {
		t.Fatalf("logged out: %+v %v", s, err)
	}
	if err := e.a.CheckCode(keyA); err != errLoggedOut {
		t.Fatalf("CheckCode = %v", err)
	}
}

// The import and the doctor go by the server's answer too: B's refreshed login, with ~/.claude.json behind on A, is not
// "already in baton" as A, not recorded as A, and not fine.
func TestImportAndDoctorAskWhoseTheLoginIs(t *testing.T) {
	stale := func(t *testing.T) *switchEnv {
		e := newSwitchEnv(t)
		(&fakeAPI{usage: map[string]int{"at-B9": 10}, owner: map[string]state.AccountKey{"at-B9": keyB}}).serve(t, e)
		e.savedLogin(t, "A", keyA)
		e.swapBlob("B9", keyB, false)
		return e
	}
	login := func(e *switchEnv) (c doctor.Check) {
		for _, c = range doctor.Run(e.a.DoctorEnv()) {
			if c.Name == "Claude Code login" {
				break
			}
		}
		return c
	}
	e := stale(t)
	e.a.AskLogin(context.Background())
	if c := login(e); !c.Warn {
		t.Errorf("doctor: %+v", c)
	}
	if e.savedRT(t, keyB) != "rt-B" || e.configAcct() != acctA {
		t.Error("the doctor changed something")
	}

	e = stale(t)
	if x, ok := e.a.newerInBaton(context.Background()); ok && x.Key != keyB {
		t.Errorf("already in baton as %+v", x.Key)
	}
	e = stale(t)
	if err := e.a.syncActiveCode(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.ActiveCode != keyB || e.configAcct() != acctB || e.savedRT(t, keyB) != "rt-B9" {
		t.Errorf("after the import: %+v, ~/.claude.json on %s", st.ActiveCode, e.configAcct())
	}
}

// tokenServer refreshes the logins in alive ("X" for rt-X) into X+ and rejects the others; with status set it answers
// that instead. Usage and profile requests fail.
type tokenServer struct {
	mu     sync.Mutex
	alive  map[string]bool
	status int
	asked  []string // the logins it was asked to refresh
}

func (s *tokenServer) serve(t *testing.T, e *switchEnv) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.WriteHeader(500)
			return
		}
		var q struct {
			RT string `json:"refresh_token"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		name := strings.TrimPrefix(q.RT, "rt-")
		s.asked = append(s.asked, name)
		switch {
		case s.status != 0:
			w.WriteHeader(s.status)
		case !s.alive[name]:
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"invalid_grant"}`))
		default:
			delete(s.alive, name)
			s.alive[name+"+"] = true
			fmt.Fprintf(w, `{"access_token":"at-%s+","expires_in":28800,"refresh_token":"rt-%s+"}`, name, name)
		}
	}))
	t.Cleanup(srv.Close)
	e.a.Client.HTTP, e.a.Client.APIBase, e.a.Client.TokenURL = srv.Client(), srv.URL, srv.URL
}

func (e *switchEnv) spares(t *testing.T, k state.AccountKey) (names []string) {
	t.Helper()
	cs, err := codeauth.Spares(e.kc, k)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		names = append(names, strings.TrimPrefix(c.RefreshToken, "rt-"))
	}
	return names
}

func (e *switchEnv) liveRT(t *testing.T) string {
	t.Helper()
	live, err := codeauth.ReadLive(e.kc)
	if err != nil {
		t.Fatal(err)
	}
	return live.Creds.RefreshToken
}

// baton refreshed B while the Mac's clock was ahead, so B's saved login claims to be newer than the one Claude Code got
// for B since. Switching away and back must end on the login that works, however far ahead the saved time still is, and
// whether the daemon polls in between or not.
func TestLoginSavedWhileTheClockWasAhead(t *testing.T) {
	for _, ids := range []bool{true, false} {
		for name, left := range map[string]time.Duration{"right after": 32 * time.Hour, "8 hours later": 24 * time.Hour, "clock 3 hours ahead": 11 * time.Hour} {
			for _, polled := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s ids=%v polled=%v", name, ids, polled), func(t *testing.T) {
					e := newSwitchEnv(t)
					api := &tokenServer{alive: map[string]bool{"B9": true}}
					api.serve(t, e)
					e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", time.Now().Add(left))))
					if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
						t.Fatal(err)
					}
					e.swapBlob("B9", keyB, ids)
					e.a.Tick(context.Background())
					if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
						t.Fatal(err)
					}
					if polled {
						e.skew += usageEvery
						e.a.Tick(context.Background())
						if got, spares := e.savedRT(t, keyB), e.spares(t, keyB); got != "rt-B9+" || len(spares) != 0 {
							t.Fatalf("saved %s, spares %q after a poll", got, spares)
						}
					}
					if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
						t.Fatal(err)
					}
					if got := e.liveRT(t); got != "rt-B9+" {
						t.Fatalf("Claude Code got %s, want the login that works; the server saw %q", got, api.asked)
					}
				})
			}
		}
	}
}

// Two logins and no way to tell which works yet: both stay.
func TestSparesStayUntilOneWorks(t *testing.T) {
	setup := func(t *testing.T, api *tokenServer) *switchEnv {
		e := newSwitchEnv(t)
		api.serve(t, e)
		e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("new", hour().Add(time.Hour))))
		old, _ := codeauthCreds(credsJSON("old", hour()))
		for range 2 { // the same login twice is one spare
			if err := codeauth.Keep(e.kc, keyB, old); err != nil {
				t.Fatal(err)
			}
		}
		if got := e.spares(t, keyB); e.savedRT(t, keyB) != "rt-new" || !slices.Equal(got, []string{"old"}) {
			t.Fatalf("spares %q", got)
		}
		return e
	}
	t.Run("the server fails", func(t *testing.T) {
		e := setup(t, &tokenServer{status: 500})
		if err := e.a.SwitchCode(context.Background(), keyB); err != nil { // offline, a switch still goes ahead
			t.Fatal(err)
		}
		if got := e.spares(t, keyB); e.liveRT(t) != "rt-new" || !slices.Equal(got, []string{"old"}) {
			t.Fatalf("live %s, spares %q", e.liveRT(t), got)
		}
		// that says nothing about the saved login, which must not look broken in the meantime
		e = setup(t, &tokenServer{status: 500})
		if tok, err := e.a.freshToken(context.Background(), keyB, true); tok != "at-new" || err != nil {
			t.Fatalf("%q %v", tok, err)
		}
	})
	t.Run("the server rejects all", func(t *testing.T) {
		e := setup(t, &tokenServer{})
		if _, err := e.a.freshToken(context.Background(), keyB, true); !errors.Is(err, oauth.ErrRefreshDead) {
			t.Fatal(err)
		}
		if got := e.spares(t, keyB); e.savedRT(t, keyB) != "rt-new" || !slices.Equal(got, []string{"old"}) {
			t.Fatalf("saved %s, spares %q", e.savedRT(t, keyB), got)
		}
	})
	t.Run("the saved one works", func(t *testing.T) {
		api := &tokenServer{alive: map[string]bool{"new": true, "old": true}}
		e := setup(t, api)
		if tok, err := e.a.freshToken(context.Background(), keyB, true); tok != "at-new+" || err != nil {
			t.Fatalf("%q %v", tok, err)
		}
		if got := e.spares(t, keyB); len(got) != 0 || e.savedRT(t, keyB) != "rt-new+" || !slices.Equal(api.asked, []string{"new"}) {
			t.Fatalf("saved %s, spares %q, asked %q", e.savedRT(t, keyB), got, api.asked)
		}
		if _, err := e.a.freshToken(context.Background(), keyB, true); err != nil || len(api.asked) != 1 {
			t.Fatalf("refreshed again: %q %v", api.asked, err)
		}
	})
	t.Run("the working one can't be saved", func(t *testing.T) {
		api := &tokenServer{alive: map[string]bool{"old": true}}
		e := setup(t, api)
		kc := &flakyKC{Fake: e.kc}
		kc.fails.Store(1)
		e.a.KC = kc
		if tok, err := e.a.freshToken(context.Background(), keyB, true); tok != "at-old+" || err != nil {
			t.Fatalf("%q %v", tok, err)
		}
		if tok, err := e.a.freshToken(context.Background(), keyB, true); err != nil || tok != "at-old++" || e.savedRT(t, keyB) != "rt-old++" || len(e.spares(t, keyB)) != 0 {
			t.Fatalf("%q %v, saved %s, spares %q", tok, err, e.savedRT(t, keyB), e.spares(t, keyB))
		}
	})
	t.Run("Claude Code holds one", func(t *testing.T) { // refreshing it would log Claude Code out
		api := &tokenServer{alive: map[string]bool{"old": true}}
		e := setup(t, api)
		e.swapBlob("old", keyB, false)
		if _, err := e.a.freshToken(context.Background(), keyB, true); err != nil || len(api.asked) != 0 {
			t.Fatalf("asked %q, %v", api.asked, err)
		}
	})
}

// A refresh made with the right clock that couldn't be saved is the only working login; the saved one is dated ahead.
func TestUnsavedLoginBeatsOneDatedAhead(t *testing.T) {
	e := newSwitchEnv(t)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("ahead", time.Now().Add(32*time.Hour))))
	e.pending(t, keyB, "B2", hour())
	if err := e.a.saveUnsaved(keyB); err != nil {
		t.Fatal(err)
	}
	if got := e.spares(t, keyB); e.savedRT(t, keyB) != "rt-B2" || !slices.Equal(got, []string{"ahead"}) {
		t.Fatalf("saved %s, spares %q", e.savedRT(t, keyB), got)
	}
}

// baton add saves the login the user is on, but doesn't throw away a saved one that says it is newer. Removing the
// account deletes both.
func TestAddKeepsANewerSavedLogin(t *testing.T) {
	e := newSwitchEnv(t)
	e.kc.Set("baton", acctA+":"+orgA+":code", []byte(credsJSON("newer", hour().Add(time.Hour))))
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.spares(t, keyA); e.savedRT(t, keyA) != "rt-"+acctA || !slices.Equal(got, []string{"newer"}) {
		t.Fatalf("saved %s, spares %q", e.savedRT(t, keyA), got)
	}
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.ActiveDesktop = &keyB, &keyB })
	if err := e.a.Remove("work"); err != nil {
		t.Fatal(err)
	}
	if ks := e.kc.Keys(); slices.ContainsFunc(ks, func(k [2]string) bool { return strings.HasPrefix(k[1], acctA) }) {
		t.Fatalf("left in the Keychain: %v", ks)
	}
}

// failBlobKC can't write Claude Code's own credential; baton's items are fine.
type failBlobKC struct{ *keychain.Fake }

func (k failBlobKC) Set(service, account string, data []byte) error {
	if service != "baton" {
		return errors.New("keychain write failed")
	}
	return k.Fake.Set(service, account, data)
}

// Claude Code's login names no account and looks older than the saved one, so a switch keeps it as a spare. When that
// switch fails before anything moved, the next one must not call it interrupted.
func TestFailedSwitchWithASpareCanBeRepeated(t *testing.T) {
	e := newSwitchEnv(t)
	e.kc.Set("baton", acctA+":"+orgA+":code", []byte(credsJSON("newer", hour().Add(time.Hour))))
	e.a.KC = failBlobKC{e.kc}
	if err := e.a.SwitchCode(context.Background(), keyB); err == nil || errors.Is(err, codeauth.ErrSwapInterrupted) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	if _, unfinished := codeauth.SwapTarget(); unfinished || !slices.Equal(e.spares(t, keyA), []string{acctA}) {
		t.Fatalf("unfinished %v, spares %q", unfinished, e.spares(t, keyA))
	}
	e.a.KC = e.kc
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil || e.liveRT(t) != "rt-B" {
		t.Fatalf("Claude Code has %s, %v", e.liveRT(t), err)
	}
}

// The refreshed login baton couldn't save is the only one that works, but the saved one claims a later expiry: a switch
// asks the server before it installs either.
func TestSwitchChecksAnUnsavedLogin(t *testing.T) {
	e := newSwitchEnv(t)
	api := &tokenServer{alive: map[string]bool{"B2": true}}
	api.serve(t, e)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("rotated", time.Now().Add(11*time.Hour))))
	e.pending(t, keyB, "B2", time.Now().Add(8*time.Hour))
	markUnsaved(keyB)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if got := e.spares(t, keyB); e.liveRT(t) != "rt-B2+" || len(got) != 0 || !slices.Equal(api.asked, []string{"rotated", "B2"}) {
		t.Fatalf("Claude Code has %s, spares %q, asked %q", e.liveRT(t), got, api.asked)
	}
}

// An account removed while its refreshed login was unsaved doesn't get that login back from a click in the old menu.
func TestSwitchToARemovedAccountSavesNothing(t *testing.T) {
	e := newSwitchEnv(t)
	e.pending(t, keyB, "B2", hour())
	if err := e.a.Remove("home"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.SwitchCode(context.Background(), keyB); err == nil {
		t.Fatal("switched to a removed account")
	}
	if _, err := codeauth.Load(e.kc, keyB); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("B's login is back: %v", err)
	}
}

// An account marked "needs to sign in again" isn't refreshed, but its saved login is still tried while it is valid, also
// next to a spare: a reading that comes back clears the mark.
func TestSparesDontHideAValidLogin(t *testing.T) {
	for _, c := range []struct {
		left time.Duration
		want string
	}{{8 * time.Hour, "at-saved"}, {-time.Minute, ""}} {
		e := newSwitchEnv(t)
		api := &tokenServer{alive: map[string]bool{"saved": true}}
		api.serve(t, e)
		e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("saved", time.Now().Add(c.left))))
		old, _ := codeauthCreds(credsJSON("old", time.Now().Add(c.left-time.Hour)))
		if err := codeauth.Keep(e.kc, keyB, old); err != nil {
			t.Fatal(err)
		}
		tok, err := e.a.freshToken(context.Background(), keyB, false)
		if tok != c.want || errors.Is(err, errSignInAgain) != (c.want == "") || len(api.asked) != 0 || len(e.spares(t, keyB)) != 1 {
			t.Errorf("%v left: %q %v, asked %q", c.left, tok, err, api.asked)
		}
	}
}

type printKC struct{ *keychain.Fake }

func (k printKC) Set(service, account string, b []byte) error {
	if strings.Contains(string(b), "rt-rotated") {
		fmt.Println("SAVED")
	}
	return k.Fake.Set(service, account, b)
}

// Ctrl-C on `baton switch` while it checks a spare login must wait until the login the server just replaced is saved.
// The test runs itself as the process that gets the signal.
func TestCtrlCDoesNotLoseARefreshedLogin(t *testing.T) {
	const child = "BATON_TEST_CTRL_C"
	if os.Getenv(child) == "" {
		c := exec.Command(os.Args[0], "-test.run", "^TestCtrlCDoesNotLoseARefreshedLogin$")
		c.Env = append(os.Environ(), child+"=1")
		out, err := c.CombinedOutput()
		if s := string(out); !strings.Contains(s, "SAVED") || strings.Contains(s, "SWITCHED") {
			t.Fatalf("want the login saved, then the signal: %v\n%s", err, s)
		}
		return
	}
	e := newSwitchEnv(t)
	e.a.KC = printKC{e.kc}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		syscall.Kill(os.Getpid(), syscall.SIGINT)
		time.Sleep(200 * time.Millisecond)
		w.Write([]byte(`{"access_token":"at-r","expires_in":28800,"refresh_token":"rt-rotated"}`))
	}))
	e.a.Client.HTTP, e.a.Client.APIBase, e.a.Client.TokenURL = srv.Client(), srv.URL, srv.URL
	old, _ := codeauthCreds(credsJSON("old", time.Now().Add(time.Minute)))
	if err := codeauth.Keep(e.kc, keyB, old); err != nil {
		t.Fatal(err)
	}
	e.a.settleSpares(context.Background(), keyB)
	time.Sleep(5 * time.Second) // the signal, sent again after the save, ends the process here
	fmt.Println("SWITCHED")
}
