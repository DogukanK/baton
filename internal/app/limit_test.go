package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

func TestClaudeHookMarksActiveAccountFull(t *testing.T) {
	e := newSwitchEnv(t)
	reset := time.Now().Add(3 * time.Hour)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 80, ResetsAt: reset}}})

	for _, in := range []string{`not json`, `{"hook_event_name":"Stop"}`, `{"hook_event_name":"StopFailure","error":"server_error"}`} {
		if err := e.a.ClaudeHook(strings.NewReader(in)); err != nil {
			t.Fatal(err)
		}
		if u := e.usage(t)[keyA]; u.FiveHour.Pct != 80 {
			t.Fatalf("%s changed usage: %+v", in, u)
		}
	}
	if err := e.a.ClaudeHook(strings.NewReader(`{"hook_event_name":"StopFailure","error":"rate_limit"}`)); err != nil {
		t.Fatal(err)
	}
	u := e.usage(t)[keyA]
	if u.FiveHour.Pct != 100 || !u.FiveHour.ResetsAt.Equal(reset) || !engine.Limited(u, time.Now()) {
		t.Fatalf("usage = %+v", u)
	}
	// the mark that outlives a good reading lasts at most staleAfter, not until the 3h reset
	if d := time.Until(u.HitUntil); d > staleAfter || d < staleAfter-time.Minute {
		t.Fatalf("HitUntil in %v", d)
	}
}

func TestLimitHitRightAfterSwitchIsIgnored(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if hit, err := e.a.LimitHit(time.Now(), false); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	hit, err := e.a.LimitHit(time.Now().Add(limitHitGrace), false)
	u := e.usage(t)[keyA]
	if !hit || err != nil || u.FiveHour == nil || u.FiveHour.Pct != 100 || u.FiveHour.ResetsAt.IsZero() {
		t.Fatalf("hit = %v %v, usage %+v", hit, err, u)
	}
}

// The usage endpoint can lag, or not show the limit Claude Code hit at all: the next reading must not undo the mark.
func TestLimitHitSurvivesALowerReading(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 93, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 93, ResetsAt: time.Now().Add(time.Hour)}}})
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Time{} })
	if err := e.a.ClaudeHook(strings.NewReader(`{"hook_event_name":"StopFailure","error":"rate_limit"}`)); err != nil {
		t.Fatal(err)
	}
	e.skew += usageEvery
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u := e.usage(t)[keyA]; u.HitUntil.IsZero() {
		t.Fatalf("the reading erased the limit mark: %+v", u)
	}
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("no switch after Claude Code hit the limit at a 93%% reading: %+v", st)
	}
}

const stopRateLimit = `{"hook_event_name":"StopFailure","error":"rate_limit","session_id":"s1","cwd":"/tmp"}`

func shortResume(t *testing.T) {
	oldWait, oldPoll, oldSettle := resumeWait, resumePoll, resumeSettle
	resumeWait, resumePoll, resumeSettle = 300*time.Millisecond, 10*time.Millisecond, 0
	t.Cleanup(func() { resumeWait, resumePoll, resumeSettle = oldWait, oldPoll, oldSettle })
}

func TestResumeWakesOncePerSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.SetAutoContinue(true) // opt-in
	resumeWait = 5 * time.Second
	go func() { // the daemon switches while the hook waits
		time.Sleep(50 * time.Millisecond)
		e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
	}()
	msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
	if err != nil || msg != "baton switched Claude Code to home. Continue the task you were doing before the usage limit." {
		t.Fatalf("msg = %q, %v", msg, err)
	}
	// the woken session hits a limit again before another switch: no second wake
	resumeWait = 100 * time.Millisecond
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil {
		t.Fatalf("woke twice for one switch: %q, %v", msg, err)
	}
	// stopped again before another switch, it wakes on the next switch rather than giving up
	resumeWait = 5 * time.Second
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	}()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" || err != nil {
		t.Fatalf("not woken by the next switch: %q, %v", msg, err)
	}
	resumeWait = 100 * time.Millisecond
	// another session stopped by the same limit wakes too
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(strings.Replace(stopRateLimit, "s1", "s2", 1))); msg == "" {
		t.Fatal("second session not woken")
	}
	// a later switch wakes s1 again
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyA, time.Now() })
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); !strings.Contains(msg, "to work.") {
		t.Fatalf("msg = %q after a new switch", msg)
	}
}

