package app

import (
	"context"
	"database/sql"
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
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

var (
	keyA = state.AccountKey{AccountUUID: acctA, OrgUUID: orgA}
	keyB = state.AccountKey{AccountUUID: acctB, OrgUUID: orgB}
)

type switchEnv struct {
	*env
	dt    *fakeDesktop
	notes []string
	skew  time.Duration // added to the clock Tick schedules usage fetches by
}

// newSwitchEnv: accounts A ("work") and B ("home") saved; Code and Desktop on A; A is exhausted;
// B has a Desktop snapshot; Desktop running and the user idle.
func newSwitchEnv(t *testing.T) *switchEnv {
	t.Helper()
	e := &switchEnv{env: newEnv(t), dt: &fakeDesktop{running: true}}
	e.a.Desktop = e.dt
	e.a.Notify = func(s string) { wantTurkish(t, s); e.notes = append(e.notes, s) }
	e.a.now = func() time.Time { return time.Now().Add(e.skew) }
	e.a.idle = func() (time.Duration, error) { return time.Hour, nil }
	e.a.front = func() (bool, error) { return true, nil } // Desktop in front: the idle rule applies
	e.a.Configure("handoff", "on")
	oa := func(k state.AccountKey) map[string]any {
		return map[string]any{"accountUuid": k.AccountUUID, "organizationUuid": k.OrgUUID, "emailAddress": k.AccountUUID + "@x.com"}
	}
	e.a.Store.SaveAccounts([]state.Account{
		{Slot: 1, Key: keyA, Email: "a@x.com", Alias: "work", HasCode: true, HasDesktop: true, OAuthAccount: oa(keyA)},
		{Slot: 2, Key: keyB, Email: "b@x.com", Alias: "home", HasCode: true, HasDesktop: true, OAuthAccount: oa(keyB)},
	})
	exp := strconv.FormatInt(hour().UnixMilli(), 10)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(`{"accessToken":"at-B","refreshToken":"rt-B","expiresAt":`+exp+`}`))
	e.login(t, acctA, orgA, hour())
	e.desktopLogin(t, acctB)
	if err := desktop.Save(acctB); err != nil {
		t.Fatal(err)
	}
	e.desktopLogin(t, acctA)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {Limited: true, FiveHour: &state.Window{Pct: 100}}})
	e.a.Store.SaveState(state.State{ActiveCode: &keyA, ActiveDesktop: &keyA})
	return e
}

// pendingB puts the env in the state SwitchCode(B) leaves: Code on B, Desktop pending B.
func (e *switchEnv) pendingB(t *testing.T) {
	t.Helper()
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
}

func (e *env) state(t *testing.T) state.State {
	t.Helper()
	st, err := e.a.Store.State()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// desktopFiles snapshots Desktop's live login files, to assert they were not touched.
func desktopFiles(t *testing.T) string {
	return readFile(t, filepath.Join(paths.DesktopDir(), "config.json")) + "|" + readFile(t, filepath.Join(paths.DesktopDir(), "Cookies"))
}

func TestSwitchCodeThenDesktopWhenIdle(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	blob, _ := e.kc.Get("Claude Code-credentials", "tester")
	if !strings.Contains(string(blob), "rt-B") || !strings.Contains(string(blob), "mcpOAuth") {
		t.Fatalf("live blob = %s", blob)
	}
	if !strings.Contains(readFile(t, filepath.Join(e.dir, ".claude.json")), acctB) {
		t.Fatal("~/.claude.json not switched")
	}
	st := e.state(t)
	if *st.ActiveCode != keyB || st.PendingDesktop == nil || *st.PendingDesktop != keyB || time.Since(st.LastSwitch) > time.Minute {
		t.Fatalf("state after SwitchCode = %+v", st)
	}

	switched, reason, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || !switched || reason != "" {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	if e.dt.quits != 1 || e.dt.launches != 1 {
		t.Fatalf("quits=%d launches=%d", e.dt.quits, e.dt.launches)
	}
	if got := readFile(t, filepath.Join(paths.DesktopDir(), "Cookies")); got != "cookies-"+acctB {
		t.Fatalf("live Cookies = %q", got)
	}
	if got := readFile(t, filepath.Join(paths.Home(), "desktop", acctA, "Cookies")); got != "cookies-"+acctA {
		t.Fatalf("A snapshot Cookies = %q", got)
	}
	st = e.state(t)
	if st.ActiveDesktop == nil || *st.ActiveDesktop != keyB || st.PendingDesktop != nil || st.PendingReason != "" {
		t.Fatalf("state after TryDesktop = %+v", st)
	}
	if !slices.Contains(e.notes, "Switching Claude Desktop to home") ||
		!slices.Contains(e.notes, "Continue a chat from work? Pick it from the baton menu.") {
		t.Fatalf("notes = %q", e.notes)
	}
	if k, ok := e.a.HandoffOffer(); !ok || k != keyA {
		t.Fatal("handoff not offered for the previous account")
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err != nil {
		t.Fatal("nothing pending must be a no-op")
	}
}

func TestDesktopWaitsWhenBusy(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	dir := filepath.Join(paths.ClaudeHome(), "sessions")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "1.json"), []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`,"entrypoint":"claude-desktop","status":"busy"}`), 0o600)
	before := desktopFiles(t)

	switched, reason, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || switched || reason != "session busy" {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	if e.dt.quits != 0 || desktopFiles(t) != before {
		t.Fatal("Desktop touched while busy")
	}
	if st := e.state(t); st.PendingDesktop == nil || *st.PendingDesktop != keyB || st.PendingReason != "session busy" {
		t.Fatalf("state = %+v", st)
	}
}

func TestDesktopQuitRefusedLeavesFilesAndBacksOff(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.dt.quitErr = desktop.ErrQuitRefused
	before := desktopFiles(t)

	switched, reason, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || switched || !strings.HasPrefix(reason, "retrying at ") {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	if desktopFiles(t) != before || desktop.HasSnapshot(acctA) || e.dt.launches != 0 {
		t.Fatal("files touched or Desktop relaunched after a refused quit")
	}
	st := e.state(t)
	if st.PendingDesktop == nil || *st.PendingDesktop != keyB {
		t.Fatalf("pending lost: %+v", st)
	}
	if d := time.Until(st.DesktopBackoffUntil); d < 9*time.Minute || d > 10*time.Minute {
		t.Fatalf("backoff = %v", d)
	}
	want := "Claude Desktop didn't quit. The switch goes on once it has, and baton asks it again at " + st.DesktopBackoffUntil.Local().Format("15:04") + "."
	if !slices.Contains(e.notes, want) {
		t.Fatalf("notes = %q, want %q", e.notes, want)
	}

	// still backing off: no second quit attempt
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || !strings.HasPrefix(reason, "retrying at ") || e.dt.quits != 1 {
		t.Fatalf("backoff ignored: %v %q quits=%d", switched, reason, e.dt.quits)
	}
	// --now bypasses the backoff
	e.dt.quitErr = nil
	if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatalf("forced TryDesktop = %v %v", switched, err)
	}
	if st := e.state(t); !st.DesktopBackoffUntil.IsZero() || st.PendingDesktop != nil {
		t.Fatalf("state after forced switch = %+v", st)
	}
}

// Desktop quits only after baton's timeout (its dialog was answered late): the next tick finishes the switch and reopens
// it, without waiting for the retry. One that never quit and that the user closed later, after a retry saw it running,
// stays closed.
func TestDesktopThatQuitsLateIsReopened(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.dt.quitErr = desktop.ErrQuitRefused
	e.a.TryDesktop(context.Background(), false)
	e.dt.running, e.dt.quitErr = false, nil // it quits now
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 1)
	if st := e.state(t); st.RelaunchDesktop || st.QuitUnfinished {
		t.Fatalf("state = %+v", st)
	}

	e = newSwitchEnv(t)
	e.pendingB(t)
	e.dt.quitErr = desktop.ErrQuitRefused
	e.a.TryDesktop(context.Background(), false)
	e.endBackoff()
	e.a.idle = func() (time.Duration, error) { return 0, nil } // still running, and in use
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || reason != "you're active" {
		t.Fatalf("TryDesktop = %v %q", switched, reason)
	}
	e.dt.running = false // the user closes it
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil || e.dt.launches != 0 {
		t.Fatalf("TryDesktop = %v %v, launches %d", switched, err, e.dt.launches)
	}
}

// Only the wait for a quit is over once Desktop has quit. A step that fails after that is retried after its own backoff.
func TestFailureAfterALateQuitBacksOff(t *testing.T) {
	e := newSwitchEnv(t)
	repair := e.breakRestoreB(t)
	e.pendingB(t)
	e.dt.quitErr = desktop.ErrQuitRefused
	e.a.TryDesktop(context.Background(), false)
	e.dt.running, e.dt.quitErr = false, nil
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || reason != "Claude Desktop's switch failed" {
		t.Fatalf("TryDesktop = %v %q", switched, reason)
	}
	repair()
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || !strings.HasPrefix(reason, "retrying at ") {
		t.Fatalf("no backoff after a failed restore: %v %q", switched, reason)
	}
	e.endBackoff()
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}

