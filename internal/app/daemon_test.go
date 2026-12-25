package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// fakeAPI serves the usage and token endpoints. usage maps an access token to its 5h percentage; an unknown
// token gets HTTP 500. refresh is the token endpoint's status (400 means invalid_grant). A token in limit gets
// HTTP 429 with its value as Retry-After ("" sends none); calls counts usage requests per token.
type fakeAPI struct {
	mu           sync.Mutex
	usage        map[string]int
	fable        map[string]int // Fable's own weekly limit
	limit        map[string]string
	reject       map[string]bool // tokens answered with HTTP 401
	calls        map[string]int
	refresh      int
	refreshCalls int
	profileCalls int
	owner        map[string]state.AccountKey // whose token the profile endpoint says it is; others get HTTP 500
}

func (f *fakeAPI) serve(t *testing.T, e *switchEnv) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/api/oauth/usage" {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if f.calls == nil {
				f.calls = map[string]int{}
			}
			f.calls[tok]++
			if f.reject[tok] {
				w.WriteHeader(401)
				return
			}
			if ra, ok := f.limit[tok]; ok {
				if ra != "" {
					w.Header().Set("Retry-After", ra)
				}
				w.WriteHeader(429)
				return
			}
			pct, ok := f.usage[tok]
			if !ok {
				w.WriteHeader(500)
				return
			}
			reset := time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)
			limits := ""
			if pct, ok := f.fable[tok]; ok {
				limits = `,"limits":[{"kind":"weekly_scoped","percent":` + strconv.Itoa(pct) + `,"resets_at":"` + reset + `","scope":{"model":{"display_name":"Fable"}}}]`
			}
			w.Write([]byte(`{"five_hour":{"utilization":` + strconv.Itoa(pct) + `,"resets_at":"` + reset + `"},"seven_day":{"utilization":5,"resets_at":"` + reset + `"}` + limits + `}`))
			return
		}
		if r.URL.Path == "/api/oauth/profile" {
			f.profileCalls++
			k, ok := f.owner[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
			if !ok {
				w.WriteHeader(500)
				return
			}
			w.Write([]byte(`{"account":{"uuid":"` + k.AccountUUID + `"},"organization":{"uuid":"` + k.OrgUUID + `"}}`))
			return
		}
		f.refreshCalls++
		switch f.refresh {
		case 200:
			w.Write([]byte(`{"access_token":"at-B2","expires_in":3600,"refresh_token":"rt-B2"}`))
		case 400:
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"invalid_grant"}`))
		default:
			w.WriteHeader(f.refresh)
		}
	}))
	t.Cleanup(srv.Close)
	e.a.Client.HTTP, e.a.Client.APIBase, e.a.Client.TokenURL = srv.Client(), srv.URL, srv.URL
}

func (f *fakeAPI) set(fn func()) { f.mu.Lock(); fn(); f.mu.Unlock() }

func (f *fakeAPI) count(tok string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls[tok] }

func (e *switchEnv) usage(t *testing.T) map[state.AccountKey]state.Usage {
	t.Helper()
	us, err := e.a.Store.Usage()
	if err != nil {
		t.Fatal(err)
	}
	return us
}

func (e *switchEnv) account(t *testing.T, k state.AccountKey) state.Account {
	t.Helper()
	accts, err := e.a.Store.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range accts {
		if x.Key == k {
			return x
		}
	}
	t.Fatalf("account %v missing", k)
	return state.Account{}
}

func (e *switchEnv) autoSwitch(t *testing.T) {
	t.Helper()
	if err := e.a.Configure("autoswitch", "on"); err != nil {
		t.Fatal(err)
	}
}

func TestTickSwitchesAndSchedulesDesktop(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.a.idle = func() (time.Duration, error) { return 0, nil } // the user is typing: Desktop must wait

	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	us := e.usage(t)
	if us[keyA].FiveHour == nil || us[keyA].FiveHour.Pct != 97 || us[keyB].FiveHour == nil || us[keyB].FiveHour.Pct != 10 {
		t.Fatalf("usage = %+v", us)
	}
	st := e.state(t)
	if st.ActiveCode == nil || *st.ActiveCode != keyB {
		t.Fatalf("Code not switched: %+v", st)
	}
	if st.PendingDesktop == nil || *st.PendingDesktop != keyB || st.PendingReason != "you're active" {
		t.Fatalf("Desktop not scheduled: %+v", st)
	}
	if e.dt.quits != 0 {
		t.Fatal("Desktop restarted while the user is active")
	}
	if !slices.Contains(e.notes, "Switched Claude Code from work to home. A session stopped by the limit goes on when you send it a message.") {
		t.Fatalf("notes = %q", e.notes)
	}
	if api.refreshCalls != 0 {
		t.Fatal("no token needed a refresh")
	}
}

func TestTickMarksUnhealthyAfterThreeDeadRefreshes(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-B2": 30}, refresh: 400}
	api.serve(t, e)
	saveB := func(token string, expires time.Time) {
		e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-`+token+`","refreshToken":"rt-`+token+
			`","expiresAt":`+strconv.FormatInt(expires.UnixMilli(), 10)+`}`))
	}
	tick := func(wantFailures int, wantUnhealthy bool) {
		t.Helper()
		e.skew += usageEvery
		if err := e.a.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if b := e.account(t, keyB); b.RefreshFailures != wantFailures || b.Unhealthy != wantUnhealthy {
			t.Fatalf("failures=%d unhealthy=%v, want %d %v", b.RefreshFailures, b.Unhealthy, wantFailures, wantUnhealthy)
		}
	}
	const msg = "home needs to sign in again. Run baton add after logging in."
	saveB("B", time.Now().Add(-time.Minute))

	tick(1, false)
	if e.usage(t)[keyB].Err == "" {
		t.Fatal("a dead refresh must show as a usage error")
	}
	api.set(func() { api.refresh = 503 })
	tick(1, false) // transient: not counted
	api.set(func() { api.refresh = 200 })
	tick(0, false) // a good refresh resets the counter and saves the rotated token
	if saved, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); !strings.Contains(string(saved), "rt-B2") {
		t.Fatalf("rotated refresh token not saved: %s", saved)
	}
	if u := e.usage(t)[keyB]; u.Err != "" || u.FiveHour == nil || u.FiveHour.Pct != 30 {
		t.Fatalf("usage after refresh = %+v", u)
	}

	saveB("B", time.Now().Add(-time.Minute))
	api.set(func() { api.refresh = 400 })
	tick(1, false)
	tick(2, false)
	tick(3, true)
	calls := api.refreshCalls
	tick(3, true) // no more refresh attempts with a dead token
	if api.refreshCalls != calls {
		t.Fatal("kept refreshing an unhealthy account")
	}
	if n := countOf(e.notes, msg); n != 1 {
		t.Fatalf("unhealthy notice sent %d times; notes = %q", n, e.notes)
	}

	saveB("B2", hour()) // baton add after logging in again
	tick(0, false)
}

func countOf(xs []string, s string) (n int) {
	for _, x := range xs {
		if x == s {
			n++
		}
	}
	return
}

func TestTickUsageErrorKeepsLastReading(t *testing.T) {
	e := newSwitchEnv(t) // A's stored reading: 100%, limited
	api := &fakeAPI{usage: map[string]int{"at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)

	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	u := e.usage(t)[keyA]
	if u.FiveHour == nil || u.FiveHour.Pct != 100 || !u.Limited || u.Err == "" || !u.FetchedAt.IsZero() { // FetchedAt: last good reading
		t.Fatalf("usage A = %+v", u)
	}
	// its last reading was at the limit, and a failed fetch doesn't make room: switch anyway
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("stayed on a full account after a failed reading: %+v", st)
	}
}

func TestTickNeverRefreshesActiveLiveToken(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50, "at-B": 10}, refresh: 200}
	api.serve(t, e)
	e.login(t, acctA, orgA, time.Now().Add(-time.Minute)) // Claude Code's own token has expired

	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.refreshCalls != 0 {
		t.Fatal("refreshed the live Claude Code token")
	}
	if u := e.usage(t)[keyA]; u.FiveHour == nil || u.FiveHour.Pct != 100 || u.Err != "" {
		t.Fatalf("expired live token must keep the last reading: %+v", u)
	}
}

func TestNotifyDedup(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.notify("x")
	e.a.notify("x")
	e.a.notify("y")
	if len(e.notes) != 2 {
		t.Fatalf("notes = %q", e.notes)
	}
	e.a.mu.Lock()
	e.a.notified["x"] = time.Now().Add(-11 * time.Minute)
	e.a.mu.Unlock()
	e.a.notify("x")
	if !slices.Equal(e.notes, []string{"x", "y", "x"}) {
		t.Fatalf("notes = %q", e.notes)
	}
	// a failed menu action is reported every time the user tries it
	e.notes = nil
	e.a.Report("switch", errors.New("x"))
	e.a.Report("switch", errors.New("x"))
	if !slices.Equal(e.notes, []string{"x", "x"}) {
		t.Fatalf("Report deduped: %q", e.notes)
	}
}

func TestDaemonLockIsExclusive(t *testing.T) {
	e := newSwitchEnv(t)
	unlock, ok, err := e.a.Store.TryLock("daemon.lock")
	if err != nil || !ok {
		t.Fatal(err)
	}
	defer unlock()
	if err := e.a.RunDaemon(context.Background(), nil); err != ErrDaemonRunning {
		t.Fatalf("RunDaemon = %v", err)
	}
}

