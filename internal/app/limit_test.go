package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/engine"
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
	if hit, err := e.a.LimitHit(time.Now()); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	hit, err := e.a.LimitHit(time.Now().Add(limitHitGrace))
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
	if hit, err := e.a.LimitHit(now); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	// saved while the clock was a day ahead
	e.a.updateState(func(s *state.State) { s.LastSwitch = now.Add(24 * time.Hour) })
	if hit, err := e.a.LimitHit(now); !hit || err != nil {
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