// baton is told to stop (a logout, an update) while Desktop is still quitting. The next baton picks the switch up.
func TestBatonStopsWhileDesktopQuits(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	ctx, stop := context.WithCancel(context.Background())
	e.a.Desktop = &hookDesktop{fakeDesktop: e.dt, atQuit: stop}
	if switched, _, err := e.a.TryDesktop(ctx, false); switched || err != nil {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	if !e.dt.running || e.state(t).PendingDesktop == nil {
		t.Fatalf("running %v, state %+v", e.dt.running, e.state(t))
	}
	e.dt.running = false // it was nearly done
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("the next baton: %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}

func TestDesktopNotRunningSwapsWithoutLaunch(t *testing.T) {
	e := newSwitchEnv(t)
	e.dt.running = false
	e.a.idle = func() (time.Duration, error) { return 0, nil } // the restart rule must not matter
	e.pendingB(t)

	switched, _, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || !switched {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	if e.dt.quits != 0 || e.dt.launches != 0 {
		t.Fatalf("quits=%d launches=%d", e.dt.quits, e.dt.launches)
	}
	if got := readFile(t, filepath.Join(paths.DesktopDir(), "Cookies")); got != "cookies-"+acctB {
		t.Fatalf("live Cookies = %q", got)
	}
}

// Forced, the pre-check is skipped, so this exercises the post-quit guard.
func TestForeignDesktopLoginAborts(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.desktopLogin(t, "cccccccc-0000-0000-0000-000000000003")
	before := desktopFiles(t)

	switched, _, err := e.a.TryDesktop(context.Background(), true)
	if err != nil || switched {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	if desktopFiles(t) != before || desktop.HasSnapshot(acctA) || desktop.HasSnapshot("cccccccc-0000-0000-0000-000000000003") {
		t.Fatal("files touched for a foreign login")
	}
	if e.dt.quits != 1 || e.dt.launches != 1 {
		t.Fatalf("Desktop not relaunched: quits=%d launches=%d", e.dt.quits, e.dt.launches)
	}
	if !slices.Contains(e.notes, foreignDesktopMsg) {
		t.Fatalf("notes = %q", e.notes)
	}
	if st := e.state(t); st.PendingDesktop == nil || *st.ActiveDesktop != keyA {
		t.Fatalf("state = %+v", st)
	}
}

func TestDesktopRunningErrorFailsClosed(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.dt.runErr = errors.New("pgrep: boom")
	before := desktopFiles(t)

	switched, reason, err := e.a.TryDesktop(context.Background(), true)
	if err == nil || switched || reason == "" {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	if e.dt.quits != 0 || desktopFiles(t) != before {
		t.Fatal("Desktop touched when its state is unknown")
	}
	if st := e.state(t); st.PendingDesktop == nil || st.PendingReason != reason {
		t.Fatalf("state = %+v", st)
	}
}

func TestDesktopLoggedOutRestoresWithoutSave(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(`{"lastKnownAccountUuid":"`+acctA+`"}`), 0o600)

	switched, _, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || !switched {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	if desktop.HasSnapshot(acctA) {
		t.Fatal("a logged-out Desktop was saved")
	}
	if got := readFile(t, filepath.Join(paths.DesktopDir(), "Cookies")); got != "cookies-"+acctB {
		t.Fatalf("live Cookies = %q", got)
	}
}

func TestDesktopRestoreFailureStaysQuit(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	// an untagged snapshot dir makes Restore refuse, on both attempts
	os.Remove(filepath.Join(paths.Home(), "desktop", acctB, "account-uuid"))

	switched, _, err := e.a.TryDesktop(context.Background(), false)
	if err == nil || switched {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	if e.dt.launches != 0 {
		t.Fatal("Desktop relaunched on a half-restored login")
	}
	if st := e.state(t); st.PendingDesktop == nil || *st.PendingDesktop != keyB || *st.ActiveDesktop != keyA {
		t.Fatalf("state = %+v", st)
	}
	if !slices.Contains(e.notes, "Claude Desktop's switch failed. baton will retry.") {
		t.Fatalf("notes = %q", e.notes)
	}
	st := e.state(t)
	if !st.RelaunchDesktop || time.Until(st.DesktopBackoffUntil) < 9*time.Minute {
		t.Fatalf("no relaunch debt or backoff: %+v", st)
	}

	// Desktop is quit now, but the backoff still holds: no new attempt (and no new backup) every tick
	backups, _ := filepath.Glob(filepath.Join(paths.Home(), "backups", "*"))
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || !strings.HasPrefix(reason, "retrying at ") {
		t.Fatalf("during backoff: TryDesktop = %v %q %v", switched, reason, err)
	}
	if again, _ := filepath.Glob(filepath.Join(paths.Home(), "backups", "*")); len(again) != len(backups) {
		t.Fatal("a quit Desktop was retried during the backoff")
	}

	// once the snapshot is good and the backoff is over, the switch commits and Desktop comes back
	os.WriteFile(filepath.Join(paths.Home(), "desktop", acctB, "account-uuid"), []byte(acctB), 0o600)
	e.a.updateState(func(s *state.State) { s.DesktopBackoffUntil = time.Time{} })
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("retry: TryDesktop = %v %v", switched, err)
	}
	if st := e.state(t); e.dt.launches != 1 || st.RelaunchDesktop || *st.ActiveDesktop != keyB {
		t.Fatalf("launches=%d state=%+v", e.dt.launches, st)
	}
}

// A Desktop baton quit for a switch that went away meanwhile is relaunched, not left quit.
func TestDesktopRelaunchedWhenSwitchAbandoned(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	os.Remove(filepath.Join(paths.Home(), "desktop", acctB, "account-uuid"))
	if switched, _, _ := e.a.TryDesktop(context.Background(), false); switched || e.dt.running {
		t.Fatal("restore should fail and leave Desktop quit")
	}
	e.a.updateState(func(s *state.State) { s.ClearPending() })
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err != nil {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	if e.dt.launches != 1 || e.state(t).RelaunchDesktop {
		t.Fatalf("launches=%d relaunch=%v", e.dt.launches, e.state(t).RelaunchDesktop)
	}
}

// breakRestoreB makes a restore of B's Desktop login fail after Cookies was swapped; the returned func repairs it.
func (e *switchEnv) breakRestoreB(t *testing.T) (repair func()) {
	t.Helper()
	p := filepath.Join(paths.Home(), "desktop", acctB, "IndexedDB")
	if err := os.Mkdir(p, 0); err != nil {
		t.Fatal(err)
	}
	repair = func() { os.Chmod(p, 0o700) }
	t.Cleanup(repair)
	return repair
}

// halfRestored leaves Desktop's files half on B: its config names no account and its cookies are B's.
func (e *switchEnv) halfRestored(t *testing.T) (repair func()) {
	t.Helper()
	repair = e.breakRestoreB(t)
	e.pendingB(t)
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err == nil {
		t.Fatalf("restore should fail: %v %v", switched, err)
	}
	if cur, _ := desktop.CurrentAccountUUID(); cur != "" || !e.state(t).DesktopHalfRestored || e.dt.launches != 0 {
		t.Fatalf("not half-restored: cur %q, launches %d, state %+v", cur, e.dt.launches, e.state(t))
	}
	return repair
}

func (e *switchEnv) endBackoff() {
	e.a.updateState(func(s *state.State) { s.DesktopBackoffUntil = time.Time{} })
}

// wantDesktopOn checks that Desktop's files are uuid's whole login and that state agrees.
func (e *switchEnv) wantDesktopOn(t *testing.T, k state.AccountKey, launches int) {
	t.Helper()
	cur, signedIn, _ := desktop.LoginState(paths.DesktopDir())
	st := e.state(t)
	if cur != k.AccountUUID || !signedIn || readFile(t, filepath.Join(paths.DesktopDir(), "Cookies")) != "cookies-"+k.AccountUUID {
		t.Fatalf("Desktop on %q (signed in %v), want %s", cur, signedIn, k.AccountUUID)
	}
	if *st.ActiveDesktop != k || st.PendingDesktop != nil || st.DesktopHalfRestored || st.RelaunchDesktop || e.dt.launches != launches {
		t.Fatalf("launches %d, want %d; state = %+v", e.dt.launches, launches, st)
	}
}

// Switching back after a failed restore puts the old login back, whether or not Desktop was running.
func TestSwitchBackAfterHalfRestorePutsTheLoginBack(t *testing.T) {
	for _, running := range []bool{true, false} {
		e := newSwitchEnv(t)
		e.dt.running = running
		e.halfRestored(t)
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if switched, reason, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
			t.Fatalf("running %v: TryDesktop = %v %q %v", running, switched, reason, err)
		}
		launches := 0
		if running {
			launches = 1
		}
		e.wantDesktopOn(t, keyA, launches)
	}
}

// The pending switch goes away while Desktop is half-restored (its account was removed): Desktop is not started on
// that, and gets its old login back.
func TestHalfRestoredDesktopIsRepairedWithNothingPending(t *testing.T) {
	e := newSwitchEnv(t)
	e.halfRestored(t)
	e.a.updateState(func(s *state.State) { s.ClearPending(); s.DesktopDisabled = true })
	st := e.state(t)
	if _, _, err := e.a.nothingToSwitch(st, false); err != nil || e.dt.launches != 0 {
		t.Fatalf("started half-restored while paused: launches %d, %v", e.dt.launches, err)
	}
	e.endBackoff()
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyA, 1)
}

// baton died in the middle of a restore, with Desktop not running before: the next try finishes it.
func TestCrashDuringRestoreIsFinished(t *testing.T) {
	e := newSwitchEnv(t)
	e.dt.running = false
	repair := e.halfRestored(t)
	repair()
	e.a.updateState(func(s *state.State) { s.ClearPending(); s.DesktopBackoffUntil = time.Time{}; s.ActiveDesktop = &keyB })
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	e.wantDesktopOn(t, keyB, 0)
}

// baton died after a restore finished but before it was recorded: the next try, or the user switching again, still
// shares the Code tab sessions before Desktop opens.
func TestCrashAfterRestoreStillSharesSessions(t *testing.T) {
	for _, tc := range []struct{ relaunch, again bool }{{true, false}, {false, false}, {false, true}} {
		e := newSwitchEnv(t)
		e.dt.running = false
		e.pendingB(t)
		dir := filepath.Join(paths.DesktopDir(), "claude-code-sessions")
		os.MkdirAll(filepath.Join(dir, acctA, orgA), 0o700)
		os.WriteFile(filepath.Join(dir, acctA, orgA, "local_1.json"), []byte(`{"lastActivityAt":1}`), 0o600)
		e.a.updateState(func(s *state.State) { s.RelaunchDesktop, s.DesktopHalfRestored = tc.relaunch, true })
		if _, err := desktop.Restore(acctB); err != nil {
			t.Fatal(err)
		}
		if tc.again {
			e.pendingB(t)
		}
		if _, reason, err := e.a.TryDesktop(context.Background(), false); reason != "" || err != nil {
			t.Fatalf("%+v: TryDesktop = %q %v", tc, reason, err)
		}
		if _, err := os.Stat(filepath.Join(dir, acctB, orgB, "local_1.json")); err != nil {
			t.Fatalf("%+v: A's session is missing on B: %v", tc, err)
		}
		launches := 0
		if tc.relaunch {
			launches = 1
		}
		e.wantDesktopOn(t, keyB, launches)
	}
}

// The user opened Desktop on a half-restored login: it is on no account, so the repair doesn't wait for one to fill
// up or for the other to have room, but still for the user to be idle.
func TestHalfRestoredRepairSkipsTheLimits(t *testing.T) {
	full := state.Usage{FiveHour: &state.Window{Pct: 100, ResetsAt: time.Now().Add(time.Hour)}, Limited: true}
	for _, us := range []map[state.AccountKey]state.Usage{
		{keyA: {FiveHour: &state.Window{Pct: 5}}},
		{keyA: full, keyB: full},
	} {
		e := newSwitchEnv(t)
		e.autoPendingB(t)
		e.halfRestored(t)()
		e.a.updateState(func(s *state.State) { s.PendingManual, s.DesktopBackoffUntil = false, time.Time{} }) // as auto-switch left it
		e.a.Store.SaveUsage(us)
		e.dt.running = true
		e.a.idle = func() (time.Duration, error) { return 0, nil }
		if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || reason != "you're active" {
			t.Fatalf("active: TryDesktop = %v %q", switched, reason)
		}
		e.a.idle = func() (time.Duration, error) { return time.Hour, nil }
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
			t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
		}
		e.wantDesktopOn(t, keyB, 1)
	}
}

// Retries of a failing restore don't pile up copies of the half-restored login, and one that can't even make a copy
// (a full disk) never starts Desktop on it.
func TestFailingRestoreRetries(t *testing.T) {
	e := newSwitchEnv(t)
	repair := e.halfRestored(t)
	for range 3 {
		e.endBackoff()
		if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err == nil {
			t.Fatalf("TryDesktop = %v %v", switched, err)
		}
	}
	if got, _ := filepath.Glob(filepath.Join(paths.Home(), "backups", "*")); len(got) != 0 {
		t.Fatalf("backups = %v", got)
	}
	// the user opened Desktop meanwhile: whatever it holds now is copied first, and that fails
	e.dt.running = true
	os.WriteFile(filepath.Join(paths.Home(), "backups"), nil, 0o600)
	e.endBackoff()
	launches := e.dt.launches
	if switched, _, err := e.a.TryDesktop(context.Background(), true); switched || err == nil || e.dt.launches != launches {
		t.Fatalf("TryDesktop = %v %v, launches %d", switched, err, e.dt.launches)
	}
	os.Remove(filepath.Join(paths.Home(), "backups"))
	repair()
	e.endBackoff()
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	e.wantDesktopOn(t, keyB, 1)
	if got := readFile(t, filepath.Join(paths.Home(), "desktop", acctA, "Cookies")); got != "cookies-"+acctA {
		t.Fatalf("A's snapshot = %q", got)
	}
}

// A step that fails before Desktop's files are touched reopens Desktop once and backs off.
func TestDesktopSaveFailureBacksOff(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	os.Chmod(filepath.Join(paths.DesktopDir(), "Cookies"), 0)
	for range 2 {
		if switched, _, _ := e.a.TryDesktop(context.Background(), false); switched {
			t.Fatal("switched without saving the old login")
		}
	}
	if e.dt.quits != 1 || e.dt.launches != 1 {
		t.Fatalf("quits %d, launches %d", e.dt.quits, e.dt.launches)
	}
}

func TestSwitchCodeNoDesktopPendingWhenDisabled(t *testing.T) {
	e := newSwitchEnv(t)
	st := e.state(t)
	st.DesktopDisabled = true
	e.a.Store.SaveState(st)
	e.pendingB(t)
	if st := e.state(t); st.PendingDesktop != nil || *st.ActiveCode != keyB {
		t.Fatalf("state = %+v", st)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), true); switched || err != nil || e.dt.quits != 0 {
		t.Fatal("Desktop touched while disabled")
	}
}

// A switch elsewhere while Desktop switching is paused drops the older pending one: it would otherwise move Desktop to
// an account the user has left, days later.
func TestSwitchWhilePausedDropsAnOlderPendingSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.a.updateState(func(s *state.State) { s.DesktopDisabled, s.DesktopDisabledReason = true, "Desktop config" })
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil { // the same target stays pending
		t.Fatal(err)
	}
	if st := e.state(t); st.PendingDesktop == nil {
		t.Fatal("pending switch to the same account dropped")
	}
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	before := desktopFiles(t)
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || e.dt.quits != 0 || desktopFiles(t) != before { // the checks pass again
		t.Fatalf("Desktop moved: %v %v quits=%d", switched, err, e.dt.quits)
	}
	if st := e.state(t); st.PendingDesktop != nil || *st.ActiveCode != keyA || *st.ActiveDesktop != keyA {
		t.Fatalf("state = %+v", st)
	}
}

func TestBestTargetSkipsActive(t *testing.T) {
	e := newSwitchEnv(t)
	k, err := e.a.BestTarget()
	if err == nil {
		t.Fatalf("B has no usage yet, got %v", k)
	}
	// 90% is inside auto-switch's hysteresis band but still a manual candidate
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {}, keyB: {FiveHour: &state.Window{Pct: 90}}})
	if k, err := e.a.BestTarget(); err != nil || k != keyB {
		t.Fatalf("BestTarget = %v %v", k, err)
	}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyB: {FiveHour: &state.Window{Pct: 95}}})
	if _, err := e.a.BestTarget(); err == nil {
		t.Fatal("an account at the threshold was picked")
	}
}