func TestTickAllExhaustedNotifiesOnceAndKeepsFlag(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 88}} // B is under 95 but not under 95-10
	api.serve(t, e)
	e.autoSwitch(t)
	for i := 0; i < 3; i++ {
		e.a.mu.Lock()
		e.a.notified = nil // so only the flag can stop a repeat
		e.a.mu.Unlock()
		if err := e.a.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		if st := e.state(t); !st.NotifiedAllExhausted || *st.ActiveCode != keyA {
			t.Fatalf("tick %d: state = %+v", i, st)
		}
	}
	us := e.usage(t) // both accounts' 5h windows are over 85% and reset in about 3 hours
	first := us[keyA].FiveHour.ResetsAt
	if b := us[keyB].FiveHour.ResetsAt; b.Before(first) {
		first = b
	}
	msg := "All accounts are near their limit. Staying on work. Earliest reset: " + clockLabel(first, time.Now()) + "."
	if n := countOf(e.notes, msg); n != 1 {
		t.Fatalf("notice sent %d times; notes = %q", n, e.notes)
	}
	api.set(func() { api.usage["at-B"] = 50 }) // B has room again: Decide switches, the flag clears on the next tick
	e.skew += usageEvery
	e.a.Tick(context.Background())
	e.skew += usageEvery
	e.a.Tick(context.Background())
	if st := e.state(t); st.NotifiedAllExhausted || *st.ActiveCode != keyB {
		t.Fatalf("after recovery: %+v", st)
	}
}

func TestTickSaysWhenTheActiveAccountHasRoomAgain(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 100, "at-B": 100}}
	api.serve(t, e)
	e.autoSwitch(t)
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); !st.NotifiedAllExhausted {
		t.Fatalf("no all-full notice: %+v", st)
	}
	api.set(func() { api.usage["at-"+acctA] = 0 }) // A's window reset
	e.skew += usageEvery
	e.a.Tick(context.Background())
	if st := e.state(t); st.NotifiedAllExhausted || *st.ActiveCode != keyA {
		t.Fatalf("after reset: %+v", st)
	}
	if !slices.Contains(e.notes, "work has room again. A session that waits at the limit goes on by itself.") {
		t.Fatalf("notes = %q", e.notes)
	}
}

// flakyKC fails Set a given number of times.
type flakyKC struct {
	*keychain.Fake
	fails atomic.Int32
}

func (k *flakyKC) Set(service, account string, data []byte) error {
	if k.fails.Add(-1) >= 0 {
		return errors.New("keychain write failed")
	}
	return k.Fake.Set(service, account, data)
}

func TestTickRetriesSavingRotatedToken(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-B2": 30}, refresh: 200}
	api.serve(t, e)
	expired := strconv.FormatInt(time.Now().Add(-time.Minute).UnixMilli(), 10)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-B","refreshToken":"rt-B","expiresAt":`+expired+`}`))
	kc := &flakyKC{Fake: e.kc}
	kc.fails.Store(1)
	e.a.KC = kc

	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if saved, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); strings.Contains(string(saved), "rt-B2") {
		t.Fatal("the first save was supposed to fail")
	}
	if u := e.usage(t)[keyB]; u.FiveHour == nil || u.FiveHour.Pct != 30 {
		t.Fatalf("the new access token still reads usage: %+v", u)
	}
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if saved, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); !strings.Contains(string(saved), "rt-B2") {
		t.Fatalf("rotated token not saved on retry: %s", saved)
	}
	if api.refreshCalls != 1 {
		t.Fatalf("refreshed %d times; the rotated token must be saved, not refreshed again", api.refreshCalls)
	}
}

// The pause between switches is about switches that worked: after a failed one the limit is as near as before.
func TestTickBacksOffAfterFailedAutoSwitch(t *testing.T) {
	for _, cooldown := range []string{"5m", "off", "1h"} {
		e := newSwitchEnv(t)
		api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}
		api.serve(t, e)
		e.autoSwitch(t)
		e.set(t, "cooldown", cooldown)
		swaps := 0
		e.a.swap = func(keychain.Keychain, state.AccountKey, state.AccountKey, map[string]any) error {
			swaps++
			return errors.New("swap failed")
		}
		e.a.Tick(context.Background())
		e.a.autoFailAt = time.Now().Add(-4 * time.Minute)
		e.a.Tick(context.Background())
		if swaps != 1 {
			t.Fatalf("cooldown %s: auto-switch tried %d times in 5 minutes", cooldown, swaps)
		}
		if !slices.Contains(e.notes, "Couldn't switch Claude Code. See baton.log.") {
			t.Fatalf("notes = %q", e.notes)
		}
		if err := e.a.SwitchCode(context.Background(), keyB); err == nil || swaps != 2 {
			t.Fatal("a manual switch must not be held back")
		}
		e.a.autoFailAt = time.Now().Add(-6 * time.Minute)
		e.a.Tick(context.Background())
		if swaps != 3 {
			t.Fatalf("cooldown %s: auto-switch not retried after 5 minutes: %d", cooldown, swaps)
		}
	}
}

func TestSetDisabledKey(t *testing.T) {
	e := newSwitchEnv(t)
	if err := e.a.SetDisabledKey(keyB, true); err != nil || !e.account(t, keyB).Disabled || e.account(t, keyA).Disabled {
		t.Fatal("disable by key failed")
	}
	if err := e.a.SetDisabledKey(state.AccountKey{AccountUUID: "x", OrgUUID: "y"}, true); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func credsJSON(token string, expires time.Time) string {
	return `{"accessToken":"at-` + token + `","refreshToken":"rt-` + token + `","expiresAt":` + strconv.FormatInt(expires.UnixMilli(), 10) + `}`
}

func (e *switchEnv) pending(t *testing.T, k state.AccountKey, token string, expires time.Time) {
	t.Helper()
	cr, err := codeauthCreds(credsJSON(token, expires))
	if err != nil {
		t.Fatal(err)
	}
	e.a.mu.Lock()
	e.a.unsaved = map[state.AccountKey]oauth.Creds{k: cr}
	e.a.mu.Unlock()
}

func (e *switchEnv) hasPending(k state.AccountKey) bool {
	e.a.mu.Lock()
	defer e.a.mu.Unlock()
	_, ok := e.a.unsaved[k]
	return ok
}

func TestSwitchFlushesPendingSaveFirst(t *testing.T) {
	e := newSwitchEnv(t) // B's Keychain item holds rt-B
	e.pending(t, keyB, "B2", hour())
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if blob, _ := e.kc.Get("Claude Code-credentials", "tester"); !strings.Contains(string(blob), "rt-B2") {
		t.Fatalf("installed the stale login: %s", blob)
	}
	if e.hasPending(keyB) {
		t.Fatal("pending login not cleared")
	}
}

func TestSwitchRefusedWhilePendingSaveFails(t *testing.T) {
	e := newSwitchEnv(t)
	e.pending(t, keyB, "B2", hour())
	kc := &flakyKC{Fake: e.kc}
	kc.fails.Store(100)
	e.a.KC = kc
	err := e.a.SwitchCode(context.Background(), keyB)
	if err == nil || !strings.Contains(err.Error(), "won't switch to it yet") {
		t.Fatalf("SwitchCode = %v", err)
	}
	if blob, _ := e.kc.Get("Claude Code-credentials", "tester"); !strings.Contains(string(blob), "rt-"+acctA) {
		t.Fatalf("live login changed: %s", blob)
	}
	if st := e.state(t); *st.ActiveCode != keyA || st.PendingDesktop != nil {
		t.Fatalf("state changed: %+v", st)
	}
	if !e.hasPending(keyB) {
		t.Fatal("pending login dropped while still unsaved")
	}
}

func TestStalePendingSaveNeverOverwritesNewerItem(t *testing.T) {
	e := newSwitchEnv(t)
	newer := credsJSON("B3", time.Now().Add(2*time.Hour))
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(newer))
	e.pending(t, keyB, "B2", hour())
	if err := e.a.saveUnsaved(keyB); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); !strings.Contains(string(got), "rt-B3") {
		t.Fatalf("older pending login overwrote the item: %s", got)
	}
	if e.hasPending(keyB) {
		t.Fatal("stale pending login kept")
	}

	// a successful swap drops pending logins of both accounts
	e.pending(t, keyA, "A-old", hour())
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if e.hasPending(keyA) {
		t.Fatal("pending login of the account switched away from survived the swap")
	}
}

// codeauthCreds parses a claudeAiOauth object the way the Keychain item is read.
func codeauthCreds(raw string) (oauth.Creds, error) {
	kc := keychain.NewFake()
	k := state.AccountKey{AccountUUID: "p", OrgUUID: "q"}
	kc.Set("baton", "p:q:code", []byte(raw))
	return codeauth.Load(kc, k)
}

type quitFrontend struct{}

func (quitFrontend) Run(context.Context) {}
func (quitFrontend) Refresh()            {}