func TestResumeLeavesSessionAlone(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.SetAutoContinue(true) // opt-in
	for _, in := range []string{`not json`, `{"hook_event_name":"StopFailure","error":"server_error","session_id":"s1"}`, `{"hook_event_name":"StopFailure","error":"rate_limit"}`} {
		if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(in)); msg != "" || err != nil {
			t.Fatalf("%s: %q, %v", in, msg, err)
		}
	}
	// no switch: times out quietly
	start := time.Now()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil {
		t.Fatalf("no switch: %q, %v", msg, err)
	}
	if d := time.Since(start); d < resumeWait {
		t.Fatalf("returned after %v, before the wait ran out", d)
	}
	// switched, but to an account that is full too
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" {
		t.Fatalf("woke on a full account: %q", msg)
	}
	// switched to room, but auto-continue is off
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	e.a.SetAutoContinue(false)
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" {
		t.Fatalf("woke with auto-continue off: %q", msg)
	}
	e.a.SetAutoContinue(true)
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" {
		t.Fatal("no wake with auto-continue back on")
	}
	// turned off while the hook waits: the next switch doesn't wake it
	resumeWait = 5 * time.Second
	done := make(chan struct{})
	defer func() { <-done }() // it still writes state.json once the hook is back
	go func() {
		defer close(done)
		time.Sleep(50 * time.Millisecond)
		e.a.SetAutoContinue(false)
		e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	}()
	start = time.Now()
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || time.Since(start) > time.Second {
		t.Fatalf("woke after auto-continue went off: %q after %v", msg, time.Since(start))
	}
}

func TestLimitHitWithLastSwitchAhead(t *testing.T) {
	e := newSwitchEnv(t)
	now := time.Now()
	// the hook waited for the store lock while a switch finished: still the old account's limit
	e.a.updateState(func(s *state.State) { s.LastSwitch = now.Add(5 * time.Second) })
	if hit, err := e.a.LimitHit(now, false); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	// saved while the clock was a day ahead
	e.a.updateState(func(s *state.State) { s.LastSwitch = now.Add(24 * time.Hour) })
	if hit, err := e.a.LimitHit(now, false); !hit || err != nil {
		t.Fatalf("limit dropped: %v %v", hit, err)
	}
}

// A session woken while Claude Code still uses the old account's cached login would stop again, for good.
func TestResumeWaitsForClaudeCodeToPickUpTheSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.SetAutoContinue(true)
	resumeWait, resumeSettle = 100*time.Millisecond, 400*time.Millisecond // a switch seen in time still gets its full delay
	at := time.Now()
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, at })
	msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
	if msg == "" || err != nil {
		t.Fatalf("not woken: %q, %v", msg, err)
	}
	if d := time.Since(at); d < resumeSettle {
		t.Fatalf("woken %v after the switch, want at least %v", d, resumeSettle)
	}
	// a switch dated far ahead (the clock was wrong) is not one to wake for, and must not keep the hook waiting
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now().Add(24 * time.Hour) })
	start := time.Now()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("msg = %q, %v after %v", msg, err, time.Since(start))
	}
}

func TestResumeFitsTheHookTimeout(t *testing.T) {
	if total := resumeWait + resumeSettle + resumePoll; total >= 300*time.Second {
		t.Fatalf("the hook may run %v, past the README's 300 s timeout", total)
	}
}