func TestForeignDesktopLoginNoQuitWithoutForce(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.desktopLogin(t, "cccccccc-0000-0000-0000-000000000003")
	before := desktopFiles(t)

	for range 2 {
		switched, reason, err := e.a.TryDesktop(context.Background(), false)
		if err != nil || switched || reason != foreignDesktopMsg {
			t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
		}
	}
	if e.dt.quits != 0 || e.dt.launches != 0 || desktopFiles(t) != before {
		t.Fatal("Desktop quit or touched for a foreign login")
	}
	if n := slices.Index(e.notes, foreignDesktopMsg); n < 0 || slices.Contains(e.notes[n+1:], foreignDesktopMsg) {
		t.Fatalf("want exactly one foreign notification, notes = %q", e.notes)
	}
	if st := e.state(t); st.PendingDesktop == nil || st.PendingReason != foreignDesktopMsg {
		t.Fatalf("state = %+v", st)
	}
}

func TestDesktopSwitchLockHeld(t *testing.T) {
	defer func(d time.Duration) { desktopLockWait = d }(desktopLockWait)
	desktopLockWait = 100 * time.Millisecond
	e := newSwitchEnv(t)
	e.pendingB(t)
	unlock, ok, err := e.a.Store.TryLock("desktop.lock")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	before := desktopFiles(t)
	switched, reason, err := e.a.TryDesktop(context.Background(), true)
	if err != nil || switched || reason != "another Desktop switch is running" {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	if e.dt.quits != 0 || desktopFiles(t) != before {
		t.Fatal("Desktop touched while another switch holds the lock")
	}
	unlock()
	if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatalf("after unlock: %v %v", switched, err)
	}
}

// "Switch Desktop now", clicked while a switch before the limit still waits for Desktop to quit: from then on it is the
// user's own switch, which waits for no limit.
func TestForcedDesktopSwitchDuringAnEarlyOne(t *testing.T) {
	defer func(d time.Duration) { desktopLockWait = d }(desktopLockWait)
	desktopLockWait = 100 * time.Millisecond
	e := newSwitchEnv(t)
	e.nearLimit(t)
	e.set(t, "notice", "off")
	e.dt.quitErr = desktop.ErrQuitRefused
	e.a.Desktop = &hookDesktop{fakeDesktop: e.dt, atQuit: func() {
		e.a.TryDesktop(context.Background(), false)
		if st := e.state(t); st.PendingManual || st.PendingReason != "" {
			t.Errorf("nobody asked for it: state %+v", st)
		}
		e.a.PostponeDesktop() // and changed their mind
		if switched, reason, err := e.a.TryDesktop(context.Background(), true); switched || err != nil || reason != "another Desktop switch is running" {
			t.Errorf("clicked: %v %q %v", switched, reason, err)
		}
		if st := e.state(t); st.PendingReason != "another Desktop switch is running" { // what the menu shows
			t.Errorf("the menu says %q", st.PendingReason)
		}
	}}
	e.a.TryDesktop(context.Background(), false)
	st := e.state(t)
	if want := "Claude Desktop didn't quit. The switch goes on once it has, and baton asks it again at " + st.DesktopBackoffUntil.Local().Format("15:04") + "."; !st.PendingManual || !slices.Contains(e.notes, want) {
		t.Fatalf("notes %q, state %+v", e.notes, st)
	}
	e.endBackoff()
	e.dt.quitErr = nil
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("%v %q %v", switched, reason, err)
	}
}

// A daemon tick that is only checking Desktop holds the lock for a moment: "switch now" must not give up on that.
func TestForcedDesktopSwitchOutlastsATick(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	unlock, ok, err := e.a.Store.TryLock("desktop.lock")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err != nil {
		t.Fatalf("not forced: %v %v", switched, err)
	}
	time.AfterFunc(200*time.Millisecond, unlock)
	if switched, reason, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
}

func TestDesktopQuitErrorBacksOff(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.dt.quitErr = errors.New("osascript failed")
	before := desktopFiles(t)

	switched, reason, err := e.a.TryDesktop(context.Background(), false)
	if err == nil || switched || !strings.HasPrefix(reason, "retrying at ") {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	st := e.state(t)
	if time.Until(st.DesktopBackoffUntil) < 9*time.Minute || st.PendingDesktop == nil || desktopFiles(t) != before {
		t.Fatalf("no backoff or files touched: %+v", st)
	}
	e.notes = nil
	if switched, _, _ := e.a.TryDesktop(context.Background(), false); switched || e.dt.quits != 1 || len(e.notes) != 0 {
		t.Fatalf("second poll quit again or re-notified: quits=%d notes=%q", e.dt.quits, e.notes)
	}
}

func TestSwitchCodeInterruptedSwapExplains(t *testing.T) {
	e := newSwitchEnv(t)
	os.WriteFile(filepath.Join(paths.Home(), "swap-journal.json"), []byte("{not json"), 0o600)
	err := e.a.SwitchCode(context.Background(), keyB)
	if !errors.Is(err, codeauth.ErrSwapInterrupted) || !strings.Contains(err.Error(), "claude /login") {
		t.Fatalf("err = %v", err)
	}
	if st := e.state(t); *st.ActiveCode != keyA || st.PendingDesktop != nil {
		t.Fatalf("state changed: %+v", st)
	}
}

func TestSwitchCodeJournalCleanupCountsAsDone(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.swap = func(keychain.Keychain, state.AccountKey, state.AccountKey, map[string]any) error {
		return fmt.Errorf("%w: remove journal: busy", codeauth.ErrJournalCleanup)
	}
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.ActiveCode != keyB || st.PendingDesktop == nil {
		t.Fatalf("state = %+v", st)
	}
}

func TestDesktopAdoptsManagedHandLogin(t *testing.T) {
	// SwitchCode: no ActiveDesktop, Desktop signed in to A by hand -> A adopted, pending B.
	e := newSwitchEnv(t)
	e.a.Store.SaveState(state.State{ActiveCode: &keyA})
	e.pendingB(t)
	if st := e.state(t); st.ActiveDesktop == nil || *st.ActiveDesktop != keyA || *st.PendingDesktop != keyB {
		t.Fatalf("SwitchCode did not adopt: %+v", st)
	}

	// TryDesktop: ActiveDesktop A, but Desktop was signed in to B by hand -> it is there already: no restart, and
	// nothing is filed under A.
	e = newSwitchEnv(t)
	e.pendingB(t)
	e.desktopLogin(t, acctB)
	os.WriteFile(filepath.Join(paths.DesktopDir(), "Cookies"), []byte("cookies-hand"), 0o600)
	check := state.LoginCheck{To: keyA, At: time.Now()} // the next tick's business
	e.a.updateState(func(s *state.State) { s.LoginCheck = &check })
	switched, _, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || switched || e.dt.quits != 0 {
		t.Fatalf("TryDesktop = %v %v, quits %d", switched, err, e.dt.quits)
	}
	if desktop.HasSnapshot(acctA) {
		t.Fatal("B's login was filed under A")
	}
	if got := readFile(t, filepath.Join(paths.DesktopDir(), "Cookies")); got != "cookies-hand" {
		t.Fatalf("live Cookies = %q", got)
	}
	if st := e.state(t); *st.ActiveDesktop != keyB || st.PendingDesktop != nil || st.LoginCheck == nil || st.LoginCheck.To != keyA {
		t.Fatalf("state = %+v", st)
	}
}

// The user signs both apps in to B by hand: baton follows both, and a switch to A moves both and keeps B's new login.
func TestSwitchAfterSigningInToBothByHand(t *testing.T) {
	e := newSwitchEnv(t)
	e.kc.Set("baton", acctA+":"+orgA+":code", []byte(credsJSON("at-A", hour())))
	if err := desktop.Save(acctA); err != nil {
		t.Fatal(err)
	}
	e.login(t, acctB, orgB, hour())
	e.desktopLogin(t, acctB)
	os.WriteFile(filepath.Join(paths.DesktopDir(), "Cookies"), []byte("cookies-hand"), 0o600)
	e.a.followDesktop()
	if st := e.state(t); *st.ActiveDesktop != keyB {
		t.Fatalf("ActiveDesktop = %v", st.ActiveDesktop)
	}
	e.a.updateState(func(s *state.State) { s.ActiveDesktop = &keyA }) // no tick ran: the switch must see it itself
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyA, 1)
	if got := readFile(t, filepath.Join(paths.Home(), "desktop", acctB, "Cookies")); got != "cookies-hand" {
		t.Fatalf("B's snapshot = %q", got)
	}
}