func TestDaemonStartPausesDesktopWhileChecksFail(t *testing.T) {
	e := newEnv(t)
	e.a.Store.SaveState(state.State{ActiveCode: &keyA}) // no accounts: the first tick does nothing
	cfg := filepath.Join(paths.DesktopDir(), "config.json")
	paused := func() state.State {
		t.Helper()
		st, _ := e.a.Store.State()
		return st
	}

	// installed but signed out (what a fresh Restore leaves), or not installed at all: no pause, no menu note
	os.WriteFile(cfg, []byte(`{"darkMode":"dark"}`), 0o600)
	if err := e.a.RunDaemon(context.Background(), quitFrontend{}); err != nil {
		t.Fatal(err)
	}
	if st := paused(); st.DesktopDisabled || DesktopPausedLabel(st, "") != "" {
		t.Fatalf("signed-out Desktop paused: %+v", st)
	}
	os.RemoveAll(paths.DesktopDir())
	e.a.RunDaemon(context.Background(), quitFrontend{})
	if st := paused(); st.DesktopDisabled {
		t.Fatalf("no Desktop installed paused: %+v", st)
	}

	// signed in with no account uuid: paused, and the menu says why
	os.MkdirAll(paths.DesktopDir(), 0o700)
	os.WriteFile(cfg, []byte(`{"oauth:tokenCache":"enc"}`), 0o600)
	e.a.RunDaemon(context.Background(), quitFrontend{})
	st := paused()
	if !st.DesktopDisabled || st.DesktopDisabledReason != "Desktop config" || st.ActiveCode == nil {
		t.Fatalf("broken config: %+v", st)
	}
	if got := DesktopPausedLabel(st, ""); got != "Desktop switching paused: the Desktop config check failed. Run doctor." {
		t.Fatalf("menu label = %q", got)
	}
	// while paused, a Desktop switch says why instead of returning silently; asked for by name it is an error
	want := "Desktop switching is paused because a check failed. Run baton doctor."
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || reason != want || err != nil {
		t.Fatalf("paused: TryDesktop = %v %q %v", switched, reason, err)
	}
	if _, _, err := e.a.TryDesktop(context.Background(), true); err == nil || err.Error() != want {
		t.Fatalf("paused, forced: err = %v", err)
	}

	// fixed: the next TryDesktop clears the pause without a daemon restart
	e.desktopLogin(t, acctA)
	if _, _, err := e.a.TryDesktop(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if st := paused(); st.DesktopDisabled || st.DesktopDisabledReason != "" || DesktopPausedLabel(st, "") != "" {
		t.Fatalf("checks pass again but Desktop still paused: %+v", st)
	}
}

// A stale ActiveCode (baton thinks Code is on A, it is really on B) must never refresh B's live token.
func TestStaleActiveCodeNeverRefreshesLiveToken(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-" + acctB: 40}, refresh: 200}
	api.serve(t, e)
	// B's saved login looks expired, and Claude Code (live on B) has rotated its refresh token since it was saved
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-old","refreshToken":"rt-old","expiresAt":`+
		strconv.FormatInt(time.Now().Add(-time.Minute).UnixMilli(), 10)+`}`))
	e.login(t, acctB, orgB, hour())

	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.refreshCalls != 0 {
		t.Fatal("refreshed the token Claude Code holds")
	}
	if u := e.usage(t)[keyB]; u.Err != "" || u.FiveHour == nil || u.FiveHour.Pct != 40 {
		t.Fatalf("usage must come from the live token: %+v", u)
	}

	e.login(t, acctB, orgB, time.Now().Add(-time.Minute)) // live token expired too: keep the last reading
	e.skew += usageEvery
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.refreshCalls != 0 {
		t.Fatal("refreshed the token Claude Code holds")
	}
	if u := e.usage(t)[keyB]; u.Err != "" || u.FiveHour == nil || u.FiveHour.Pct != 40 {
		t.Fatalf("last reading not kept: %+v", u)
	}

	// baton followed Claude Code to B on the first tick, so B is the active account: still never refreshed,
	// even once Claude Code logs out (its saved copy may be older than the token Claude Code rotated)
	if st := e.state(t); st.ActiveCode == nil || *st.ActiveCode != keyB {
		t.Fatalf("ActiveCode = %v, want B", st.ActiveCode)
	}
	e.kc.Delete("Claude Code-credentials", "tester")
	e.skew += usageEvery
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if api.refreshCalls != 0 {
		t.Fatalf("logged-out Code: refresh calls = %d", api.refreshCalls)
	}
}

func TestClockLabel(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.Local)
	if got := clockLabel(now.Add(6*time.Hour), now); got != "20:00" {
		t.Fatal(got)
	}
	if got := clockLabel(time.Date(2026, 12, 8, 20, 0, 0, 0, time.Local), now); got != "Dec 8 20:00" {
		t.Fatal(got)
	}
}

func TestEarliestReset(t *testing.T) {
	at := func(h int) time.Time { return now0.Add(time.Duration(h) * time.Hour) }
	accts := []state.Account{{Key: keyA}, {Key: keyB}, {Key: state.AccountKey{AccountUUID: "c"}, Disabled: true}}
	us := map[state.AccountKey]state.Usage{
		// A is blocked by both windows: free only once the 7d one resets
		keyA: {FiveHour: &state.Window{Pct: 97, ResetsAt: at(1)}, SevenDay: &state.Window{Pct: 90, ResetsAt: at(50)}},
		// B is blocked by 5h only
		keyB:               {FiveHour: &state.Window{Pct: 99, ResetsAt: at(3)}, SevenDay: &state.Window{Pct: 10, ResetsAt: at(2)}},
		{AccountUUID: "c"}: {FiveHour: &state.Window{Pct: 99, ResetsAt: at(0)}},
	}
	if got := earliestReset(accts, us, engine.Point{FiveHour: 85, SevenDay: 85}, now0); !got.Equal(at(3)) {
		t.Fatalf("got %v", got)
	}
	// a rate-limited account is still blocked only by its windows over the limit, not by a low one
	us[keyB] = state.Usage{Limited: true, FiveHour: &state.Window{Pct: 100, ResetsAt: at(4)}, SevenDay: &state.Window{Pct: 10, ResetsAt: at(9)}}
	if got := earliestReset(accts, us, engine.Point{FiveHour: 85, SevenDay: 85}, now0); !got.Equal(at(4)) {
		t.Fatalf("limited: got %v", got)
	}
	if got := earliestReset(accts, nil, engine.Point{FiveHour: 85, SevenDay: 85}, now0); !got.IsZero() {
		t.Fatalf("no readings: %v", got)
	}
	// a reset that has already passed is no answer: B's 5h window reset an hour ago, so A's 7d one is next
	us[keyB] = state.Usage{FiveHour: &state.Window{Pct: 100, ResetsAt: at(-1)}}
	if got := earliestReset(accts, us, engine.Point{FiveHour: 85, SevenDay: 85}, now0); !got.Equal(at(50)) {
		t.Fatalf("past reset: got %v", got)
	}
}

func TestPollEvery(t *testing.T) {
	e := newEnv(t)
	if e.set(t, "poll", "2m"); e.a.pollEvery() != 2*time.Minute {
		t.Fatalf("pollEvery = %v", e.a.pollEvery())
	}
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte("{"), 0o600)
	if e.a.pollEvery() != time.Minute {
		t.Fatalf("with a broken file: %v", e.a.pollEvery())
	}
}

// How often usage is read is the user's choice, but never so often that the server stops answering.
func TestReadEvery(t *testing.T) {
	e := newSwitchEnv(t)
	day := time.Now().Add(24 * time.Hour) // the logins outlast this test's clock
	e.login(t, acctA, orgA, day)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", day)))
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-B": 30}}
	api.serve(t, e)
	at := func(skew time.Duration, want int) {
		t.Helper()
		e.tickAt(t, skew)
		if a, b := api.count("at-"+acctA), api.count("at-B"); a != want || b != want {
			t.Fatalf("after %v: %d and %d readings, want %d", skew, a, b, want)
		}
	}
	at(0, 1)
	at(2*time.Minute, 1)
	at(3*time.Minute, 2)
	e.set(t, "refresh", "20m")
	at(6*time.Minute, 2)
	at(22*time.Minute, 2)
	at(23*time.Minute, 3)
	// a failed one is tried again soon: baton knows nothing until then, and the network may only just be coming up
	good := api.usage
	api.set(func() { api.usage = nil })
	at(43*time.Minute, 4)
	api.set(func() { api.usage = good })
	at(45*time.Minute, 4)
	at(46*time.Minute, 5)
	at(65*time.Minute, 5)
	at(66*time.Minute, 6)
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte("{"), 0o600)
	e.skew = 69 * time.Minute // a file that can't be read doesn't stop the readings
	if err := e.a.Tick(context.Background()); err == nil || api.count("at-B") != 7 {
		t.Fatalf("%d readings, err %v", api.count("at-B"), err)
	}
}

var now0 = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func TestReportLogsUUIDNotName(t *testing.T) {
	e := newSwitchEnv(t)
	accts, _ := e.a.Store.Accounts()
	accts[1].Unhealthy = true
	e.a.Store.SaveAccounts(accts)
	var buf strings.Builder
	e.a.logger = log.New(&buf, "", 0)

	err := e.a.SwitchCode(context.Background(), keyB)
	if err == nil || err.Error() != "home needs to sign in again. Log in to Claude Code with it, then run baton add." {
		t.Fatalf("SwitchCode = %v", err)
	}
	if st := e.state(t); *st.ActiveCode != keyA {
		t.Fatal("switched to an account that needs to sign in")
	}
	e.a.Report("switch", err)
	if got := buf.String(); !strings.Contains(got, acctB) || strings.Contains(got, "home") {
		t.Fatalf("log = %q", got)
	}
	if !slices.Contains(e.notes, err.Error()) {
		t.Fatalf("notes = %q", e.notes)
	}
}

// Errors that name an account, or repeat an email the user typed, reach baton.log without the name.
func TestLogNeverNamesAnAccount(t *testing.T) {
	e := newSwitchEnv(t)
	accts, _ := e.a.Store.Accounts()
	accts[1].Alias = "" // named by its email's local part
	accts[1].Email = "secretname@x.com"
	e.a.Store.SaveAccounts(accts)
	buf := e.captureLog()

	err := e.a.SetAliasKey(keyA, "secretname@x.com")
	if err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("SetAliasKey = %v", err)
	}
	e.a.Report("rename", err)
	if err := e.a.SetAliasKey(keyA, "SecretName@x.com #2"); err == nil { // baton's own name when an email is shared
		t.Fatal("alias that looks like another account's name accepted")
	}
	markUnsaved(keyB)
	if err = e.a.SwitchCode(context.Background(), keyB); err == nil || !strings.Contains(err.Error(), "secretname") {
		t.Fatalf("SwitchCode = %v", err)
	}
	e.a.Report("switch", err)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 100, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	if err = e.a.Tick(context.Background()); err == nil || strings.Contains(err.Error(), "secretname") || !strings.Contains(err.Error(), acctB) {
		t.Fatalf("Tick = %v", err) // the daemon logs it
	}
	if got := buf.String(); strings.Contains(got, "secretname") || !strings.Contains(got, "rename: ") {
		t.Fatalf("log = %q", got)
	}
}

