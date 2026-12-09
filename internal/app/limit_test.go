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