// A signed-out Desktop that still names its last account is on no account: the switch goes ahead.
func TestSignedOutDesktopIsNotFollowed(t *testing.T) {
	e := newSwitchEnv(t)
	os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(`{"lastKnownAccountUuid":"`+acctB+`"}`), 0o600)
	e.a.followDesktop()
	if st := e.state(t); *st.ActiveDesktop != keyA {
		t.Fatalf("ActiveDesktop = %v", st.ActiveDesktop)
	}
	e.pendingB(t)
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %v", switched, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}

// autoPendingB is pendingB done by auto-switch, which it turns on, rather than the user.
func (e *switchEnv) autoPendingB(t *testing.T) {
	t.Helper()
	e.autoSwitch(t)
	if err := e.a.switchCode(context.Background(), keyB, &autoFrom{code: keyA, lastSwitch: e.state(t).LastSwitch}, false); err != nil {
		t.Fatal(err)
	}
}

// After an automatic switch, Desktop restarts only when its account is actually limited, not merely over the
// auto-switch threshold.
func TestDesktopRestartsOnlyWhenLimited(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoPendingB(t)
	for _, u := range []state.Usage{
		{FiveHour: &state.Window{Pct: 97}}, // over 95%, still has room
		{FiveHour: &state.Window{Pct: 100, ResetsAt: time.Now().Add(-time.Minute)}, Limited: true}, // the window has reset since
	} {
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: u})
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || reason != "account still has room" {
			t.Fatalf("usage %+v: TryDesktop = %v %q %v", u, switched, reason, err)
		}
	}
	if e.dt.quits != 0 {
		t.Fatal("Desktop restarted while its account had room")
	}
	// a failed fetch keeps the last reading: still at 100% until its reset
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 100, ResetsAt: time.Now().Add(time.Hour)}, Limited: true, Err: "HTTP 429"}})
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("limited: TryDesktop = %v %q %v", switched, reason, err)
	}
}

// An automatic switch doesn't restart Desktop onto an account that is full as well; one the user asked for does.
func TestAutoDesktopSwitchWaitsWhileTheTargetIsFull(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "notice", "2m")
	e.autoPendingB(t)
	full := state.Usage{FiveHour: &state.Window{Pct: 100, ResetsAt: time.Now().Add(time.Hour)}, Limited: true}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: full, keyB: full})
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || reason != "the other account is out of room too" || e.dt.quits != 0 || len(e.notes) != 0 {
		t.Fatalf("TryDesktop = %v %q %v, quits %d, notes %q", switched, reason, err, e.dt.quits, e.notes)
	}
	e.set(t, "notice", "off")
	reset := full
	reset.FiveHour = &state.Window{Pct: 100, ResetsAt: time.Now().Add(-time.Minute)}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: full, keyB: reset}) // B has room again
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("after the reset: TryDesktop = %v %q %v", switched, reason, err)
	}

	e = newSwitchEnv(t)
	e.pendingB(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: full, keyB: full})
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("manual: TryDesktop = %v %q %v", switched, reason, err)
	}
}

// The user's own switch moves Desktop without waiting for its account to run out, but still waits for a busy
// session and for the notice, and only gives the notice once nothing else holds the restart back.
func TestManualSwitchDoesNotWaitForTheLimit(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "notice", "2m")
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 10}}})
	e.autoPendingB(t)
	e.pendingB(t) // the user asks for the switch auto-switch already queued
	if !e.state(t).PendingManual {
		t.Fatal("manual switch not recorded")
	}

	dir := filepath.Join(paths.ClaudeHome(), "sessions")
	os.MkdirAll(dir, 0o700)
	busy := filepath.Join(dir, "1.json")
	os.WriteFile(busy, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`,"entrypoint":"claude-desktop","status":"busy"}`), 0o600)
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || reason != "session busy" || len(e.notes) != 0 {
		t.Fatalf("busy: TryDesktop = %v %q, notes %q", switched, reason, e.notes)
	}
	os.Remove(busy)
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || !strings.HasPrefix(reason, "switching at ") {
		t.Fatalf("notice: TryDesktop = %v %q", switched, reason)
	}
	if want := "Claude Desktop will switch to home in about 2 minutes, when you're idle. Postpone it from the baton menu."; !slices.Contains(e.notes, want) {
		t.Fatalf("notes = %q", e.notes)
	}
	e.a.updateState(func(s *state.State) { s.NoticeSince = time.Now().Add(-3 * time.Minute) }) // the notice ran out
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("after the notice: TryDesktop = %v %q %v", switched, reason, err)
	}
}

// Desktop's account can fill up hours after Code switched: the 2-minute notice must still run from when the user
// is told, not from when the switch became pending.
func TestDesktopNoticeRunsFromTheWarning(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "notice", "2m")
	e.pendingB(t)
	e.a.updateState(func(s *state.State) { s.PendingSince = time.Now().Add(-3 * time.Hour) })
	if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || !strings.HasPrefix(reason, "switching at ") {
		t.Fatalf("restarted without a warning: TryDesktop = %v %q", switched, reason)
	}
	if len(e.notes) == 0 || !strings.Contains(e.notes[len(e.notes)-1], "will switch to home in about 2 minutes") {
		t.Fatalf("notes = %q", e.notes)
	}
	if switched, _, _ := e.a.TryDesktop(context.Background(), false); switched {
		t.Fatal("restarted before the notice ran out")
	}
}

// Auto-switch decides on state read without the lock: what the user did since then wins, silently.
func TestAutoSwitchYieldsToTheUser(t *testing.T) {
	for name, meanwhile := range map[string]func(s *state.State){
		"switched by hand":       func(s *state.State) { s.LastSwitch = time.Now() },
		"auto-switch turned off": func(s *state.State) { s.AutoSwitch = false },
	} {
		e := newSwitchEnv(t)
		e.autoSwitch(t)
		before := e.state(t)
		e.a.updateState(meanwhile)
		if err := e.a.switchCode(context.Background(), keyB, &autoFrom{code: keyA, lastSwitch: before.LastSwitch}, false); !errors.Is(err, errOvertaken) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if st := e.state(t); *st.ActiveCode != keyA || st.PendingDesktop != nil {
			t.Fatalf("%s: state = %+v", name, st)
		}
		if !strings.Contains(readFile(t, filepath.Join(e.dir, ".claude.json")), acctA) {
			t.Fatalf("%s: Claude Code moved", name)
		}
	}
}

// Code moving between two orgs of one account leaves Desktop alone: its login is per account.
func TestSameAccountOtherOrgNeedsNoDesktopSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	keyA2 := state.AccountKey{AccountUUID: acctA, OrgUUID: "org-a2"}
	accts, _ := e.a.Store.Accounts()
	accts = append(accts, state.Account{Slot: 3, Key: keyA2, Email: "a@x.com", HasCode: true, HasDesktop: true,
		OAuthAccount: map[string]any{"accountUuid": acctA, "organizationUuid": "org-a2", "emailAddress": "a@x.com"}})
	e.a.Store.SaveAccounts(accts)
	e.kc.Set("baton", acctA+":org-a2:code", []byte(credsJSON("at-A2", hour())))
	e.a.updateState(func(s *state.State) { s.PendingDesktop, s.PendingSince = &keyB, time.Now() }) // stale

	if err := e.a.SwitchCode(context.Background(), keyA2); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.ActiveCode != keyA2 || st.PendingDesktop != nil {
		t.Fatalf("state = %+v", st)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || e.dt.quits != 0 {
		t.Fatal("Desktop restarted for another org of the same account")
	}
}

// Unsaved Desktop login copies go after 30 days; the first-run backup and anything unrecognized stay.
func TestPruneBackups(t *testing.T) {
	newEnv(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(paths.Home(), "backups")
	old := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339)
	recent := now.Add(-29 * 24 * time.Hour).Format(time.RFC3339)
	names := map[string]bool{ // name: kept
		old + "-unsaved-" + acctA:    false,
		old + "-unsaved-unknown":     false,
		recent + "-unsaved-" + acctA: true,
		old + "-chats":               false, // records of deleted chats
		recent + "-chats":            true,
		old:                          true, // the first-run backup
		"notes-unsaved-x":            true,
	}
	for n := range names {
		os.MkdirAll(filepath.Join(dir, n, "Cookies"), 0o700)
	}
	if err := pruneBackups(now, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	for n, kept := range names {
		if _, err := os.Stat(filepath.Join(dir, n)); (err == nil) != kept {
			t.Errorf("%s: kept = %v, want %v", n, err == nil, kept)
		}
	}
	os.RemoveAll(dir)
	if err := pruneBackups(now, 30*24*time.Hour); err != nil {
		t.Fatalf("no backups dir: %v", err)
	}
}

// What a Desktop switch did to the chat list is in the log, without a title or an account name.
func TestDesktopSwitchLogsTheChatList(t *testing.T) {
	e := newSwitchEnv(t)
	buf := e.captureLog()
	for i := range 20 {
		p := filepath.Join(paths.DesktopDir(), "claude-code-sessions", acctA, orgA, fmt.Sprintf("local_%d.json", i))
		writeAll(t, map[string]string{p: `{"lastActivityAt":1,"title":"secret plan"}`})
	}
	e.pendingB(t)
	if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatal(switched, err)
	}
	b := filepath.Join(paths.DesktopDir(), "claude-code-sessions", acctB, orgB)
	os.RemoveAll(b) // all 20 at once
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatal(switched, err)
	}
	if n, _ := filepath.Glob(filepath.Join(b, "local_*.json")); len(n) != 20 {
		t.Fatalf("B's list has %d chats, want 20", len(n))
	}
	if got := buf.String(); !strings.Contains(got, "20 chats were missing from one account's Code tab list at once: put them back") || strings.Contains(got, "secret") {
		t.Fatalf("log = %q", got)
	}
}