// usageEvery is how often a tick reads usage by default.
const usageEvery = 3 * time.Minute

// tickAt moves the schedule clock to d after the start, then ticks.
func (e *switchEnv) tickAt(t *testing.T, d time.Duration) {
	t.Helper()
	e.skew = d
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (e *switchEnv) sched(k state.AccountKey) fetchSched {
	e.a.mu.Lock()
	defer e.a.mu.Unlock()
	return e.a.fetch[k]
}

func TestTick429WithRetryAfterKeepsNumbersAndWaits(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50, "at-B": 10}}
	api.serve(t, e)
	e.tickAt(t, 0)
	api.set(func() { api.usage["at-"+acctA], api.limit = 97, map[string]string{"at-B": "600"} })
	e.autoSwitch(t)

	e.tickAt(t, 3*time.Minute) // A is due and near its limit; B answers 429
	if u := e.usage(t)[keyB]; u.Err != "" || u.FiveHour == nil || u.FiveHour.Pct != 10 {
		t.Fatalf("a 429 on a fresh reading must keep it usable: %+v", u)
	}
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("auto-switch blind on a 429: %+v", st)
	}
	for _, d := range []time.Duration{6 * time.Minute, 12 * time.Minute} { // Retry-After 10 min from 3 min
		e.tickAt(t, d)
		if n := api.count("at-B"); n != 2 {
			t.Fatalf("at %v: B fetched %d times, want 2 (Retry-After not honoured)", d, n)
		}
	}
	e.tickAt(t, 13*time.Minute)
	if n := api.count("at-B"); n != 3 {
		t.Fatalf("B fetched %d times after Retry-After, want 3", n)
	}
}

func TestTick429WithoutHeaderBacksOff(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50}, limit: map[string]string{"at-B": ""}}
	api.serve(t, e)
	// the test clock runs past an hour: B's token must outlive it, so no refresh gets in the way
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", time.Now().Add(24*time.Hour))))
	var logs strings.Builder
	e.a.logger = log.New(&logs, "", 0)
	at := time.Duration(0)
	step := func(want time.Duration) {
		t.Helper()
		calls := api.count("at-B")
		e.tickAt(t, at)
		f := e.sched(keyB)
		if api.count("at-B") != calls+1 || f.until.Sub(f.at) != want {
			t.Fatalf("at %v: calls %d->%d, wait %v, want %v", at, calls, api.count("at-B"), f.until.Sub(f.at), want)
		}
		at += max(want, usageEvery)
	}
	for _, m := range []time.Duration{2, 4, 8, 16, 30, 30} {
		step(m * time.Minute)
	}
	if n := strings.Count(logs.String(), "usage rate limited"); n != 6 || strings.Contains(logs.String(), "at-B") {
		t.Fatalf("want one log line per 429 without tokens, got %d:\n%s", n, logs.String())
	}
	api.set(func() { api.usage["at-B"], api.limit = 10, nil })
	e.tickAt(t, at)
	if f := e.sched(keyB); f.backoff != 0 {
		t.Fatalf("backoff not reset after a success: %+v", f)
	}
	at += usageEvery
	api.set(func() { api.limit = map[string]string{"at-B": ""} })
	step(2 * time.Minute)
}

func TestTick429OnStaleReadingSetsErr(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97}, limit: map[string]string{"at-B": "60"}}
	api.serve(t, e)
	e.autoSwitch(t)
	old := time.Now().Add(-31 * time.Minute)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyB: {FiveHour: &state.Window{Pct: 10}, FetchedAt: old}})

	e.tickAt(t, 0)
	u := e.usage(t)[keyB]
	if u.Err != "GET /api/oauth/usage: HTTP 429" || u.FiveHour == nil || u.FiveHour.Pct != 10 || !u.FetchedAt.Equal(old) {
		t.Fatalf("usage B = %+v", u)
	}
	// 10% half an hour ago leaves plenty of room: better than staying at 97% (it used to block the switch)
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("didn't switch to B: %+v", st)
	}
}

// The endpoint can refuse for over an hour. The numbers from before that count as a good reading for half an hour, not
// until it is asked again.
func TestReadingAgesWhileTheEndpointRefuses(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50, "at-B": 20}}
	api.serve(t, e)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", time.Now().Add(24*time.Hour))))
	e.tickAt(t, 0)
	api.set(func() { api.limit = map[string]string{"at-B": "3600"} })
	const refused = "GET /api/oauth/usage: HTTP 429"
	for _, c := range []struct {
		at  time.Duration
		err string
	}{{3 * time.Minute, ""}, {29 * time.Minute, ""}, {31 * time.Minute, refused}, {62 * time.Minute, refused}} {
		e.tickAt(t, c.at)
		if u := e.usage(t)[keyB]; u.Err != c.err || u.ReadFailed != (c.err != "") || u.FiveHour == nil || u.FiveHour.Pct != 20 || api.count("at-B") != 2 {
			t.Fatalf("at %v: asked %d times, usage = %+v", c.at, api.count("at-B"), u)
		}
	}
	api.set(func() { api.limit = nil })
	e.tickAt(t, 64*time.Minute)
	if u := e.usage(t)[keyB]; u.Err != "" || u.ReadFailed || api.count("at-B") != 3 {
		t.Fatalf("asked again: %d times, usage = %+v", api.count("at-B"), u)
	}
}

func TestTickFetchesEachAccountEvery3Minutes(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50, "at-B": 10}}
	api.serve(t, e)
	for i, d := range []time.Duration{0, 60 * time.Second, 120 * time.Second, 180 * time.Second} {
		e.tickAt(t, d)
		want := 1 + i/3
		if a, b := api.count("at-"+acctA), api.count("at-B"); a != want || b != want {
			t.Fatalf("at %v: A fetched %d, B %d, want %d each", d, a, b, want)
		}
	}
}

// The endpoint answers about 28 requests an hour per account and then none for an hour (measured by claude-swap). Asking
// more often near the limit spent that before the limit came: baton switched long after it, or not at all.
func TestPollingStaysWithinTheServersBudget(t *testing.T) {
	for name, c := range map[string]struct {
		pct    func(minute float64) float64
		stays  bool
		before float64 // the switch must come before this
	}{
		"climbs half a point a minute":    {pct: func(m float64) float64 { return 60 + m/2 }, before: 97},
		"climbs a quarter point a minute": {pct: func(m float64) float64 { return 75 + m/4 }, before: 96},
		"climbs a point and a half":       {pct: func(m float64) float64 { return 10 + m*1.5 }, before: 100},
		"rests at 88%":                    {pct: func(float64) float64 { return 88 }, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			day := time.Now().Add(24 * time.Hour)
			e.login(t, acctA, orgA, day)
			e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", day)))
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
			e.autoSwitch(t)
			var mu sync.Mutex
			var minute, refused int
			asked, until := map[string][]int{}, map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				asked[tok] = slices.DeleteFunc(asked[tok], func(at int) bool { return minute-at >= 60 })
				if len(asked[tok]) >= 28 && minute >= until[tok] {
					until[tok] = minute + 60
				}
				if minute < until[tok] {
					refused++
					w.Header().Set("Retry-After", strconv.Itoa(60*(until[tok]-minute)))
					w.WriteHeader(429)
					return
				}
				asked[tok] = append(asked[tok], minute)
				pct := 10.0
				if tok == "at-"+acctA {
					pct = min(c.pct(float64(minute)), 100)
				}
				fmt.Fprintf(w, `{"five_hour":{"utilization":%g,"resets_at":%q},"seven_day":null}`, pct, day.Format(time.RFC3339))
			}))
			t.Cleanup(srv.Close)
			e.a.Client.HTTP, e.a.Client.APIBase = srv.Client(), srv.URL
			for m := range 180 {
				mu.Lock()
				minute = m
				mu.Unlock()
				e.tickAt(t, time.Duration(m)*time.Minute)
				if *e.state(t).ActiveCode == keyB {
					if now := c.pct(float64(m)); c.stays || now >= c.before {
						t.Errorf("switched at %v%%, want before %v%%", now, c.before)
					}
					break
				}
			}
			if refused != 0 || !c.stays && *e.state(t).ActiveCode != keyB {
				t.Errorf("%d refusals, Claude Code on %v", refused, *e.state(t).ActiveCode)
			}
		})
	}
}

func TestTickOnStartSkipsFreshReadings(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50, "at-B": 10}}
	api.serve(t, e)
	now := time.Now()
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
		keyA: {FiveHour: &state.Window{Pct: 50}, FetchedAt: now.Add(-time.Minute)},
		keyB: {FiveHour: &state.Window{Pct: 20}, FetchedAt: now.Add(-5 * time.Minute)},
	})
	e.tickAt(t, 0)
	if a, b := api.count("at-"+acctA), api.count("at-B"); a != 0 || b != 1 {
		t.Fatalf("A fetched %d (fresh, want 0), B %d (stale, want 1)", a, b)
	}
}