// After an automatic switch Claude Code is on B while Desktop finishes A. A limit hit in Desktop's Code tab is A's: it
// must let Desktop move to B, not mark B full. A session baton can't place counts as Claude Code's, as before.
func TestLimitHitInDesktopIsDesktopsAccount(t *testing.T) {
	for name, c := range map[string]struct {
		env, file string // CLAUDE_CODE_ENTRYPOINT, and the entrypoint in the session's own file
		desktop   bool
	}{
		"env":            {"claude-desktop", "", true},
		"session file":   {"", "claude-desktop", true},
		"terminal":       {"cli", "cli", false},
		"file beats env": {"claude-desktop", "cli", false},
		"can't tell":     {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			t.Setenv("CLAUDE_CODE_ENTRYPOINT", c.env)
			if c.file != "" {
				writeAll(t, map[string]string{filepath.Join(paths.ClaudeHome(), "sessions", "1.json"): fmt.Sprintf(`{"pid":%d,"sessionId":"s1","entrypoint":%q,"status":"idle"}`, os.Getpid(), c.file)})
			}
			e.autoPendingB(t)
			e.a.updateState(func(s *state.State) { s.AutoSwitch, s.LastSwitch = true, time.Now().Add(-time.Hour) })
			reset := time.Now().Add(3 * time.Hour)
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
				keyA: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 97, ResetsAt: reset}},
				keyB: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 10, ResetsAt: reset}}})
			if err := e.a.ClaudeHook(strings.NewReader(stopRateLimit)); err != nil {
				t.Fatal(err)
			}
			us := e.usage(t)
			if a, b := !us[keyA].HitUntil.IsZero(), !us[keyB].HitUntil.IsZero(); a != c.desktop || b == c.desktop {
				t.Fatalf("marked full: Desktop's account %v, Claude Code's %v", a, b)
			}
			if !c.desktop {
				return
			}
			if err := e.a.autoSwitch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if st := e.state(t); *st.ActiveCode != keyB || *st.ActiveDesktop != keyB || e.dt.quits != 1 {
				t.Fatalf("Code on %v, Desktop on %v (%d restarts), notes %q", *st.ActiveCode, *st.ActiveDesktop, e.dt.quits, e.notes)
			}
		})
	}
}

func TestLimitHitInDesktop(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	// right after a Claude Code switch it still counts: that switch didn't move the session
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
	if hit, err := e.a.LimitHit(time.Now(), true); !hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	if us := e.usage(t); !engine.Limited(us[keyA], time.Now()) || len(us) != 1 {
		t.Fatalf("usage = %+v", us)
	}
	// Desktop on no account baton knows: nothing to mark
	e.a.updateState(func(s *state.State) { s.ActiveDesktop = nil })
	if hit, err := e.a.LimitHit(time.Now(), true); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
}

// state.json names the account Desktop was on before a sign-in by hand.
func TestLimitHitAfterADesktopSignInByHand(t *testing.T) {
	for uuid, want := range map[string]*state.AccountKey{acctB: &keyB, "99999999-0000-0000-0000-000000000000": nil} {
		e := newSwitchEnv(t)
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
		e.desktopLogin(t, uuid)
		if hit, err := e.a.LimitHit(time.Now(), true); hit != (want != nil) || err != nil {
			t.Fatalf("%s: hit = %v %v", uuid, hit, err)
		}
		us := e.usage(t)
		if want == nil && len(us) != 0 || want != nil && (len(us) != 1 || !engine.Limited(us[*want], time.Now())) {
			t.Errorf("%s: usage = %+v", uuid, us)
		}
	}
}

// A Claude Code switch doesn't move a Desktop session, so waking it would only stop it again.
func TestResumeLeavesDesktopSessionsAlone(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.SetAutoContinue(true)
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil {
		t.Fatalf("msg = %q, %v", msg, err)
	}
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" || err != nil {
		t.Fatalf("a terminal session wasn't woken: %v", err)
	}
}