// A Desktop login baton can't save (no token cache) is backed up before it is replaced, not destroyed.
func TestDesktopUnsavedLoginBackedUp(t *testing.T) {
	for _, c := range []struct{ cfg, dir string }{
		{`{"lastKnownAccountUuid":"` + acctA + `"}`, "-unsaved-" + acctA},
		{`{}`, "-unsaved-unknown"},
	} {
		e := newSwitchEnv(t)
		e.pendingB(t)
		os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(c.cfg), 0o600)

		if switched, _, err := e.a.TryDesktop(context.Background(), false); err != nil || !switched {
			t.Fatalf("TryDesktop = %v %v", switched, err)
		}
		got, _ := filepath.Glob(filepath.Join(paths.Home(), "backups", "*"+c.dir, "Cookies"))
		if len(got) != 1 || readFile(t, got[0]) != "cookies-"+acctA {
			t.Fatalf("%s: backup = %v", c.cfg, got)
		}
		if readFile(t, filepath.Join(paths.DesktopDir(), "Cookies")) != "cookies-"+acctB {
			t.Fatal("not switched")
		}
	}
}

// The menu bar app holds a refreshed login for B it couldn't save: a switch from another process (baton switch in
// Terminal, with nothing in memory) must not install B's out-of-date saved copy.
func TestSwitchRefusesAnAccountTheDaemonHasNotSaved(t *testing.T) {
	e := newSwitchEnv(t)
	markUnsaved(keyB)
	if err := e.a.SwitchCode(context.Background(), keyB); err == nil || !strings.Contains(err.Error(), "hasn't saved") {
		t.Fatalf("err = %v", err)
	}
	if st := e.state(t); *st.ActiveCode != keyA {
		t.Fatal("switched anyway")
	}
	clearUnsaved(keyB)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
}

// The user ran /login as another account in Claude Code and no daemon tick has noticed yet.
func TestSwitchStartsFromTheAccountClaudeCodeIsOn(t *testing.T) {
	setup := func(t *testing.T) *switchEnv {
		e := newSwitchEnv(t)
		e.kc.Set("baton", acctA+":"+orgA+":code", []byte(credsJSON("at-A", hour())))
		return e
	}
	blob := func(e *switchEnv) string { b, _ := e.kc.Get("Claude Code-credentials", "tester"); return string(b) }

	t.Run("back to the account baton remembers", func(t *testing.T) {
		e := setup(t)
		e.login(t, acctB, orgB, hour())
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if st := e.state(t); *st.ActiveCode != keyA || st.LastSwitch.IsZero() || e.configAcct() != acctA || !strings.Contains(blob(e), "at-A") {
			t.Fatalf("Claude Code not moved to A: %+v", st)
		}
		if c, err := codeauth.Load(e.kc, keyB); err != nil || c.AccessToken != "at-"+acctB {
			t.Fatalf("B's new login not saved: %v", err)
		}
	})
	t.Run("already there", func(t *testing.T) {
		e := setup(t)
		e.login(t, acctB, orgB, hour())
		if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
			t.Fatal(err)
		}
		if st := e.state(t); *st.ActiveCode != keyB || !st.LastSwitch.IsZero() || !strings.Contains(blob(e), "at-"+acctB) {
			t.Fatalf("state = %+v", st)
		}
	})
	t.Run("not saved in baton", func(t *testing.T) {
		e := setup(t)
		e.login(t, "cccccccc-0000-0000-0000-000000000003", "org-c", hour())
		before := blob(e)
		for _, to := range []state.AccountKey{keyA, keyB} {
			err := e.a.SwitchCode(context.Background(), to)
			if !errors.Is(err, codeauth.ErrForeignLogin) || !strings.Contains(err.Error(), "Run baton add") {
				t.Fatalf("SwitchCode = %v", err)
			}
		}
		if blob(e) != before || *e.state(t).ActiveCode != keyA {
			t.Fatal("an unsaved login was replaced")
		}
	})
}

func TestHoldUntested(t *testing.T) {
	ok := []doctor.Check{{Name: "Desktop folder", OK: true}, {Name: doctor.DesktopVersionCheck, Warn: true}, {Name: "Desktop cookie format", OK: true}}
	if why := holdUntested("20.1.0", ok); why != "" {
		t.Fatalf("all other checks pass, want no hold, got %q", why)
	}
	warn := append(ok, doctor.Check{Name: "Desktop cookie key", Warn: true, Detail: "can't read it"})
	if why := holdUntested("20.1.0", warn); !strings.Contains(why, "20.1.0 isn't tested yet") || !strings.Contains(why, "Desktop cookie key check didn't pass: can't read it") {
		t.Fatalf("a warning must hold the switch, got %q", why)
	}
}

func TestUntestedDesktopWaitsOnAWarning(t *testing.T) {
	version := func(v string) {
		plist := paths.DesktopInfoPlist()
		os.MkdirAll(filepath.Dir(plist), 0o700)
		os.WriteFile(plist, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>`+v+`</string></dict></plist>`), 0o600)
	}
	e := newSwitchEnv(t)
	e.pendingB(t)
	version("99.0.0")
	// the fake Desktop's Cookies isn't a real database, so the cookie checks warn
	switched, reason, err := e.a.TryDesktop(context.Background(), false)
	if err != nil || switched || !strings.Contains(reason, "99.0.0 isn't tested yet and the") {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), true); err != nil || !switched {
		t.Fatalf("Switch Desktop now = %v %v", switched, err)
	}

	// One that updates itself as it quits, which takes a while, isn't left closed until somebody opens it.
	e = newSwitchEnv(t)
	e.pendingB(t)
	version("1.0.0")
	e.dt.quitErr = desktop.ErrQuitRefused
	e.wantTry(t, "retrying at ")
	version("99.0.0")
	e.wantTry(t, "Claude Desktop 99.0.0 isn't tested yet")
	if e.dt.launches != 0 || !e.state(t).RelaunchDesktop {
		t.Fatalf("it still quits: %d launches, state %+v", e.dt.launches, e.state(t))
	}
	e.dt.running, e.dt.quitErr = false, nil
	for range 2 {
		e.wantTry(t, "Claude Desktop 99.0.0 isn't tested yet")
	}
	if !e.dt.running || e.dt.launches != 1 || e.dt.quits != 1 {
		t.Fatalf("running %v, %d launches, %d quits", e.dt.running, e.dt.launches, e.dt.quits)
	}
}

// baton switch must not say no account has room when auto-switch would move to one.
func TestBestTargetAgreesWithAutoSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	reset := time.Now().Add(3 * time.Hour)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
		keyA: {FiveHour: &state.Window{Pct: 100, ResetsAt: reset}, FetchedAt: time.Now()},
		keyB: {FiveHour: &state.Window{Pct: 3, ResetsAt: reset}, FetchedAt: time.Now().Add(-40 * time.Minute), Err: "HTTP 429", ReadFailed: true},
	})
	if k, err := e.a.BestTarget(); err != nil || k != keyB {
		t.Fatalf("BestTarget = %v %v", k, err)
	}
	e.set(t, "threshold", "80") // the user asked, and home has a fifth left
	for _, work := range []float64{100, 85} {
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: work, ResetsAt: reset}}, keyB: {FiveHour: &state.Window{Pct: 82, ResetsAt: reset}}})
		if k, err := e.a.BestTarget(); err != nil || k != keyB {
			t.Errorf("work at %v%%, over a low switch point: BestTarget = %v %v", work, k, err)
		}
	}
}

// Times saved while the Mac's clock was a day ahead must not hold Desktop back until the clock gets there.
func TestDesktopWaitsSavedByAWrongClockAreOver(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	tomorrow := time.Now().Add(24 * time.Hour)
	e.a.updateState(func(s *state.State) {
		s.DesktopBackoffUntil, s.PostponedUntil = tomorrow.Add(desktopBackoff), tomorrow.Add(30*time.Minute)
	})
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}

	e = newSwitchEnv(t)
	e.pendingB(t)
	e.set(t, "notice", "2m")
	e.a.updateState(func(s *state.State) { s.NoticeSince = tomorrow })
	if _, _, err := e.a.TryDesktop(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); st.NoticeSince.IsZero() || st.NoticeSince.After(time.Now()) {
		t.Fatalf("notice still dated %v", st.NoticeSince)
	}
}

// With Desktop's folder deleted there is no Desktop to switch: nothing stays pending and nothing is reported as failed.
func TestDesktopFolderGone(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.a.updateState(func(s *state.State) { s.RelaunchDesktop, s.DesktopHalfRestored = true, true })
	e.dt.running = false
	os.RemoveAll(paths.DesktopDir())
	e.notes = nil
	for range 2 { // what was pending goes; a later switch adds nothing
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || reason != "" || err != nil {
			t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
		}
		if st := e.state(t); st.PendingDesktop != nil || st.RelaunchDesktop || st.DesktopHalfRestored {
			t.Fatalf("state = %+v", st)
		}
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if st := e.state(t); st.PendingDesktop != nil {
			t.Fatalf("a Desktop switch is pending: %+v", st)
		}
	}
	// not even one to an account Desktop wasn't on
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); st.PendingDesktop != nil {
		t.Fatalf("a Desktop switch to B is pending: %+v", st)
	}
	if len(e.notes) != 0 || e.dt.launches != 0 {
		t.Fatalf("launches %d, notes %q", e.dt.launches, e.notes)
	}
	// installed again, it follows as usual
	os.MkdirAll(paths.DesktopDir(), 0o700)
	e.desktopLogin(t, acctA)
	e.pendingB(t)
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("TryDesktop = %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 0)
}

// The notice is given again when Desktop's account got room back and runs out a second time.
func TestDesktopNoticeAgainAfterAReset(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "notice", "2m")
	e.autoPendingB(t)
	try := func(want string) {
		t.Helper()
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || !strings.HasPrefix(reason, want) {
			t.Fatalf("TryDesktop = %v %q %v, want %q", switched, reason, err, want)
		}
	}
	try("switching at ")
	e.a.updateState(func(s *state.State) { s.NoticeSince = time.Now().Add(-26 * time.Hour) }) // yesterday
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 5}}})
	e.a.idle = func() (time.Duration, error) { return 0, nil } // the reset counts while the user is at it, too
	try("you're active")
	e.a.idle = func() (time.Duration, error) { return time.Hour, nil }
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 100}}})
	e.notes = nil
	try("switching at ")
	if len(e.notes) != 1 || !strings.Contains(e.notes[0], "in about 2 minutes") {
		t.Fatalf("notes = %q", e.notes)
	}
}

// chat puts a session with this status, since that long ago, in Desktop's Code tab.
func (e *switchEnv) chat(t *testing.T, id, status string, since time.Duration) {
	t.Helper()
	dir := filepath.Join(paths.ClaudeHome(), "sessions")
	os.MkdirAll(dir, 0o700)
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"entrypoint":"claude-desktop","status":%q,"statusUpdatedAt":%d}`,
		os.Getpid(), id, status, time.Now().Add(-since).UnixMilli())
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// terminals makes these the sessions open in a terminal.
func (e *switchEnv) terminals(t *testing.T, ids ...string) {
	t.Helper()
	dir := filepath.Join(paths.ClaudeHome(), "sessions")
	os.RemoveAll(dir)
	os.MkdirAll(dir, 0o700)
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(dir, id+".json"), fmt.Appendf(nil, `{"pid":%d,"sessionId":%q,"entrypoint":"cli","status":"idle"}`, os.Getpid(), id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A chat can wait for the user's answer for days, and Desktop's switch used to wait with it. At the limit the user is
// told, and has ten minutes.
func TestDesktopDoesNotWaitForeverForAnAnswer(t *testing.T) {
	for _, manual := range []bool{false, true} {
		e := newSwitchEnv(t)
		e.set(t, "notice", "2m")
		if manual {
			e.pendingB(t)
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 10}}}) // no limit needed
		} else {
			e.autoPendingB(t)
		}
		told := func(ago time.Duration) {
			e.a.updateState(func(s *state.State) { s.NoticeSince = time.Now().Add(-ago) })
		}
		waits := func(want int) { // want: how many notices the user has had by now
			t.Helper()
			had := len(e.notes)
			switched, reason, err := e.a.TryDesktop(context.Background(), false)
			at := e.state(t).NoticeSince.Add(10 * time.Minute).Local().Format("15:04")
			if switched || err != nil || reason != "switching at "+at || len(e.notes) != want {
				t.Fatalf("manual %v: %v %q %v, want until %s; notes %q", manual, switched, reason, err, at, e.notes)
			}
			if text := "A chat in Claude Desktop is waiting for your answer. Answer it by " + at + ", or Desktop switches to home without it. Postpone it from the baton menu."; want > had && e.notes[want-1] != text {
				t.Fatalf("notes = %q, want %q", e.notes, text)
			}
		}
		e.notes = nil
		e.chat(t, "1", "waiting", 8*time.Hour)
		waits(1)
		told(9 * time.Minute)
		waits(1)
		e.chat(t, "2", "waiting", time.Minute) // another question since: the user hears of it, and has ten minutes again
		waits(2)
		e.chat(t, "2", "waiting", 12*time.Minute)
		told(11 * time.Minute)
		e.chat(t, "3", "busy", time.Minute) // work goes on being waited for
		if switched, reason, _ := e.a.TryDesktop(context.Background(), false); switched || reason != "session busy" {
			t.Fatalf("busy: %v %q", switched, reason)
		}
		e.chat(t, "3", "idle", time.Minute)
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
			t.Fatalf("manual %v: %v %q %v", manual, switched, reason, err)
		}
	}
}