func TestTickWarnsOnceBeforeTheSwitchPoint(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 88, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	for i := 0; i < 2; i++ {
		e.a.mu.Lock()
		e.a.notified = nil // only the saved warning may stop a repeat
		e.a.mu.Unlock()
		e.skew += usageEvery
		if err := e.a.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	msg := "work is at 88% of its 5-hour limit. baton moves Claude Code to home at 95%."
	if n := countOf(e.notes, msg); n != 1 {
		t.Fatalf("warning sent %d times; notes = %q", n, e.notes)
	}
	if st := e.state(t); *st.ActiveCode != keyA || st.WarnedAccount == nil || *st.WarnedAccount != keyA {
		t.Fatalf("state = %+v", st)
	}
}

// A /login to another saved account inside Claude Code must be followed: the daemon would otherwise treat the
// old account as live, refresh the new one's token from under Claude Code, and fail every switch.
func TestTickFollowsLoginDoneInClaudeCode(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-" + acctB: 30}, refresh: 200}
	api.serve(t, e)
	e.login(t, acctB, orgB, hour()) // the user ran /login as B; baton still thinks A
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); st.ActiveCode == nil || *st.ActiveCode != keyB {
		t.Fatalf("ActiveCode = %v, want B", st.ActiveCode)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.refreshCalls != 0 {
		t.Fatalf("refreshed %d times: the live account's token must never be rotated", api.refreshCalls)
	}
}

// A switch cut off between the Keychain write and ~/.claude.json leaves B's token live while ~/.claude.json
// names A. B's refresh token is the one Claude Code holds, so it must never be refreshed.
func TestFreshTokenNeverRotatesTheLiveTokenWhenClaudeJSONIsStale(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20}, refresh: 200}
	api.serve(t, e)
	// Keychain: B's (expired) token. ~/.claude.json: still A.
	exp := strconv.FormatInt(time.Now().Add(-time.Minute).UnixMilli(), 10)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-B","refreshToken":"rt-B","expiresAt":`+exp+`}`))
	e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":{"accessToken":"at-B","refreshToken":"rt-B","expiresAt":`+exp+`}}`))
	if _, err := e.a.freshToken(context.Background(), keyB, true); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.refreshCalls != 0 {
		t.Fatal("refreshed the token Claude Code holds")
	}
}

// An inactive account's access token the server drops before its expiry is refreshed once and read again, instead
// of the account sitting unusable until the token would have expired.
func TestTickRefreshesARejectedTokenOnce(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-B2": 25}, reject: map[string]bool{"at-B": true}, refresh: 200}
	api.serve(t, e)
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u := e.usage(t)[keyB]; u.Err != "" || u.FiveHour == nil || u.FiveHour.Pct != 25 {
		t.Fatalf("usage B = %+v", u)
	}
	api.mu.Lock()
	calls := api.refreshCalls
	api.mu.Unlock()
	if calls != 1 {
		t.Fatalf("refresh calls = %d, want 1", calls)
	}
	if saved, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); !strings.Contains(string(saved), "rt-B2") {
		t.Fatalf("rotated token not saved: %s", saved)
	}
}

// The safety net on its own: state says A, Claude Code is live on B. Refreshing B would rotate the token Claude
// Code holds, so freshToken(B) must hand back the live token instead.
func TestFreshTokenUsesTheLiveTokenWhenStateIsStale(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{refresh: 200}
	api.serve(t, e)
	exp := strconv.FormatInt(time.Now().Add(-time.Minute).UnixMilli(), 10)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-old","refreshToken":"rt-old","expiresAt":`+exp+`}`))
	e.login(t, acctB, orgB, hour()) // live on B, state still A
	tok, err := e.a.freshToken(context.Background(), keyB, true)
	if err != nil || tok != "at-"+acctB {
		t.Fatalf("token %q, err %v", tok, err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.refreshCalls != 0 {
		t.Fatal("refreshed the token Claude Code holds")
	}
}

// A save that works clears a marker an earlier daemon left behind, or every switch to that account stays refused.
func TestSavedRefreshClearsAStaleUnsavedMarker(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{refresh: 200}
	api.serve(t, e)
	exp := strconv.FormatInt(time.Now().Add(-time.Minute).UnixMilli(), 10)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-B","refreshToken":"rt-B","expiresAt":`+exp+`}`))
	markUnsaved(keyB)
	if _, err := e.a.freshToken(context.Background(), keyB, true); err != nil {
		t.Fatal(err)
	}
	if hasUnsaved(keyB) {
		t.Fatal("marker kept after a successful save")
	}
}

// A switch to B holds the store lock while followLive runs: followLive must read Claude Code's login only after
// the switch is done, or it would set ActiveCode back to A.
func TestFollowLiveNeverUndoesASwitchInProgress(t *testing.T) {
	e := newSwitchEnv(t) // ActiveCode A, Claude Code live on A
	unlock, err := e.a.Store.Lock()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { e.a.followLive(); close(done) }()
	time.Sleep(200 * time.Millisecond) // followLive is waiting for the lock
	e.login(t, acctB, orgB, hour())    // the switch lands: Claude Code on B, state names B
	st, _ := e.a.Store.State()
	st.ActiveCode = &keyB
	e.a.Store.SaveState(st)
	unlock()
	<-done
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("followLive set ActiveCode back to %v while Claude Code is on B", st.ActiveCode.AccountUUID)
	}
}

// staleClaudeJSON makes Claude Code's Keychain login name acct (and org, unless "") while ~/.claude.json names A,
// as a Claude Code process that started before a switch leaves it.
func (e *switchEnv) staleClaudeJSON(t *testing.T, acct, org string) {
	t.Helper()
	e.login(t, acctA, orgA, hour())
	ids := `,"accountUuid":"` + acct + `"`
	if org != "" {
		ids += `,"organizationUuid":"` + org + `"`
	}
	exp := strconv.FormatInt(hour().UnixMilli(), 10)
	e.kc.Set("Claude Code-credentials", "tester", []byte(`{"claudeAiOauth":{"accessToken":"at-`+acct+`","refreshToken":"rt-`+acct+
		`","expiresAt":`+exp+ids+`}}`))
}

// configBackToA makes ~/.claude.json name A again and leaves the Keychain as it is.
func (e *switchEnv) configBackToA(t *testing.T) {
	t.Helper()
	cj := `{"oauthAccount":{"accountUuid":"` + acctA + `","organizationUuid":"` + orgA + `","emailAddress":"` + acctA + `@x.com"}}`
	if err := os.WriteFile(filepath.Join(e.dir, ".claude.json"), []byte(cj), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *switchEnv) configAcct() string { a, _ := liveKey(e.env); return a }

func (e *switchEnv) captureLog() *bytes.Buffer {
	var b bytes.Buffer
	e.a.logger = log.New(&b, "", 0)
	return &b
}

// The Keychain login names B while ~/.claude.json still names A. baton waits one tick (a /login writes the two one
// after the other), then puts B's oauthAccount back and follows B. An automatic switch in the first tick must not
// skip that wait.
func TestTickFixesClaudeJSONLeftBehindTheLogin(t *testing.T) {
	e := newSwitchEnv(t) // A exhausted, so the first tick tries an automatic switch to B
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-" + acctB: 30}, refresh: 200}
	api.serve(t, e)
	logs := e.captureLog()
	e.staleClaudeJSON(t, acctB, orgB)
	e.a.Tick(context.Background())
	if e.configAcct() != acctA {
		t.Fatal("~/.claude.json changed on the first tick that saw the mismatch")
	}
	e.a.Tick(context.Background())
	if live, err := codeauth.ReadLive(e.kc); err != nil || live.Key != keyB {
		t.Fatalf("live %v, err %v", live.Key, err)
	}
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("ActiveCode = %v, want B", st.ActiveCode.AccountUUID)
	}
	if n := strings.Count(logs.String(), "set it back"); n != 1 {
		t.Fatalf("logged the repair %d times:\n%s", n, logs)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.refreshCalls != 0 {
		t.Fatalf("refreshed %d times", api.refreshCalls)
	}
}

// An automatic switch runs inside the daemon, so it leaves a lagging ~/.claude.json to followLive and its wait.
func TestAutoSwitchLeavesClaudeJSONToFollowLive(t *testing.T) {
	e := newSwitchEnv(t)
	e.staleClaudeJSON(t, acctB, orgB)
	st := e.state(t)
	if err := e.a.switchCode(context.Background(), keyB, &autoFrom{code: *st.ActiveCode, lastSwitch: st.LastSwitch}, false); err == nil {
		t.Fatal("switched over a mismatched login")
	}
	if e.configAcct() != acctA {
		t.Fatal("an automatic switch rewrote ~/.claude.json")
	}
}

// A Claude Code process that keeps writing A back is not fought every tick: after maxLoginFixes repairs in an hour
// baton stops, logs it once and tells the user.
func TestFollowLiveStopsFightingAStaleWriter(t *testing.T) {
	e := newSwitchEnv(t)
	logs := e.captureLog()
	e.staleClaudeJSON(t, acctB, orgB)
	for i := range maxLoginFixes {
		e.a.followLive()
		e.a.followLive()
		if e.configAcct() != acctB {
			t.Fatalf("repair %d not done", i+1)
		}
		e.configBackToA(t)
	}
	for range 3 {
		e.a.followLive()
	}
	if e.configAcct() != acctA {
		t.Fatal("kept rewriting ~/.claude.json past the limit")
	}
	if n := strings.Count(logs.String(), "set it back"); n != 1 {
		t.Errorf("logged the repair %d times", n)
	}
	if n := strings.Count(logs.String(), "stopped putting it right"); n != 1 {
		t.Errorf("logged the stop %d times", n)
	}
	if len(e.notes) != 1 {
		t.Errorf("notes = %q", e.notes)
	}
}

// A login baton has no saved oauthAccount for is left alone, and logged once while it lasts. A logout in between
// ends it, so the next mismatch is logged again.
func TestFollowLiveLeavesAnUnknownLoginAlone(t *testing.T) {
	e := newSwitchEnv(t)
	logs := e.captureLog()
	e.staleClaudeJSON(t, "acct-x", "org-x")
	before := readFile(t, filepath.Join(e.dir, ".claude.json"))
	for range 3 {
		e.a.followLive()
	}
	if readFile(t, filepath.Join(e.dir, ".claude.json")) != before {
		t.Fatal("~/.claude.json touched")
	}
	if st := e.state(t); *st.ActiveCode != keyA {
		t.Fatalf("ActiveCode = %v", st.ActiveCode.AccountUUID)
	}
	if n := strings.Count(logs.String(), "check Claude Code's login"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, logs)
	}
	e.kc.Delete("Claude Code-credentials", "tester") // logged out
	e.a.followLive()
	e.staleClaudeJSON(t, "acct-x", "org-x")
	e.a.followLive()
	e.a.followLive()
	if n := strings.Count(logs.String(), "check Claude Code's login"); n != 2 {
		t.Fatalf("logged %d times after a new mismatch:\n%s", n, logs)
	}
}

// A credential that names no organization matches the one saved account with its account id.
func TestFollowLiveFixesALoginThatNamesNoOrganization(t *testing.T) {
	e := newSwitchEnv(t)
	e.staleClaudeJSON(t, acctB, "")
	e.a.followLive()
	e.a.followLive()
	if e.configAcct() != acctB {
		t.Fatal("~/.claude.json not put back to B")
	}
}

// baton switch and baton add put a lagging ~/.claude.json right themselves, without the daemon.
func TestSwitchAndAddFixClaudeJSONFirst(t *testing.T) {
	t.Run("switch", func(t *testing.T) {
		e := newSwitchEnv(t)
		exp := strconv.FormatInt(hour().UnixMilli(), 10)
		e.kc.Set("baton", acctA+":"+orgA+":code", []byte(`{"accessToken":"at-A","refreshToken":"rt-A","expiresAt":`+exp+`}`))
		e.staleClaudeJSON(t, acctB, orgB)
		st := e.state(t)
		st.ActiveCode = &keyB
		e.a.Store.SaveState(st)
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if blob, _ := e.kc.Get("Claude Code-credentials", "tester"); !strings.Contains(string(blob), "rt-A") || e.configAcct() != acctA {
			t.Fatalf("not switched to A: %s", blob)
		}
		if c, err := codeauth.Load(e.kc, keyB); err != nil || c.RefreshToken != "rt-"+acctB {
			t.Fatalf("B's live login not saved: %v %v", c.RefreshToken, err)
		}
	})
	t.Run("add", func(t *testing.T) {
		e := newSwitchEnv(t)
		e.staleClaudeJSON(t, acctB, orgB)
		acct, err := e.a.Add(context.Background())
		if err != nil || acct.Key != keyB || e.configAcct() != acctB {
			t.Fatalf("added %v, err %v, ~/.claude.json %s", acct.Key, err, e.configAcct())
		}
	})
}

// The limit that is nearly used up can be the weekly one, with a switch point of its own.
func TestWarningNamesTheLimit(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	e.set(t, "weekly", "87.5")
	warn := func() {
		t.Helper()
		accts, _ := e.a.Store.Accounts()
		us := map[state.AccountKey]state.Usage{
			keyA: {FiveHour: &state.Window{Pct: 30, ResetsAt: now0.Add(time.Hour)}, SevenDay: &state.Window{Pct: 79, ResetsAt: now0.Add(50 * time.Hour)}},
			keyB: {FiveHour: &state.Window{Pct: 10, ResetsAt: now0.Add(time.Hour)}, SevenDay: &state.Window{Pct: 20, ResetsAt: now0.Add(50 * time.Hour)}},
		}
		if err := e.a.warnNearing(accts, e.state(t), us, e.config(t).Settings, now0); err != nil {
			t.Fatal(err)
		}
	}
	e.set(t, "warn", "off")
	if warn(); len(e.notes) != 0 {
		t.Fatalf("notes = %q", e.notes)
	}
	e.set(t, "warn", "10")
	if warn(); !slices.Equal(e.notes, []string{"work is at 79% of its weekly limit. baton moves Claude Code to home at 87.5%."}) {
		t.Fatalf("notes = %q", e.notes)
	}
}

// Each limit has its own warning. The weekly one resets in days, and the 5-hour one fills up many times until then.
func TestEachLimitIsWarnedOf(t *testing.T) {
	const five, week = "work is at 86% of its 5-hour limit. baton moves Claude Code to home at 95%.", "work is at 86% of its weekly limit. baton moves Claude Code to home at 95%."
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	accts, _ := e.a.Store.Accounts()
	for _, c := range []struct {
		hour       int // since now0. A 5-hour window ends at 5, 10, ...
		five, week float64
		want       []string
	}{
		{0, 30, 86, []string{week}},
		{1, 86, 86, []string{five}},
		{2, 90, 90, nil}, // both told
		{5, 50, 90, nil},
		{7, 86, 90, []string{five}}, // the next window
		{60, 86, 40, []string{five}},
		{61, 86, 86, []string{week}},
		{170, 85, 86, []string{week}}, // both at once: one message, about the closer one
		{171, 86, 86, nil},
	} {
		at := now0.Add(time.Duration(c.hour) * time.Hour)
		us := map[state.AccountKey]state.Usage{keyB: {FiveHour: &state.Window{Pct: 10}}, keyA: {
			FiveHour: &state.Window{Pct: c.five, ResetsAt: now0.Add(time.Duration(c.hour/5+1) * 5 * time.Hour)},
			SevenDay: &state.Window{Pct: c.week, ResetsAt: now0.Add(time.Duration(c.hour/60+1) * 60 * time.Hour)}}}
		e.notes, e.a.notified = nil, nil
		if err := e.a.warnNearing(accts, e.state(t), us, e.config(t).Settings, at); err != nil || !slices.Equal(e.notes, c.want) {
			t.Errorf("%d hours in: %q, want %q (err %v)", c.hour, e.notes, c.want, err)
		}
	}
}

// Being warned of one account says nothing about the next. Without a known reset the warning holds for an hour.
func TestEachAccountIsWarnedOf(t *testing.T) {
	e := newSwitchEnv(t)
	accts, _ := e.a.Store.Accounts()
	us := map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 86}}, keyB: {FiveHour: &state.Window{Pct: 86}}}
	for _, c := range []struct {
		on    state.AccountKey
		after time.Duration
		want  int
	}{{keyA, 0, 1}, {keyB, time.Minute, 1}, {keyB, time.Hour, 0}, {keyB, 61 * time.Minute, 1}} {
		e.notes, e.a.notified = nil, nil
		e.a.updateState(func(s *state.State) { s.ActiveCode = &c.on })
		if err := e.a.warnNearing(accts, e.state(t), us, e.config(t).Settings, now0.Add(c.after)); err != nil || len(e.notes) != c.want {
			t.Errorf("%s in, on %v: %q, want %d (err %v)", c.after, c.on, e.notes, c.want, err)
		}
	}
}

func TestWarningNamesTheAccountAutoSwitchWouldPick(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 90}, limit: map[string]string{"at-B": ""}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyB: {FiveHour: &state.Window{Pct: 3, ResetsAt: hour()}, FetchedAt: time.Now().Add(-40 * time.Minute)}})
	e.tickAt(t, 0)
	if !slices.Contains(e.notes, "work is at 90% of its 5-hour limit. baton moves Claude Code to home at 95%.") {
		t.Fatalf("notes = %q", e.notes)
	}
}

// While an automatic Desktop switch waits for Desktop's account to run out, that account is read even if disabled.
func TestDesktopGoesByItsOwnAccountsLimit(t *testing.T) {
	for _, disabled := range []bool{false, true} { // left out of auto-switch, it is still the account Desktop has to leave
		e := newSwitchEnv(t)
		api := &fakeAPI{usage: map[string]int{"at-" + acctA: 90, "at-B": 20}}
		api.serve(t, e)
		e.autoSwitch(t)
		e.pendingB(t)
		e.a.updateState(func(s *state.State) { s.ClearPending() }) // the user put Desktop back on A by hand
		e.a.Store.SaveUsage(nil)
		e.kc.Set("baton", acctA+":"+orgA+":code", []byte(credsJSON(acctA, hour())))
		if err := e.a.SetDisabledKey(keyA, disabled); err != nil {
			t.Fatal(err)
		}
		e.a.idle = func() (time.Duration, error) { return 2 * time.Minute, nil } // no quiet moment
		e.notes = nil
		e.tickAt(t, 0)
		if st := e.state(t); *st.ActiveCode != keyB || st.PendingDesktop != nil {
			t.Fatalf("disabled %v: A has room, state = %+v", disabled, st)
		}
		api.set(func() { api.usage["at-"+acctA] = 97 })
		e.tickAt(t, usageEvery)
		if st := e.state(t); st.PendingDesktop == nil || *st.PendingDesktop != keyB || st.PendingManual || st.PendingReason != "waiting for a quiet moment" {
			t.Fatalf("disabled %v: at the switch point, state = %+v", disabled, st)
		}
		api.set(func() { api.usage["at-"+acctA] = 100 })
		e.tickAt(t, 2*usageEvery)
		e.wantDesktopOn(t, keyB, 1)
		if st := e.state(t); *st.ActiveCode != keyB {
			t.Fatalf("disabled %v: Claude Code moved: %+v", disabled, st)
		}
	}
}

func TestTickReadsDisabledAccountDesktopIsLeaving(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.kc.Set("baton", acctA+":"+orgA+":code", []byte(credsJSON(acctA, hour())))
	if err := e.a.SetDisabledKey(keyA, true); err != nil {
		t.Fatal(err)
	}
	e.a.idle = func() (time.Duration, error) { return 2 * time.Minute, nil } // no quiet moment, so Desktop stays until the limit
	e.tickAt(t, 0)
	if st := e.state(t); *st.ActiveCode != keyB || st.PendingDesktop == nil || st.PendingReason != "waiting for a quiet moment" {
		t.Fatalf("state = %+v", st)
	}
	api.set(func() { api.usage["at-"+acctA] = 100 })
	e.tickAt(t, usageEvery)
	if st := e.state(t); st.PendingDesktop != nil || *st.ActiveDesktop != keyB {
		t.Fatalf("Desktop didn't follow once its account ran out: %+v", st)
	}
	n := api.count("at-" + acctA)
	e.tickAt(t, 2*usageEvery)
	if api.count("at-"+acctA) != n {
		t.Fatal("a disabled account nothing waits for was read")
	}
}