// Below the limit an automatic switch has time: the question stays open, and nobody is told anything.
func TestAnswerIsWaitedForWhileThereIsRoom(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "notice", "2m")
	e.autoPendingB(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 97}}})
	e.chat(t, "1", "waiting", 8*time.Hour)
	e.notes = nil
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || reason != "account still has room" || err != nil || len(e.notes) != 0 {
		t.Fatalf("%v %q %v, notes %q", switched, reason, err, e.notes)
	}
}

// nearLimit leaves Desktop's account at the switch point with an automatic switch to B waiting, and nothing going on.
func (e *switchEnv) nearLimit(t *testing.T) {
	t.Helper()
	e.set(t, "notice", "2m")
	e.autoSwitch(t)
	e.autoPendingB(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 97, ResetsAt: hour().Add(time.Hour)}},
		keyB: {FiveHour: &state.Window{Pct: 20}}})
	e.chat(t, "1", "idle", 10*time.Minute)
	e.notes = nil
}

// Before its account is full Desktop switches only when that disturbs nothing: nobody at the Mac, every chat done for a
// while, no command running. And it is only asked to quit, so it can still say no.
func TestDesktopSwitchesBeforeTheLimitAtAQuietMoment(t *testing.T) {
	e := newSwitchEnv(t)
	e.nearLimit(t)
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || !strings.HasPrefix(reason, "switching at ") || len(e.notes) != 1 {
		t.Fatalf("%v %q %v, notes %q", switched, reason, err, e.notes)
	}
	e.a.updateState(func(s *state.State) { s.NoticeSince = time.Now().Add(-3 * time.Minute) })
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("%v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 1)
	if !slices.Equal(e.dt.forced, []bool{false}) {
		t.Fatalf("quits forced: %v", e.dt.forced)
	}

	for name, c := range map[string]struct {
		disturb func(e *switchEnv)
		reason  string
	}{
		"the user was at the Mac 4 minutes ago": {func(e *switchEnv) { e.a.idle = func() (time.Duration, error) { return 4 * time.Minute, nil } }, "waiting for a quiet moment"},
		"in another app just now": {func(e *switchEnv) {
			e.a.idle = func() (time.Duration, error) { return 0, nil }
			e.a.front = func() (bool, error) { return false, nil }
		}, "waiting for a quiet moment"},
		"a chat finished 4 minutes ago":       {func(e *switchEnv) { e.chat(t, "2", "idle", 4*time.Minute) }, "waiting for a quiet moment"},
		"a chat waits for an answer":          {func(e *switchEnv) { e.chat(t, "2", "waiting", time.Hour) }, "waiting for a quiet moment"},
		"a chat's command runs on":            {func(e *switchEnv) { e.chat(t, "2", "shell", time.Hour) }, "waiting for a quiet moment"},
		"a command runs":                      {func(e *switchEnv) { e.dt.commands = 1 }, "waiting for a quiet moment"},
		"baton can't tell if a command runs":  {func(e *switchEnv) { e.dt.cmdErr = errors.New("ps failed") }, "waiting for a quiet moment"},
		"a chat is busy":                      {func(e *switchEnv) { e.chat(t, "2", "busy", time.Hour) }, "session busy"},
		"the other account is filling up too": {func(e *switchEnv) { e.setPct(keyB, 88) }, "account still has room"},
		"auto-switch was turned off since":    {func(e *switchEnv) { e.a.Configure("autoswitch", "off") }, ""},
	} {
		e := newSwitchEnv(t)
		e.nearLimit(t)
		c.disturb(e)
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || reason != c.reason || len(e.notes) != 0 || e.dt.quits != 0 {
			t.Errorf("%s: %v %q %v, notes %q", name, switched, reason, err, e.notes)
		}
	}
}

// setPct sets one account's 5-hour usage, and leaves the others'.
func (e *switchEnv) setPct(k state.AccountKey, pct float64) {
	us, _ := e.a.Store.Usage()
	us[k] = state.Usage{FiveHour: &state.Window{Pct: pct, ResetsAt: hour().Add(time.Hour)}}
	e.a.Store.SaveUsage(us)
}

// The user comes back after the notice: it is over with the quiet moment, and the next one brings its own.
func TestQuietMomentPasses(t *testing.T) {
	e := newSwitchEnv(t)
	e.nearLimit(t)
	try := func(want string, notices int) {
		t.Helper()
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || !strings.HasPrefix(reason, want) || len(e.notes) != notices {
			t.Fatalf("%v %q %v, want %q; notes %q", switched, reason, err, want, e.notes)
		}
	}
	try("switching at ", 1)
	idle := e.a.idle
	e.a.idle = func() (time.Duration, error) { return 0, nil }
	try("you're active", 1)
	e.a.idle = idle
	try("switching at ", 2)
	if since := e.state(t).NoticeSince; time.Since(since) > time.Minute {
		t.Fatalf("the notice still runs from %v", since)
	}
	// the account fills up during the notice: that is the same notice, and now Desktop has to go
	e.a.updateState(func(s *state.State) { s.NoticeSince = time.Now().Add(-3 * time.Minute) })
	e.setPct(keyA, 100)
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil || !slices.Equal(e.dt.forced, []bool{true}) {
		t.Fatalf("%v %q %v, quits forced %v", switched, reason, err, e.dt.forced)
	}
}

// Desktop asks the user before it ends work, and nobody answers. baton doesn't bring that question up again and again:
// the next try comes with the limit.
func TestDesktopIsAskedOnceBeforeTheLimit(t *testing.T) {
	e := newSwitchEnv(t)
	e.nearLimit(t)
	e.set(t, "notice", "off")
	e.dt.quitErr = desktop.ErrQuitRefused
	e.a.TryDesktop(context.Background(), false)
	if want := "Claude Desktop didn't quit. The switch goes on once it has, and baton asks it again when its account is full."; e.dt.quits != 1 || !slices.Contains(e.notes, want) {
		t.Fatalf("quits %d, notes %q", e.dt.quits, e.notes)
	}
	e.endBackoff()
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || reason != "account still has room" || e.dt.quits != 1 {
		t.Fatalf("%v %q %v, quits %d", switched, reason, err, e.dt.quits)
	}
	e.a.updateState(func(s *state.State) { s.ClearPending(); s.PendingDesktop = &keyB }) // the next switch gets a try of its own
	e.a.TryDesktop(context.Background(), false)
	e.endBackoff()
	e.setPct(keyA, 100)
	e.dt.quitErr = nil
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("%v %q %v", switched, reason, err)
	}
	if !slices.Equal(e.dt.forced, []bool{false, false, true}) {
		t.Fatalf("quits forced: %v", e.dt.forced)
	}
}

// A restart ends what runs in Desktop besides its chats, so the notice says so while there is time to postpone it.
func TestNoticeNamesRunningCommands(t *testing.T) {
	for n, want := range map[int]string{
		0: "when you're idle. Postpone it from the baton menu.",
		1: "when you're idle. 1 command running in it will stop. Postpone it from the baton menu.",
		3: "when you're idle. 3 commands running in it will stop. Postpone it from the baton menu.",
	} {
		e := newSwitchEnv(t)
		e.set(t, "notice", "2m")
		e.autoPendingB(t)
		e.dt.commands, e.notes = n, nil
		e.a.TryDesktop(context.Background(), false)
		if len(e.notes) != 1 || !strings.HasSuffix(e.notes[0], want) {
			t.Errorf("%d commands: %q", n, e.notes)
		}
	}
}

// signInEnds gives the saved Desktop login of an account a cookie that ends at at.
func (e *switchEnv) signInEnds(t *testing.T, uuid string, at time.Time) {
	t.Helper()
	p := filepath.Join(paths.Home(), "desktop", uuid, "Cookies")
	os.Remove(p)
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`create table cookies(host_key text, name text, expires_utc integer)`); err != nil {
		t.Fatal(err)
	}
	db.Exec(`insert into cookies values('.claude.ai', 'sessionKey', ?)`, at.UnixMicro()+11644473600*1000000)
}