// Go's monotonic clock stands still while the Mac sleeps, so the schedule must hold wall-clock times only.
func TestScheduleCountsTimeAsleep(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-B": 10}, limit: map[string]string{"at-" + acctA: "1800"}}
	api.serve(t, e)
	e.tickAt(t, 0)
	for _, k := range []state.AccountKey{keyA, keyB} {
		if f := e.sched(k); f.at.IsZero() || f.at != f.at.Round(0) || f.until != f.until.Round(0) {
			t.Fatalf("the schedule holds a monotonic time: %v %v", f.at, f.until)
		}
	}
}

func TestTickReadsUsageAfterTheClockMovedBack(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 50}, limit: map[string]string{"at-B": "600"}}
	api.serve(t, e)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 50}, FetchedAt: time.Now().Add(24 * time.Hour)}})
	e.tickAt(t, 0) // daemon start: A's reading is dated tomorrow
	if n := api.count("at-" + acctA); n != 1 {
		t.Fatalf("A read %d times, want 1", n)
	}
	e.tickAt(t, -10*time.Minute) // the clock moves back while baton runs, with B waiting out a 429
	if a, b := api.count("at-"+acctA), api.count("at-B"); a != 2 || b != 2 {
		t.Fatalf("A read %d times, B %d, want 2 each", a, b)
	}
	e.tickAt(t, -9*time.Minute) // and the schedule holds again from there
	if a, b := api.count("at-"+acctA), api.count("at-B"); a != 2 || b != 2 {
		t.Fatalf("A read %d times, B %d, want 2 each", a, b)
	}
}

// Restarting for an update must not drop a refreshed login that so far exists in memory only.
func TestUpdateWaitsForAnUnsavedLogin(t *testing.T) {
	e := newSwitchEnv(t)
	kc := &flakyKC{Fake: e.kc}
	e.a.KC = kc
	asked := 0
	e.a.updateTransport = roundTrip(func(*http.Request) (*http.Response, error) { asked++; return nil, errors.New("offline") })
	e.a.version, e.a.appPath = "v1.2.0", filepath.Join(e.dir, "baton.app") // a place it can be replaced in
	e.a.Configure("autoupdate", "on")
	e.a.updateState(func(s *state.State) { s.UpdateVersion = "1.3.0" })
	saved := func() string { b, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); return string(b) }
	e.a.unsaved = map[state.AccountKey]oauth.Creds{keyB: {AccessToken: "at-B2", RefreshToken: "rt-B2", ExpiresAt: hour().Add(time.Hour).UnixMilli()}}
	markUnsaved(keyB)

	kc.fails.Store(1)
	e.a.autoInstallUpdate(context.Background())
	if st := e.state(t); asked != 0 || st.UpdateFailedVersion != "" || len(e.notes) != 0 {
		t.Fatalf("asked GitHub %d times, failed version %q, notes %q", asked, st.UpdateFailedVersion, e.notes)
	}
	kc.fails.Store(1)
	if err := e.a.InstallUpdate(context.Background()); err != errUpdateUnsaved || asked != 0 {
		t.Fatalf("Update in the menu: %v, asked GitHub %d times", err, asked)
	}
	kc.fails.Store(0)
	e.a.autoInstallUpdate(context.Background())
	if asked == 0 || !strings.Contains(saved(), "rt-B2") || hasUnsaved(keyB) {
		t.Fatalf("asked GitHub %d times; saved login has rt-B2: %v", asked, strings.Contains(saved(), "rt-B2"))
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestQuitSavesAnUnsavedLogin(t *testing.T) {
	e := newSwitchEnv(t)
	(&fakeAPI{usage: map[string]int{"at-" + acctA: 20, "at-B": 10}}).serve(t, e)
	gone := state.AccountKey{AccountUUID: "gone", OrgUUID: "o"} // removed from baton meanwhile: must not come back
	cr := oauth.Creds{AccessToken: "at-B2", RefreshToken: "rt-B2", ExpiresAt: hour().Add(time.Hour).UnixMilli()}
	e.a.unsaved = map[state.AccountKey]oauth.Creds{keyB: cr, gone: cr}
	e.a.updateState(func(s *state.State) { s.UpdateCheckedAt = time.Now() })
	if err := e.a.SetDisabledKey(keyB, true); err != nil { // so no tick saves it
		t.Fatal(err)
	}
	if err := e.a.RunDaemon(context.Background(), quitFrontend{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := e.kc.Get("baton", acctB+":"+orgB+":code"); !strings.Contains(string(b), "rt-B2") {
		t.Fatal("quitting dropped the refreshed login")
	}
	if _, err := e.kc.Get("baton", "gone:o:code"); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("a removed account's login came back: %v", err)
	}
}

// A 429 comes after a working login, so it replaces an earlier login error: that must not keep blocking the account.
func TestTick429ReplacesAnOldLoginError(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 100}, limit: map[string]string{"at-B": ""}}
	api.serve(t, e)
	e.autoSwitch(t)
	at := time.Now().Add(-10 * time.Minute)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
		keyB: {FiveHour: &state.Window{Pct: 40, ResetsAt: time.Now().Add(-time.Minute)}, FetchedAt: at, Err: "offline"},
	})
	e.tickAt(t, 0)
	if u := e.usage(t)[keyB]; !u.ReadFailed || u.Err == "offline" || u.FiveHour == nil || !u.FetchedAt.Equal(at) {
		t.Fatalf("usage B = %+v", u)
	}
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("didn't switch to B, whose login works and whose window has reset: %+v", st)
	}
}

func TestGoodReadingDropsALimitMarkFarAhead(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 100, "at-B": 5}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyB: {HitUntil: time.Now().Add(24*time.Hour + staleAfter)}}) // hit while the clock was a day ahead
	e.tickAt(t, 0)
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("didn't switch to B at 5%%: %+v, usage %+v", st, e.usage(t)[keyB])
	}
}

// The limit hook can run while a tick is reading usage: its mark then ends more than staleAfter after the tick began.
func TestLimitHitDuringATickIsKept(t *testing.T) {
	e := newSwitchEnv(t)
	began := time.Now()
	e.skew = 20 * time.Second
	hit := began.Add(e.skew + staleAfter)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {HitUntil: hit}})
	if _, err := e.a.saveReadings([]pollResult{{key: keyA, usage: state.Usage{FiveHour: &state.Window{Pct: 93}, FetchedAt: began}}}, began); err != nil {
		t.Fatal(err)
	}
	if u := e.usage(t)[keyA]; !u.HitUntil.Equal(hit) {
		t.Fatalf("the reading erased the limit mark: %+v", u)
	}
}

// Claude waits at a limit and goes on after the reset. A switch would only end that wait, so shortly before the reset
// baton stays, and says so once.
func TestTickStaysWhenTheResetIsNear(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	reset := time.Now().Add(10 * time.Minute)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
		keyA: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 100, ResetsAt: reset}},
		keyB: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 10, ResetsAt: reset}}})
	for range 3 {
		if err := e.a.autoSwitch(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.a.notified = nil // the same text is held back for 10 minutes only
	}
	want := "work has room again at " + reset.Format("15:04") + ", so baton stays on it. A session stopped by the limit goes on by itself then."
	if st := e.state(t); *st.ActiveCode != keyA || !slices.Equal(e.notes, []string{want}) {
		t.Fatalf("Claude Code on %v, notes %q", *st.ActiveCode, e.notes)
	}
	// the next window is told again
	later := reset.Add(5 * time.Hour)
	e.skew = 4*time.Hour + 55*time.Minute
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
		keyA: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 100, ResetsAt: later}},
		keyB: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 10, ResetsAt: later}}})
	e.a.autoSwitch(context.Background())
	if len(e.notes) != 2 {
		t.Fatalf("notes %q", e.notes)
	}
}

// resumeHooks puts both of baton's hooks into Claude Code's settings, as the README has them, and turns auto-continue on.
func (e *switchEnv) resumeHooks(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	baton := filepath.Join(t.TempDir(), "baton")
	if err := os.Symlink(exe, baton); err != nil {
		t.Fatal(err)
	}
	claudeSettings(t, `{"env":{"`+doctor.AccountDialogEnv+`":"1"},"hooks":{"StopFailure":[{"matcher":"rate_limit","hooks":[
		{"type":"command","command":"`+baton+` hook"},{"type":"command","command":"`+baton+` hook --resume","asyncRewake":true,"timeout":300}]}]}}`)
	if c := doctor.ClaudeHooks(e.a.DoctorEnv()); !c.OK {
		t.Fatalf("hooks: %+v", c)
	}
	e.set(t, "autocontinue", "on")
}

// stopped is what state.json says about the sessions that have stopped, apart from since when.
func (e *env) stopped(t *testing.T) map[string]state.StoppedSession {
	t.Helper()
	m := e.state(t).StoppedSessions
	for id, s := range m {
		if time.Since(s.Since) > time.Minute {
			t.Errorf("%s stopped %v ago", id, time.Since(s.Since))
		}
		s.Since = time.Time{}
		m[id] = s
	}
	return m
}

// noted waits until hook has noted session s1 as stopped. It has looked then whether the session is open.
func (e *env) noted(t *testing.T, hook int) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); e.state(t).StoppedSessions["s1"].Hook != hook; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("hook %d hasn't noted s1: %+v", hook, e.state(t).StoppedSessions)
		}
	}
}

// endedHook is the id of a process that has ended.
func endedHook(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// With auto-continue baton leaves an account also shortly before its reset, because the hook wakes the session after the
// switch. Where nothing would wake it, that only ends Claude's own wait, and what baton says has to be true.
func TestAutoContinueCountsOnlyWhenItWakesTheSession(t *testing.T) {
	const wakes, message, model = "goes on by itself", "goes on when you send it a message", "needs another model: home is out of Fable too"
	type changes = []func(t *testing.T, e *switchEnv)
	stop := func(name string, s state.StoppedSession) func(t *testing.T, e *switchEnv) {
		return func(t *testing.T, e *switchEnv) {
			e.a.updateState(func(st *state.State) {
				if st.StoppedSessions == nil {
					st.StoppedSessions = map[string]state.StoppedSession{}
				}
				if s.Since.IsZero() {
					s.Since = time.Now()
				}
				st.StoppedSessions[name] = s
			})
		}
	}
	me, ended := os.Getpid(), endedHook(t)
	itsHookWaits, itHasGivenUp := stop("s1", state.StoppedSession{Hook: me}), stop("s1", state.StoppedSession{Hook: ended})
	fable := func(home float64) func(t *testing.T, e *switchEnv) { // stopped the session, and home has used that much of its own
		return func(t *testing.T, e *switchEnv) {
			us := e.usage(t)
			a, b := us[keyA], us[keyB]
			a.HitUntil, a.HitModel = time.Now().Add(time.Hour), "Fable"
			b.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: home, ResetsAt: time.Now().Add(50 * time.Hour)}}}
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: a, keyB: b})
		}
	}
	noHooks := func(t *testing.T, e *switchEnv) { claudeSettings(t, "{}") }
	for name, c := range map[string]struct {
		change changes
		goesOn string // "" when no session is known to have stopped
	}{
		"its hook waits":                {changes{itsHookWaits}, wakes},
		"found no other way":            {changes{itsHookWaits, noHooks}, wakes}, // that hook runs, whatever baton makes of Claude Code's settings
		"auto-continue is off":          {changes{itsHookWaits, func(t *testing.T, e *switchEnv) { e.set(t, "autocontinue", "off") }}, message},
		"its hook has given up":         {changes{itHasGivenUp}, message},
		"it has stopped again since":    {changes{itHasGivenUp, itsHookWaits}, wakes},
		"that of one of two has":        {changes{itsHookWaits, stop("s2", state.StoppedSession{Hook: ended})}, message},
		"Claude Code asks first":        {changes{stop("s1", state.StoppedSession{Hook: me, Asks: true})}, message},
		"it stopped days ago":           {changes{stop("s1", state.StoppedSession{Hook: me, Since: time.Now().Add(-25 * time.Hour)})}, message}, // another process has that number by now
		"nothing has stopped":           {nil, ""},                                                                                              // in a terminal, that is: the limit is of the whole account
		"nothing has that is open":      {changes{itHasGivenUp, func(t *testing.T, e *switchEnv) { e.terminals(t, "s2") }}, ""},
		"it is open, its hook gave up":  {changes{itHasGivenUp, func(t *testing.T, e *switchEnv) { e.terminals(t, "s1", "s2") }}, message},
		"it leaves no record":           {changes{itsHookWaits, func(t *testing.T, e *switchEnv) { e.terminals(t, "s2") }}, wakes},
		"nothing says what has stopped": {changes{noHooks}, message},
		"it needs Fable":                {changes{stop("s1", state.StoppedSession{Hook: me, Model: "Fable"}), fable(100)}, model},
		"it does, and its hook gave up": {changes{stop("s1", state.StoppedSession{Hook: ended, Model: "Fable"}), fable(100)}, model},
		"home has Fable":                {changes{stop("s1", state.StoppedSession{Hook: me, Model: "Fable"}), fable(10)}, wakes},
		"home has, its hook gave up":    {changes{stop("s1", state.StoppedSession{Hook: ended, Model: "Fable"}), fable(10)}, message},
		"one of two needs Fable":        {changes{itsHookWaits, stop("s2", state.StoppedSession{Hook: me, Model: "Fable"}), fable(100)}, model},
		"the other one a message":       {changes{itHasGivenUp, stop("s2", state.StoppedSession{Hook: me, Model: "Fable"}), fable(100)}, message},
		"nothing says that it does":     {changes{noHooks, fable(100)}, model},
	} {
		for _, near := range []bool{true, false} { // the reset
			for _, mode := range []string{"all", "important"} {
				e := newSwitchEnv(t)
				e.autoSwitch(t)
				e.resumeHooks(t)
				e.set(t, "notifications", mode)
				reset := time.Now().Add(4 * time.Hour)
				if near {
					reset = time.Now().Add(10 * time.Minute)
				}
				e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
					keyA: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 100, ResetsAt: reset}},
					keyB: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 10, ResetsAt: reset}}})
				for _, f := range c.change {
					f(t, e)
				}
				e.notes = nil
				for range 2 { // it holds for the next look too
					if err := e.a.autoSwitch(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				want, on, news := "Switched Claude Code from work to home.", keyB, c.goesOn == wakes || c.goesOn == ""
				if c.goesOn != "" {
					want += " A session stopped by the limit " + c.goesOn + "."
				}
				if near && !news {
					want, on, news = "work has room again at "+reset.Format("15:04")+", so baton stays on it. A session stopped by the limit goes on by itself then.", keyA, true
				}
				told := slices.Contains(e.notes, want)
				if *e.state(t).ActiveCode != on || told != (mode == "all" || !news) {
					t.Errorf("%s, near %v, notifications %s: Claude Code on %v, notes %q, want %q", name, near, mode, *e.state(t).ActiveCode, e.notes, want)
				}
			}
		}
	}
}

// endingKC ends a process when something is written to the Keychain.
type endingKC struct {
	*keychain.Fake
	hook *exec.Cmd
}

func (k endingKC) Set(service, account string, data []byte) error {
	k.hook.Process.Kill()
	k.hook.Wait()
	return k.Fake.Set(service, account, data)
}

// A hook can give up while baton is switching. Its session needs the user then.
func TestHookThatEndsDuringTheSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	e.resumeHooks(t)
	hook := exec.Command("sleep", "60")
	if err := hook.Start(); err != nil {
		t.Fatal(err)
	}
	e.a.KC = endingKC{e.kc, hook}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: at5h(100, 4*time.Hour), keyB: at5h(10, 4*time.Hour)})
	e.a.updateState(func(s *state.State) {
		s.StoppedSessions = map[string]state.StoppedSession{"s1": {Hook: hook.Process.Pid, Since: time.Now()}}
	})
	if err := e.a.autoSwitch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := "Switched Claude Code from work to home. A session stopped by the limit goes on when you send it a message."; !slices.Contains(e.notes, want) {
		t.Fatalf("notes %q, want %q", e.notes, want)
	}
}

// Before anything has stopped, baton can only go by whether auto-continue is set up.
func TestAutoContinueBeforeAnythingHasStopped(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, e *switchEnv)
		wakes  bool
	}{
		"all is set up":        {func(t *testing.T, e *switchEnv) {}, true},
		"auto-continue is off": {func(t *testing.T, e *switchEnv) { e.set(t, "autocontinue", "off") }, false},
		"there is no hook":     {func(t *testing.T, e *switchEnv) { claudeSettings(t, `{"env":{"`+doctor.AccountDialogEnv+`":"1"}}`) }, false},
		"hooks are turned off": {func(t *testing.T, e *switchEnv) {
			claudeSettings(t, strings.Replace(claudeSettings(t), `{`, `{"disableAllHooks":true,`, 1))
		}, false},
		"Claude Code asks first": {func(t *testing.T, e *switchEnv) {
			claudeSettings(t, strings.Replace(claudeSettings(t), `"1"`, `"0"`, 1))
		}, false},
	} {
		for _, near := range []bool{true, false} { // the reset
			e := newSwitchEnv(t)
			e.autoSwitch(t)
			e.resumeHooks(t)
			c.change(t, e)
			reset := time.Now().Add(4 * time.Hour)
			if near {
				reset = time.Now().Add(10 * time.Minute)
			}
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
				keyA: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 97, ResetsAt: reset}},
				keyB: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 10, ResetsAt: reset}}})
			e.notes = nil
			if err := e.a.autoSwitch(context.Background()); err != nil {
				t.Fatal(err)
			}
			const switched = "Switched Claude Code from work to home."
			want := switched
			if !c.wakes {
				want += " A session stopped by the limit goes on when you send it a message."
			}
			left := *e.state(t).ActiveCode == keyB
			if left != (c.wakes || !near) || left != slices.Contains(e.notes, want) {
				t.Errorf("%s, near %v: left %v, notes %q", name, near, left, e.notes)
			}
		}
	}
}

// What a hook noted is about a stop. Once there is room again its session may have gone on, unless the hook still waits, and
// a session that is closed doesn't go on at all.
func TestStoppedSessionsAreForgotten(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	ended := endedHook(t)
	e.a.updateState(func(s *state.State) {
		now := time.Now()
		s.StoppedSessions = map[string]state.StoppedSession{"waits": {Hook: os.Getpid(), Since: now}, "gave up": {Hook: ended, Since: now, Model: "Fable"}, "is closed": {Hook: ended, Since: now}}
	})
	e.terminals(t, "waits", "gave up")
	for _, c := range []struct {
		pct  float64
		left map[string]state.StoppedSession
	}{
		{100, map[string]state.StoppedSession{"waits": {Hook: os.Getpid()}, "gave up": {Model: "Fable"}}}, // another process can get that number
		{10, map[string]state.StoppedSession{"waits": {Hook: os.Getpid()}}},
	} {
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: at5h(c.pct, 4*time.Hour), keyB: at5h(100, 4*time.Hour)})
		if err := e.a.autoSwitch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if left := e.stopped(t); !maps.Equal(left, c.left) {
			t.Errorf("at %v%%: %+v, want %+v", c.pct, left, c.left)
		}
	}
}

func at5h(pct float64, resets time.Duration) state.Usage {
	return state.Usage{FetchedAt: time.Now(), FiveHour: &state.Window{Pct: pct, ResetsAt: time.Now().Add(resets)}}
}