// noLoginB leaves Desktop without a saved login for B: it would come up at its login page.
func (e *switchEnv) noLoginB(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(paths.Home(), "desktop", acctB)); err != nil {
		t.Fatal(err)
	}
}

// Desktop goes to an account it was never signed in to only when the user says so: a login page is no use to anybody
// who isn't there, and a chat that waits at the limit goes on by itself where it is.
func TestDesktopIsntTakenToItsLoginPage(t *testing.T) {
	const signIn = "Desktop needs you to sign in to home"
	const told = "Claude Desktop needs you to sign in to home, so it stays where it is. Switch it now and sign in there once: " +
		"from then on baton switches it by itself. It's Switch Desktop now in the baton menu."
	stays := func(e *switchEnv, reason string, notes ...string) {
		t.Helper()
		before := desktopFiles(t)
		switched, why, err := e.a.TryDesktop(context.Background(), false)
		if switched || err != nil || why != reason || e.state(t).PendingReason != reason {
			t.Fatalf("%v %q %v, want %q", switched, why, err, reason)
		}
		if e.dt.quits != 0 || desktopFiles(t) != before || !slices.Equal(e.notes, notes) {
			t.Fatalf("quits %d, notes %q", e.dt.quits, e.notes)
		}
	}
	start := func() *switchEnv {
		e := newSwitchEnv(t)
		e.autoSwitch(t)
		e.autoPendingB(t)
		e.noLoginB(t)
		e.notes = nil
		return e
	}

	e := start()
	stays(e, signIn, told)
	stays(e, signIn, told) // once is enough
	if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil || e.dt.launches != 1 || *e.state(t).ActiveDesktop != keyB {
		t.Fatalf("Switch Desktop now: %v %v, launches %d", switched, err, e.dt.launches)
	}

	e = start() // the login baton saved no longer works
	accts, _ := e.a.Store.Accounts()
	accts[1].HasDesktop = false
	e.a.Store.SaveAccounts(accts)
	e.desktopLogin(t, acctB)
	desktop.Save(acctB)
	e.desktopLogin(t, acctA)
	stays(e, signIn, told)

	e = newSwitchEnv(t) // nor does one that nobody has used for four weeks
	e.autoPendingB(t)
	e.signInEnds(t, acctB, time.Now().Add(-time.Hour))
	e.notes = nil
	stays(e, signIn, told)
	e.signInEnds(t, acctB, time.Now().Add(time.Hour))
	if switched, why, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("a login that still works: %v %q %v", switched, why, err)
	}

	e = start() // nobody has to hear about it while Desktop's own account has room, also at the switch point
	e.setPct(keyA, 97)
	e.setPct(keyB, 10)
	stays(e, "account still has room")
	e = start() // nor while the other one has none
	e.setPct(keyB, 100)
	stays(e, "the other account is out of room too")

	e = start() // Desktop is quit: the user would find the login page when they open it
	e.dt.running = false
	stays(e, signIn)
	if e.dt.launches != 0 {
		t.Fatal("opened a Desktop the user had quit")
	}
	e.a.updateState(func(s *state.State) { s.RelaunchDesktop = true }) // baton had quit it, for a switch that went elsewhere since
	stays(e, signIn)
	if e.dt.launches != 1 || e.state(t).RelaunchDesktop {
		t.Fatalf("launches %d, state %+v", e.dt.launches, e.state(t))
	}

	e = newSwitchEnv(t) // the user asked for B
	e.pendingB(t)
	e.noLoginB(t)
	if switched, why, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("%v %q %v", switched, why, err)
	}
}

// threeAccounts puts Desktop on A, which is full, and Claude Code on B. C has room, and Desktop has a login for it.
func (e *switchEnv) threeAccounts(t *testing.T) (keyC state.AccountKey) {
	t.Helper()
	keyC = state.AccountKey{AccountUUID: "cccccccc-0000-0000-0000-000000000003", OrgUUID: "org-c"}
	e.autoSwitch(t)
	e.desktopLogin(t, keyC.AccountUUID)
	desktop.Save(keyC.AccountUUID)
	e.desktopLogin(t, acctA)
	accts, _ := e.a.Store.Accounts()
	e.a.Store.SaveAccounts(append(accts, state.Account{Slot: 3, Key: keyC, Email: "c@x.com", HasCode: true, HasDesktop: true}))
	e.setPct(keyB, 10)
	e.setPct(keyC, 40)
	e.a.updateState(func(s *state.State) { s.ActiveCode = &keyB }) // Claude Code moved on, Desktop was put back on A
	return keyC
}

// Desktop's own account ran out, and Desktop goes to one it can come up signed in to. So does a switch that was waiting
// for another one, whose login has ended since.
func TestDesktopGoesWhereItsLoginWorks(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		e := newSwitchEnv(t)
		keyC := e.threeAccounts(t)
		if waiting {
			e.a.updateState(func(s *state.State) { s.PendingDesktop, s.PendingSince = &keyB, time.Now().Add(-time.Hour) })
		}
		e.signInEnds(t, acctB, time.Now().Add(-time.Hour))
		if err := e.a.autoSwitch(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.wantDesktopOn(t, keyC, 1)
	}
}

// Desktop waits to leave A, and Claude Code moves on: Desktop follows it there, and has been waiting all along.
func TestDesktopKeepsWaitingForANewTarget(t *testing.T) {
	e := newSwitchEnv(t)
	keyC := e.threeAccounts(t)
	e.kc.Set("baton", keyC.AccountUUID+":"+keyC.OrgUUID+":code", []byte(credsJSON("at-C", hour())))
	accts, _ := e.a.Store.Accounts()
	accts[2].OAuthAccount = map[string]any{"accountUuid": keyC.AccountUUID, "organizationUuid": keyC.OrgUUID, "emailAddress": "c@x.com"}
	e.a.Store.SaveAccounts(accts)
	e.pendingB(t)
	since := time.Now().Add(-time.Hour)
	e.a.updateState(func(s *state.State) { s.PendingSince = since })
	if err := e.a.SwitchCode(context.Background(), keyC); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.PendingDesktop != keyC || !st.PendingSince.Equal(since) {
		t.Fatalf("to %v since %v", st.PendingDesktop, st.PendingSince)
	}
}

const (
	desktopStarts = "2026-12-23 04:50:44 [info] Starting app {"
	atLoginPage   = "2026-12-23 04:50:46 [info] [signin] window 1 at the login page (stepUp: no; reauth=1: no; from=logout: no)"
	leftSignIn    = "2026-12-23 04:52:12 [info] [signin] window 1 left the sign in pages"
)

func signedIn(k state.AccountKey) string {
	return "2026-12-23 04:52:12 [info] [LocalSessionManager] Initialization succeeded — accountId=" + k.AccountUUID + ", orgId=" + k.OrgUUID + ", existingSessions=0"
}

func desktopLogs(t *testing.T, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(paths.DesktopLog(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString(strings.Join(lines, "\n") + "\n")
}

// says adds lines to Desktop's log and lets a tick see them. It returns what the user was told in it.
func (e *switchEnv) says(t *testing.T, lines ...string) []string {
	t.Helper()
	desktopLogs(t, lines...)
	e.notes = nil
	e.tickAt(t, 0)
	return e.notes
}

func (e *switchEnv) hasDesktop(t *testing.T, k state.AccountKey) bool {
	t.Helper()
	accts, err := e.a.Store.Accounts()
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == k && x.HasDesktop })
}

// A login can stop working while it is put away. Desktop comes up at its login page then: the user is told, and baton
// doesn't take Desktop there again by itself until they have signed in.
func TestSwitchChecksThatTheLoginHeld(t *testing.T) {
	start := func() *switchEnv {
		e := newSwitchEnv(t)
		api := &fakeAPI{usage: map[string]int{"at-" + acctA: 100, "at-B": 10}}
		api.serve(t, e)
		e.says(t, desktopStarts, atLoginPage) // before the switch: none of its business
		e.autoSwitch(t)
		e.tickAt(t, 0)
		e.wantDesktopOn(t, keyB, 1)
		return e
	}
	backToA := func(e *switchEnv) {
		t.Helper()
		e.setPct(keyA, 0)
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if switched, why, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
			t.Fatalf("back to A: %v %q %v", switched, why, err)
		}
		e.wantDesktopOn(t, keyA, 2)
	}

	e := start()
	if n := e.says(t); len(n) != 0 || e.state(t).LoginCheck == nil {
		t.Fatalf("Desktop hasn't said anything yet: notes %q, state %+v", n, e.state(t).LoginCheck)
	}
	if n := e.says(t, desktopStarts, signedIn(keyB)); len(n) != 0 || e.state(t).LoginCheck != nil || !e.hasDesktop(t, keyB) {
		t.Fatalf("it held: notes %q, state %+v", n, e.state(t).LoginCheck)
	}
	backToA(e)
	if !e.hasDesktop(t, keyB) {
		t.Fatal("a login that works was left out")
	}

	const told = "Claude Desktop came up at its login page. Sign in to home there once: from then on baton switches it by itself."
	e = start()
	if n := e.says(t, desktopStarts); len(n) != 0 || e.state(t).LoginCheck == nil {
		t.Fatalf("still opening: notes %q, state %+v", n, e.state(t).LoginCheck)
	}
	if n := e.says(t, atLoginPage); !slices.Equal(n, []string{told}) || e.hasDesktop(t, keyB) {
		t.Fatalf("notes %q", n)
	}
	e.a.notified = nil // long ago
	if n := e.says(t); len(n) != 0 {
		t.Fatalf("told again: %q", n)
	}
	backToA(e) // nobody signed in
	if e.hasDesktop(t, keyB) {
		t.Fatal("the login that doesn't work counts as saved")
	}
	e.says(t, desktopStarts, signedIn(keyA))
	e.setPct(keyA, 100)
	e.autoPendingB(t)
	if switched, why, err := e.a.TryDesktop(context.Background(), false); switched || err != nil || why != "Desktop needs you to sign in to home" {
		t.Fatalf("taken there again: %v %q %v", switched, why, err)
	}

	e = start()
	e.says(t, desktopStarts, atLoginPage)
	if n := e.says(t, leftSignIn, signedIn(keyB)); len(n) != 0 || e.state(t).LoginCheck != nil {
		t.Fatalf("signed in: notes %q, state %+v", n, e.state(t).LoginCheck)
	}
	backToA(e)
	if !e.hasDesktop(t, keyB) {
		t.Fatal("the new login wasn't kept")
	}

	// All of it before the next tick has looked.
	e = start()
	e.says(t, desktopStarts, atLoginPage)
	desktopLogs(t, leftSignIn, signedIn(keyB))
	backToA(e)
	if !e.hasDesktop(t, keyB) {
		t.Fatal("the login the user just renewed wasn't kept")
	}
	e = start()
	desktopLogs(t, desktopStarts, atLoginPage)
	e.notes = nil
	backToA(e)
	if e.hasDesktop(t, keyB) || slices.Contains(e.notes, told) { // that page is gone
		t.Fatalf("left the login page at once: B's login counts as saved: %v, notes %q", e.hasDesktop(t, keyB), e.notes)
	}

	e = start() // they switch away from that page, but take it back while Desktop quits
	desktopLogs(t, desktopStarts, atLoginPage)
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	e.a.Desktop = &hookDesktop{fakeDesktop: e.dt, atQuit: func() { e.a.SwitchCode(context.Background(), keyB) }}
	if switched, why, err := e.a.TryDesktop(context.Background(), true); switched || err != nil || why != changedMeanwhile {
		t.Fatalf("%v %q %v", switched, why, err)
	}
	if n := e.says(t, desktopStarts, atLoginPage); !slices.Contains(n, told) || e.hasDesktop(t, keyB) {
		t.Fatalf("back at the login page: notes %q", n)
	}

	for _, seen := range []bool{false, true} { // putting A's login back fails before it has begun
		e = start()
		desktopLogs(t, desktopStarts, atLoginPage)
		if seen {
			e.says(t)
		}
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		tag := filepath.Join(paths.Home(), "desktop", acctA, "account-uuid")
		was, _ := os.ReadFile(tag)
		os.Remove(tag)
		if switched, _, err := e.a.TryDesktop(context.Background(), true); switched || err == nil || e.state(t).DesktopHalfRestored {
			t.Fatalf("the restore should refuse: %v %v", switched, err)
		}
		os.WriteFile(tag, was, 0o600)
		if switched, why, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
			t.Fatalf("%v %q %v", switched, why, err)
		}
		if e.hasDesktop(t, keyB) {
			t.Fatalf("B's login, which doesn't work, counts as saved (seen before: %v)", seen)
		}
	}

	e = start() // they signed in to another account there
	if e.says(t, desktopStarts, atLoginPage, leftSignIn, signedIn(keyA)); e.hasDesktop(t, keyB) || e.state(t).LoginCheck != nil {
		t.Fatalf("B's login counts as working: %+v", e.state(t).LoginCheck)
	}

	for _, said := range [][]string{nil, {desktopStarts, atLoginPage}} { // baton dies once it has put A's login back
		e = start()
		desktopLogs(t, said...)
		e.dt.running = false
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if _, err := desktop.Restore(acctA); err != nil {
			t.Fatal(err)
		}
		if _, reason, err := e.a.TryDesktop(context.Background(), false); reason != "" || err != nil {
			t.Fatalf("%q %v", reason, err)
		}
		if n := e.says(t, desktopStarts, signedIn(keyA)); len(n) != 0 || e.hasDesktop(t, keyB) != (said == nil) || e.state(t).LoginCheck != nil {
			t.Fatalf("Desktop had said %q: B's login counts as working: %v, notes %q, state %+v", said, e.hasDesktop(t, keyB), n, e.state(t).LoginCheck)
		}
	}

	e = start() // putting A's login back fails, and the user signs in to A by hand
	e.dt.running = false
	p := filepath.Join(paths.Home(), "desktop", acctA, "IndexedDB")
	os.Mkdir(p, 0)
	defer os.Chmod(p, 0o700)
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err == nil || !e.state(t).DesktopHalfRestored {
		t.Fatalf("the restore should fail: %v %v", switched, err)
	}
	e.desktopLogin(t, acctA)
	if n := e.says(t, desktopStarts, atLoginPage, leftSignIn, signedIn(keyA)); slices.Contains(n, told) || !e.hasDesktop(t, keyB) {
		t.Fatalf("B's login counts as dead: notes %q", n)
	}

	e = start() // a Desktop that doesn't say: baton stops asking after a day
	e.a.updateState(func(s *state.State) { s.LoginCheck.At = time.Now().Add(-25 * time.Hour) })
	if n := e.says(t, desktopStarts); len(n) != 0 || e.state(t).LoginCheck != nil || !e.hasDesktop(t, keyB) {
		t.Fatalf("notes %q, state %+v", n, e.state(t).LoginCheck)
	}
}

// In the app the notice has buttons for what the menu offers; then the text doesn't name the menu.
func TestDesktopNoticeWithButtons(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "notice", "2m")
	e.pendingB(t)
	e.notes = nil
	var asked []string
	e.a.NotifyDesktop = func(text, later string) bool {
		wantTurkish(t, text, later)
		asked = append(asked, text+" ["+later+"]")
		return true
	}
	if _, reason, err := e.a.TryDesktop(context.Background(), false); !strings.HasPrefix(reason, "switching at ") || err != nil {
		t.Fatalf("%q %v", reason, err)
	}
	if len(e.notes) != 0 || !slices.Equal(asked, []string{"Claude Desktop will switch to home in about 2 minutes, when you're idle. [Wait 30 Minutes]"}) {
		t.Fatalf("asked %q, notes %q", asked, e.notes)
	}
	e.a.NotifyDesktop = func(string, string) bool { return false } // not running from the app: no buttons
	e.a.updateState(func(s *state.State) { s.NoticeSince = time.Time{} })
	if _, _, err := e.a.TryDesktop(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.notes, []string{"Claude Desktop will switch to home in about 2 minutes, when you're idle. Postpone it from the baton menu."}) {
		t.Fatalf("notes %q", e.notes)
	}
}

// hookDesktop runs a func once, the first time Desktop is looked at (atLook), while it quits (atQuit) or as it is
// opened (atLaunch).
type hookDesktop struct {
	*fakeDesktop
	atLook, atQuit, atLaunch func()
}

func (h *hookDesktop) Launch() error {
	if f := h.atLaunch; f != nil {
		h.atLaunch = nil
		f()
	}
	return h.fakeDesktop.Launch()
}

func (h *hookDesktop) Running() (bool, error) {
	if f := h.atLook; f != nil {
		h.atLook = nil
		f()
	}
	return h.fakeDesktop.Running()
}

func (h *hookDesktop) Quit(ctx context.Context, force bool) error {
	if f := h.atQuit; f != nil {
		h.atQuit = nil
		f()
	}
	return h.fakeDesktop.Quit(ctx, force)
}

// A Desktop switch the user takes back while it is starting, or while Desktop quits, doesn't go through any more.
func TestSwitchBackWhileDesktopSwitchStarts(t *testing.T) {
	for name, c := range map[string]struct {
		running, atQuit, remove bool
		quits, launches         int
	}{
		"before the quit":            {running: true},
		"Desktop closed":             {},
		"during the quit":            {running: true, atQuit: true, quits: 1, launches: 1},
		"during the quit, B removed": {running: true, atQuit: true, remove: true, quits: 1, launches: 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			e.pendingB(t)
			e.dt.running = c.running
			h := &hookDesktop{fakeDesktop: e.dt}
			back := func() {
				if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
					t.Error(err)
				}
				if c.remove {
					if err := e.a.Remove("home"); err != nil {
						t.Error(err)
					}
				}
			}
			if c.atQuit {
				h.atQuit = back
			} else {
				h.atLook = back
			}
			e.a.Desktop = h
			if switched, _, err := e.a.TryDesktop(context.Background(), true); switched || err != nil {
				t.Fatalf("TryDesktop = %v %v", switched, err)
			}
			if _, _, err := e.a.TryDesktop(context.Background(), false); err != nil { // the next tick
				t.Fatal(err)
			}
			if *e.state(t).ActiveCode != keyA || e.dt.quits != c.quits || e.dt.running != c.running {
				t.Fatalf("quits %d, running %v, state %+v", e.dt.quits, e.dt.running, e.state(t))
			}
			e.wantDesktopOn(t, keyA, c.launches)
		})
	}
}

// Desktop goes on by itself after the reset too, so an automatic restart just before it gains nothing.
func TestDesktopStaysWhenTheResetIsNear(t *testing.T) {
	for _, c := range []struct {
		in     time.Duration
		manual bool
		stays  bool
	}{{10 * time.Minute, false, true}, {20 * time.Minute, false, false}, {10 * time.Minute, true, false}} {
		e := newSwitchEnv(t)
		e.set(t, "notice", "2m")
		if c.manual {
			e.pendingB(t)
			e.set(t, "notice", "off")
		} else {
			e.autoPendingB(t)
		}
		reset := time.Now().Add(c.in)
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 100, ResetsAt: reset}}})
		e.notes = nil
		switched, reason, err := e.a.TryDesktop(context.Background(), false)
		if stays := reason == "room again at "+reset.Local().Format("15:04"); stays != c.stays || stays && (switched || len(e.notes) != 0) || err != nil {
			t.Errorf("reset in %v, asked for by the user %v: %v %q %v, notes %q", c.in, c.manual, switched, reason, err, e.notes)
		}
	}
}

// `baton switch --now` typed in Desktop's Code tab: quitting Desktop would end that baton halfway through the switch.
func TestSwitchTypedInsideDesktopIsLeftToTheDaemon(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoPendingB(t)
	before := desktopFiles(t)
	e.dt.inside, e.notes = true, nil

	e.setPct(keyA, 100)
	if _, reason, _ := e.a.TryDesktop(context.Background(), false); !strings.HasPrefix(reason, "it runs this session") || e.state(t).PendingManual {
		t.Fatalf("baton's own switch: %q, state %+v", reason, e.state(t))
	}
	e.setPct(keyA, 40) // room left: only an asked-for switch goes on
	e.a.PostponeDesktop()
	switched, reason, err := e.a.TryDesktop(context.Background(), true)
	if switched || err != nil || reason != "it runs this session, so it has to be done from outside: open baton, or run this in Terminal" {
		t.Fatalf("no daemon: %v %q %v", switched, reason, err)
	}
	unlock, ok, err := e.a.Store.TryLock("daemon.lock") // the menu bar app runs
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	defer unlock()
	switched, reason, err = e.a.TryDesktop(context.Background(), true)
	if switched || err != nil || reason != "it runs this session, so baton does it from the menu bar once no session is busy" {
		t.Fatalf("with the daemon: %v %q %v", switched, reason, err)
	}
	if st := e.state(t); e.dt.quits != 0 || desktopFiles(t) != before || len(e.notes) != 0 || st.RelaunchDesktop || st.PendingDesktop == nil || !st.PendingManual {
		t.Fatalf("quits %d, notes %q, state %+v", e.dt.quits, e.notes, st)
	}

	e.dt.inside = false // the daemon isn't inside Desktop
	if switched, reason, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatalf("the daemon: %v %q %v", switched, reason, err)
	}
}

// It was taken back while that baton looked: nothing is left that would make the next switch count as the user's.
func TestSwitchTypedInsideDesktopIsTakenBack(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.dt.inside = true
	e.a.Desktop = &hookDesktop{fakeDesktop: e.dt, atLook: func() {
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Error(err)
		}
	}}
	if switched, reason, err := e.a.TryDesktop(context.Background(), true); switched || err != nil || reason != changedMeanwhile {
		t.Fatalf("%v %q %v", switched, reason, err)
	}
	if st := e.state(t); st.PendingDesktop != nil || st.PendingManual {
		t.Fatalf("state %+v", st)
	}
}
