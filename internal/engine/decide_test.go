package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

var (
	now   = time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	later = now.Add(4 * time.Hour)
	set   = state.DefaultConfig().Settings
	kA    = state.AccountKey{AccountUUID: "a", OrgUUID: "o"}
	kB    = state.AccountKey{AccountUUID: "b", OrgUUID: "o"}
	kC    = state.AccountKey{AccountUUID: "c", OrgUUID: "o"}
	accs  = []state.Account{{Key: kA}, {Key: kB}, {Key: kC}}
)

func use(h5, d7 float64, reset time.Time) state.Usage {
	return state.Usage{FiveHour: &state.Window{Pct: h5, ResetsAt: reset}, SevenDay: &state.Window{Pct: d7}}
}

func active() state.State { return state.State{ActiveCode: &kA, AutoSwitch: true} }

func TestDecideSwitchesAtThreshold(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(95, 10, later), kB: use(10, 10, later)}
	if d := Decide(now, active(), set, accs, u); !d.Switch || d.Target != kB {
		t.Fatalf("%+v", d)
	}
	u[kA] = use(10, 94, later)
	if d := Decide(now, active(), set, accs, u); d.Switch {
		t.Fatalf("below threshold switched: %+v", d)
	}
	u[kA] = use(10, 96, later) // 7d triggers too
	if d := Decide(now, active(), set, accs, u); !d.Switch {
		t.Fatal("7d did not trigger")
	}
}

func TestDecideBestPicksMostHeadroom(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(50, 20, later), kC: use(10, 60, later)}
	if d := Decide(now, active(), set, accs, u); d.Target != kB {
		t.Fatalf("want B (max 50), got %+v", d)
	}
	// tie on max: earliest 5h reset wins, zero time last
	u = map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(30, 0, now.Add(2*time.Hour)), kC: use(30, 0, now.Add(time.Hour))}
	if d := Decide(now, active(), set, accs, u); d.Target != kC {
		t.Fatalf("want C (earlier reset), got %+v", d)
	}
	u[kC] = use(30, 0, time.Time{})
	if d := Decide(now, active(), set, accs, u); d.Target != kB {
		t.Fatalf("zero reset must sort last, got %+v", d)
	}
}

func TestDecideHysteresisSkipsBorderline(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(96, 0, later), kB: use(88, 0, later)}
	if d := Decide(now, active(), set, accs, u); d.Switch {
		t.Fatalf("88%% should be skipped: %+v", d)
	}
}

func TestDecideCooldown(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(10, 0, later)}
	st := active()
	st.LastSwitch = now.Add(-time.Minute)
	if d := Decide(now, st, set, accs, u); d.Switch {
		t.Fatal("switched inside cooldown")
	}
	st.LastSwitch = now.Add(-6 * time.Minute)
	if d := Decide(now, st, set, accs, u); !d.Switch {
		t.Fatal("did not switch after cooldown")
	}
}

// The user went back to an account that auto-switch had left: it stays until work there stops or the limit resets.
func TestDecideStays(t *testing.T) {
	near, out := use(97, 0, later), use(100, 0, later)
	model := near
	model.HitUntil, model.HitModel = now.Add(time.Minute), "Opus"
	for _, c := range []struct {
		name string
		cur  state.Usage
		stay *state.Stay
		want bool // it switches
	}{
		{"no stay", near, nil, true},
		{"nearly full", near, &state.Stay{On: kA, Until: later}, false},
		{"full", out, &state.Stay{On: kA, Until: later}, true},
		{"a model's limit", model, &state.Stay{On: kA, Until: later}, true},
		{"over", near, &state.Stay{On: kA, Until: now}, true},
		{"for another account", near, &state.Stay{On: kB, Until: later}, true},
		{"saved with a wrong clock", near, &state.Stay{On: kA, Until: now.Add(9 * 24 * time.Hour)}, true},
	} {
		st := active()
		st.Stay = c.stay
		if d := Decide(now, st, set, accs, map[state.AccountKey]state.Usage{kA: c.cur, kB: use(10, 0, later)}); d.Switch != c.want {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

// The user can set a long pause. Once a limit has stopped the work it isn't kept: nothing would happen for all that time,
// and the hook that is to wake the session waits 4 minutes.
func TestDecidePauseWhenWorkHasStopped(t *testing.T) {
	fable := use(40, 30, later)
	fable.HitModel, fable.HitUntil = "Fable", now.Add(20*time.Minute)
	for _, c := range []struct {
		name  string
		pause time.Duration
		cur   state.Usage
		since time.Duration
		want  bool
	}{
		{"nearly full", time.Hour, use(99, 0, later), 59 * time.Minute, false},
		{"nearly full, the pause is over", time.Hour, use(99, 0, later), time.Hour, true},
		{"used up just after the switch", time.Hour, use(100, 0, later), 4 * time.Minute, false},
		{"used up", time.Hour, use(100, 0, later), 5 * time.Minute, true},
		{"Claude Code said so", time.Hour, state.Usage{HitUntil: now.Add(time.Minute)}, 5 * time.Minute, true},
		{"stopped at one model's limit", time.Hour, fable, 5 * time.Minute, true},
		{"used up, a short pause", time.Minute, use(100, 0, later), time.Minute, true},
	} {
		own, st := set, active()
		own.Cooldown, st.LastSwitch = c.pause, now.Add(-c.since)
		if d := Decide(now, st, own, accs, map[state.AccountKey]state.Usage{kA: c.cur, kB: use(10, 0, later)}); d.Switch != c.want {
			t.Errorf("%s, %v after the last switch: %+v, want a switch: %v", c.name, c.since, d, c.want)
		}
	}
}

// With a low switch point an account can be over it and still have half of its limit left. That beats one Claude refuses.
func TestDecideLeavesAUsedUpAccountOverALowSwitchPoint(t *testing.T) {
	low := func(threshold, weekly float64, strategy string) state.Settings {
		s := set
		s.ThresholdPct, s.WeeklyPct, s.Strategy = threshold, weekly, strategy
		return s
	}
	accts := []state.Account{{Slot: 1, Key: kA, HasDesktop: true}, {Slot: 2, Key: kB, HasDesktop: true}, {Slot: 3, Key: kC, HasDesktop: true}}
	out, none := use(100, 10, later), state.AccountKey{}
	for _, c := range []struct {
		name      string
		set       state.Settings
		cur, b, c state.Usage
		want      state.AccountKey
	}{
		{"over the switch point", low(80, 0, state.StrategyBest), out, use(82, 10, later), out, kB},
		{"over the weekly one", low(95, 50, state.StrategyBest), out, use(5, 60, later), out, kB},
		{"Claude Code said so", low(80, 0, state.StrategyBest), state.Usage{HitUntil: now.Add(time.Minute)}, use(82, 10, later), out, kB},
		{"one is under it", low(80, 0, state.StrategyOrder), out, use(82, 10, later), use(20, 10, later), kC},
		{"nearly full too", low(80, 0, state.StrategyBest), out, use(95, 10, later), use(10, 96, later), none},
		{"nearly full, but the switch point is higher", low(98, 0, state.StrategyBest), out, use(97, 10, later), out, kB},
		{"not used up yet", low(80, 0, state.StrategyBest), use(99, 10, later), use(75, 10, later), out, none},
	} {
		u := map[state.AccountKey]state.Usage{kA: c.cur, kB: c.b, kC: c.c}
		if d := Decide(now, active(), c.set, accts, u); d.Target != c.want || d.Switch != (c.want != none) || d.NotifyAllExhausted == d.Switch {
			t.Errorf("%s: %+v, want %v", c.name, d, c.want)
		}
		st := state.State{AutoSwitch: true, ActiveCode: &kC, ActiveDesktop: &kA}
		if to, ok := DecideDesktop(now, st, c.set, accts, u); to != c.want || ok != (c.want != none) {
			t.Errorf("%s, Desktop: %v %v, want %v", c.name, to, ok, c.want)
		}
	}
	// Desktop can go by itself only where it has a login
	accts[2].HasDesktop = false
	st := state.State{AutoSwitch: true, ActiveCode: &kB, ActiveDesktop: &kA}
	if to, _ := DecideDesktop(now, st, low(80, 0, state.StrategyBest), accts, map[state.AccountKey]state.Usage{kA: out, kB: use(82, 10, later), kC: use(20, 10, later)}); to != kB {
		t.Errorf("Desktop goes to %v, where it needs a sign-in", to)
	}
}

func TestDecideAllExhaustedStays(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(96, 0, later), kC: use(90, 0, later)}
	d := Decide(now, active(), set, accs, u)
	if d.Switch || !d.NotifyAllExhausted {
		t.Fatalf("%+v", d)
	}
	st := active()
	st.NotifiedAllExhausted = true
	if d := Decide(now, st, set, accs, u); d.Switch || d.NotifyAllExhausted {
		t.Fatalf("must notify once: %+v", d)
	}
}

func TestDecideUsageErrorKeepsLastNumbers(t *testing.T) {
	a := use(99, 0, later)
	a.Err = "boom"
	u := map[state.AccountKey]state.Usage{kA: a, kB: use(10, 0, later)}
	if d := Decide(now, active(), set, accs, u); !d.Switch || d.Target != kB {
		t.Fatalf("a failed reading's last numbers still count: %+v", d)
	}
	// a candidate whose reading failed only counts when nothing with a good reading has room
	b := use(10, 0, later)
	b.Err, b.FetchedAt, b.ReadFailed = "boom", now, true
	u = map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: b, kC: use(40, 0, later)}
	if d := Decide(now, active(), set, accs, u); d.Target != kC {
		t.Fatalf("a good reading must win over a failed one: %+v", d)
	}
	delete(u, kC)
	if d := Decide(now, active(), set, accs, u); !d.Switch || d.Target != kB {
		t.Fatalf("a failed 10%% reading beats staying at 99%%: %+v", d)
	}
}

func TestDecideSkipsDisabledAndUnhealthy(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(1, 0, later), kC: use(20, 0, later)}
	as := []state.Account{{Key: kA}, {Key: kB, Disabled: true}, {Key: kC}}
	if d := Decide(now, active(), set, as, u); d.Target != kC {
		t.Fatalf("%+v", d)
	}
	as[1].Disabled, as[1].Unhealthy = false, true
	if d := Decide(now, active(), set, as, u); d.Target != kC {
		t.Fatalf("%+v", d)
	}
}

func TestDecideAutoSwitchOff(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(10, 0, later)}
	st := active()
	st.AutoSwitch = false
	if d := Decide(now, st, set, accs, u); d.Switch || d.NotifyAllExhausted {
		t.Fatalf("%+v", d)
	}
}

func TestCanRestartRequiresAllThree(t *testing.T) {
	ok := RestartInputs{InputIdle: 2 * time.Minute, CurrentLimited: true, Now: now, DesktopFront: true}
	if g, r := CanRestartDesktop(ok, set); !g {
		t.Fatalf("all conditions met but refused: %s", r)
	}
	for _, c := range []struct {
		mut  func(*RestartInputs)
		want string
	}{
		{func(i *RestartInputs) { i.SessionBusy = true }, "session busy"},
		{func(i *RestartInputs) { i.InputIdle = 10 * time.Second }, "you're active"},
		{func(i *RestartInputs) { i.CurrentLimited = false }, "account still has room"},
	} {
		in := ok
		c.mut(&in)
		if g, r := CanRestartDesktop(in, set); g || r != c.want {
			t.Fatalf("want %q, got %v %q", c.want, g, r)
		}
	}
	// typing in another app doesn't hold back a Desktop that's out of room: it relaunches in the background
	busyElsewhere := ok
	busyElsewhere.InputIdle, busyElsewhere.DesktopFront = 0, false
	if g, r := CanRestartDesktop(busyElsewhere, set); !g {
		t.Fatalf("Desktop in the background waited: %s", r)
	}
}

func TestParseHIDIdleTime(t *testing.T) {
	out := "    | |   {\n    | | |   \"HIDIdleTime\" = 285749604791\n    | |   }\n"
	d, err := parseHIDIdleTime(out)
	if err != nil || d != 285749604791*time.Nanosecond {
		t.Fatalf("%v %v", d, err)
	}
	if _, err := parseHIDIdleTime("nothing"); err == nil {
		t.Fatal("want error")
	}
}

func TestBestIgnoresHysteresisWhenAskedTo(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(10, 10, later), kB: use(90, 10, later), kC: {Limited: true, FiveHour: &state.Window{Pct: 100}}}
	if k, ok := Best(accs, u, kA, SwitchPoint(set), now); !ok || k != kB {
		t.Fatalf("Best = %v %v", k, ok)
	}
	if _, ok := Best(accs, u, kA, SwitchPoint(set).Under(set.HysteresisPct), now); ok {
		t.Fatal("90% passed the hysteresis limit")
	}
	if !Exhausted(use(95, 0, later), set, now) || Exhausted(use(94, 0, later), set, now) || Exhausted(state.Usage{Limited: true, Err: "x"}, set, now) {
		t.Fatal("Exhausted wrong")
	}
}

func TestCanRestartWaitsForNoticeAndPostpone(t *testing.T) {
	in := RestartInputs{InputIdle: time.Hour, CurrentLimited: true, Now: now, PendingSince: now.Add(-time.Minute), Notice: set.DesktopNotice}
	if g, r := CanRestartDesktop(in, set); g || r != "switching at 12:01" {
		t.Fatalf("inside the notice: %v %q", g, r)
	}
	in.PendingSince = now.Add(-set.DesktopNotice)
	if g, r := CanRestartDesktop(in, set); !g {
		t.Fatalf("notice over but refused: %s", r)
	}
	in.PostponedUntil = now.Add(30 * time.Minute)
	if g, r := CanRestartDesktop(in, set); g || r != "postponed until 12:30" {
		t.Fatalf("postponed: %v %q", g, r)
	}
}

func TestBestThreeAccountsSkipsLimitedAndDisabled(t *testing.T) {
	cases := []struct {
		name    string
		accts   []state.Account
		u       map[state.AccountKey]state.Usage
		exclude state.AccountKey
		want    state.AccountKey
		ok      bool
	}{
		{"limited and disabled skipped", []state.Account{{Key: kA}, {Key: kB, Disabled: true}, {Key: kC}},
			map[state.AccountKey]state.Usage{kA: {Limited: true, FiveHour: &state.Window{Pct: 100}}, kB: use(2, 0, later), kC: use(60, 0, later)},
			state.AccountKey{}, kC, true},
		{"active excluded, limited skipped", accs,
			map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: {Limited: true, FiveHour: &state.Window{Pct: 100}}, kC: use(40, 0, later)},
			kA, kC, true},
		{"active excluded, other two out", []state.Account{{Key: kA}, {Key: kB, Disabled: true}, {Key: kC}},
			map[state.AccountKey]state.Usage{kA: use(10, 0, later), kB: use(5, 0, later), kC: {Limited: true, FiveHour: &state.Window{Pct: 100}}},
			kA, state.AccountKey{}, false},
		{"lowest of two candidates", accs,
			map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(50, 0, later), kC: use(20, 0, later)},
			kA, kC, true},
	}
	for _, c := range cases {
		if k, ok := Best(c.accts, c.u, c.exclude, SwitchPoint(set).Under(set.HysteresisPct), now); k != c.want || ok != c.ok {
			t.Errorf("%s: Best = %v %v", c.name, k, ok)
		}
	}
}

// What went wrong on Dec 6: the active account's reading was stale and rate-limited, and the other account sat
// between the hysteresis limit and the threshold.
func TestDecideAtRealLimitWithStaleReading(t *testing.T) {
	later := now.Add(time.Hour)
	stale := state.Usage{FiveHour: &state.Window{Pct: 100, ResetsAt: later}, Limited: true, Err: "usage rate limited"}
	u := map[state.AccountKey]state.Usage{kA: stale, kB: use(88, 0, later)}
	if d := Decide(now, active(), set, accs, u); !d.Switch || d.Target != kB {
		t.Fatalf("stale 100%% must still switch to 88%%: %+v", d)
	}
	u[kB] = use(96, 0, later)
	if d := Decide(now, active(), set, accs, u); d.Switch || !d.NotifyAllExhausted {
		t.Fatalf("nowhere to go must say so: %+v", d)
	}
	// once A's window resets, it has room again whatever the old numbers said
	if Exhausted(stale, set, later.Add(time.Second)) || !Exhausted(stale, set, now) {
		t.Fatal("reset not honored")
	}
}

func TestBestSkipsStaleTargetUntilItResets(t *testing.T) {
	later := now.Add(time.Hour)
	staleLow := state.Usage{FiveHour: &state.Window{Pct: 20, ResetsAt: later}, FetchedAt: now.Add(-3 * time.Hour), Err: "HTTP 500", ReadFailed: true}
	u := map[state.AccountKey]state.Usage{kA: use(100, 0, later), kB: staleLow}
	if _, ok := Best(accs[:2], u, kA, SwitchPoint(set), now); ok {
		t.Fatal("a stale 20% may be far higher by now")
	}
	if k, ok := Best(accs[:2], u, kA, SwitchPoint(set), later.Add(time.Second)); !ok || k != kB {
		t.Fatalf("after its reset it has room: %v %v", k, ok)
	}
}

func TestNearingWarnsOnlyJustBelowTheThreshold(t *testing.T) {
	reset := now.Add(2 * time.Hour)
	for pct, want := range map[float64]bool{84: false, 85: true, 94: true, 95: false} {
		if near := Nearing(use(pct, 0, reset), set, now); (len(near) == 1) != want || want && (near[0].Name != "5-hour" || near[0].Pct != pct || !near[0].ResetsAt.Equal(reset)) {
			t.Errorf("%v%%: %+v", pct, near)
		}
	}
}

func TestNearingFollowsTheSetting(t *testing.T) {
	week := func(pct float64) state.Usage {
		return state.Usage{FiveHour: &state.Window{Pct: 10, ResetsAt: now.Add(time.Hour)}, SevenDay: &state.Window{Pct: pct, ResetsAt: later}}
	}
	for _, c := range []struct {
		warn, pct float64
		want      bool
	}{{20, 76, true}, {20, 74, false}, {5, 89, false}, {5, 91, true}, {0, 94, false}} {
		s := set
		s.WarnPct = c.warn
		if near := Nearing(week(c.pct), s, now); (len(near) == 1) != c.want || c.want && (near[0].Name != "weekly" || near[0].Pct != c.pct || near[0].Full != 95) {
			t.Errorf("%v points before, at %v%%: %+v", c.warn, c.pct, near)
		}
	}
	// both are near: first comes the one with less room left before its own switch point
	for _, c := range []struct {
		five, week, weekly float64
		want               string
	}{{92, 86, 0, "5-hour"}, {86, 92, 0, "weekly"}, {88, 78, 80, "weekly"}} {
		s := set
		s.WeeklyPct = c.weekly
		u := state.Usage{FiveHour: &state.Window{Pct: c.five, ResetsAt: now.Add(time.Hour)}, SevenDay: &state.Window{Pct: c.week, ResetsAt: later}}
		if near := Nearing(u, s, now); len(near) != 2 || near[0].Name != c.want {
			t.Errorf("%+v: %+v", c, near)
		}
	}
}

// The weekly limit can have a switch point of its own, higher or lower than the 5-hour one's.
func TestWeeklySwitchPoint(t *testing.T) {
	s := set
	s.WeeklyPct = 80
	for _, c := range []struct {
		five, week float64
		want       bool
	}{{94, 79, false}, {95, 10, true}, {10, 80, true}} {
		if got := Exhausted(use(c.five, c.week, later), s, now); got != c.want {
			t.Errorf("%v%% and %v%%: full %v", c.five, c.week, got)
		}
	}
	// the next account has to be under both points, by the margin
	for _, c := range []struct {
		five, week float64
		want       bool
	}{{84, 69, true}, {86, 10, false}, {10, 71, false}} {
		u := map[state.AccountKey]state.Usage{kA: use(10, 81, later), kB: use(c.five, c.week, later)}
		if d := Decide(now, active(), s, accs, u); d.Switch != c.want {
			t.Errorf("to an account at %v%% and %v%%: %+v", c.five, c.week, d)
		}
		if got := LeavesEarly(u[kA], u[kB], s, now); got != c.want {
			t.Errorf("Desktop, to an account at %v%% and %v%%: %v", c.five, c.week, got)
		}
	}
	s.ThresholdPct, s.WeeklyPct = 80, 100
	if Exhausted(use(79, 99, later), s, now) || !Exhausted(use(10, 100, later), s, now) || !Exhausted(use(80, 0, later), s, now) {
		t.Error("the weekly limit can be used up while the 5-hour one keeps a reserve")
	}
	// at a real limit any account with room will do
	u := map[state.AccountKey]state.Usage{kA: use(100, 10, later), kB: use(75, 99, later)}
	if d := Decide(now, active(), s, accs, u); !d.Switch || d.Target != kB {
		t.Errorf("at a real limit: %+v", d)
	}
}

// How soon an account must have room again for baton to stay on it is the user's choice.
func TestStayWithin(t *testing.T) {
	in := func(d time.Duration) map[state.AccountKey]state.Usage {
		return map[state.AccountKey]state.Usage{kA: use(97, 0, now.Add(d)), kB: use(10, 0, later)}
	}
	for _, c := range []struct {
		within, reset time.Duration
		stays         bool
	}{{15 * time.Minute, 14 * time.Minute, true}, {15 * time.Minute, 16 * time.Minute, false}, {time.Hour, 50 * time.Minute, true}, {0, time.Minute, false}, {0, 0, false}} {
		s := set
		s.StayWithin = c.within
		if d := Decide(now, active(), s, accs, in(c.reset)); d.Switch == c.stays || d.StayUntil.IsZero() == c.stays {
			t.Errorf("stay %v, room again in %v: %+v", c.within, c.reset, d)
		}
		st := active()
		st.ActiveCode, st.ActiveDesktop = &kB, &kA
		if _, ok := DecideDesktop(now, st, s, accs, in(c.reset)); ok == c.stays {
			t.Errorf("Desktop, stay %v, room again in %v: leaves %v", c.within, c.reset, ok)
		}
	}
}

func TestDesktopLeftAloneHasNoLimit(t *testing.T) {
	st := active()
	st.ActiveCode, st.ActiveDesktop = &kB, &kA
	u := map[state.AccountKey]state.Usage{kA: use(100, 0, later), kB: use(10, 0, later)}
	for mode, want := range map[string]bool{state.DesktopAuto: true, state.DesktopAsk: true, state.DesktopOff: false} {
		s := set
		s.Desktop = mode
		if _, ok := DecideDesktop(now, st, s, accs, u); ok != want {
			t.Errorf("desktop %s: leaves %v", mode, ok)
		}
	}
}

// A margin or a warning larger than what is below the switch point would rule out every account, or never end.
func TestMarginLeavesRoom(t *testing.T) {
	s := set
	s.ThresholdPct, s.HysteresisPct, s.WarnPct = 20, 50, 50
	u := map[state.AccountKey]state.Usage{kA: use(20, 0, later), kB: use(9, 0, later)}
	if d := Decide(now, active(), s, accs, u); !d.Switch || d.Target != kB {
		t.Errorf("%+v", d)
	}
	if u[kB] = use(11, 0, later); Decide(now, active(), s, accs, u).Switch {
		t.Error("the margin is gone")
	}
	if near := Nearing(use(0, 0, later), s, now); near != nil {
		t.Errorf("warned about an unused account: %+v", near)
	}
}

func TestOrderStrategyUsesAccountsInSlotOrder(t *testing.T) {
	order := set
	order.Strategy = state.StrategyOrder
	accts := []state.Account{{Key: kA, Slot: 1}, {Key: kB, Slot: 3}, {Key: kC, Slot: 2}}
	u := map[state.AccountKey]state.Usage{kA: use(96, 0, later), kB: use(5, 0, later), kC: use(60, 0, later)}
	if d := Decide(now, active(), order, accts, u); !d.Switch || d.Target != kC {
		t.Fatalf("order: want slot 2 (C) even though B has more room, got %+v", d)
	}
	if d := Decide(now, active(), set, accts, u); d.Target != kB {
		t.Fatalf("best: want B, got %+v", d)
	}
}

// A backup whose last reading failed (429, 5xx, offline) but sat far below the limit must not block a switch,
// nor make baton claim every account is full.
func TestDecideFallsBackToAFailedReadingWithRoom(t *testing.T) {
	later := now.Add(time.Hour)
	u := map[state.AccountKey]state.Usage{kA: use(97, 0, later), kB: {FiveHour: &state.Window{Pct: 3, ResetsAt: later}, FetchedAt: now.Add(-20 * time.Minute), Err: "HTTP 502", ReadFailed: true}}
	if d := Decide(now, active(), set, accs[:2], u); !d.Switch || d.Target != kB || d.NotifyAllExhausted {
		t.Fatalf("want a switch to B: %+v", d)
	}
	// a failed reading close to the limit is still not trusted
	u[kB] = state.Usage{FiveHour: &state.Window{Pct: 80, ResetsAt: later}, FetchedAt: now, Err: "HTTP 502", ReadFailed: true}
	if d := Decide(now, active(), set, accs[:2], u); d.Switch {
		t.Fatalf("an 80%% failed reading must not be a target: %+v", d)
	}
	// nor one whose last good numbers are hours old
	u[kB] = state.Usage{FiveHour: &state.Window{Pct: 3, ResetsAt: later}, FetchedAt: now.Add(-3 * time.Hour), Err: "HTTP 502", ReadFailed: true}
	if d := Decide(now, active(), set, accs[:2], u); d.Switch {
		t.Fatalf("a 3-hour-old failed reading must not be a target: %+v", d)
	}
	// nor one whose login failed (Keychain unreadable, refresh error): switching there would just fail
	u[kB] = state.Usage{FiveHour: &state.Window{Pct: 3, ResetsAt: later}, FetchedAt: now, Err: "keychain: access denied"}
	if d := Decide(now, active(), set, accs[:2], u); d.Switch {
		t.Fatalf("a login failure must not be a fallback target: %+v", d)
	}
}

// An account whose saved login has started failing to refresh would leave Claude Code holding a dead login.
func TestTargetsSkipAccountsFailingToRefresh(t *testing.T) {
	later := now.Add(time.Hour)
	accts := []state.Account{{Key: kA, Slot: 1}, {Key: kB, Slot: 2, RefreshFailures: 1}}
	u := map[state.AccountKey]state.Usage{kA: use(97, 0, later), kB: use(0, 0, later)}
	if d := Decide(now, active(), set, accts, u); d.Switch {
		t.Fatalf("switched to an account failing to refresh: %+v", d)
	}
}

// A saved login that fails stays unusable when its usage windows reset: it would win every tick with 0% used, fail,
// and keep Claude Code from ever reaching an account that works.
func TestTargetsSkipAFailedLoginAfterItsReset(t *testing.T) {
	past, later := now.Add(-time.Minute), now.Add(time.Hour)
	b := use(40, 40, past)
	b.SevenDay.ResetsAt, b.FetchedAt, b.Err = past, now.Add(-time.Hour), "keychain: item not found"
	u := map[state.AccountKey]state.Usage{kA: use(100, 0, later), kB: b, kC: use(30, 0, later)}
	if d := Decide(now, active(), set, accs, u); !d.Switch || d.Target != kC {
		t.Fatalf("want the account whose login works (C): %+v", d)
	}
	delete(u, kC)
	if d := Decide(now, active(), set, accs, u); d.Switch {
		t.Fatalf("switched to an account whose login fails: %+v", d)
	}
}

func TestBestFallsBackToAFailedReadingWithRoom(t *testing.T) {
	later := now.Add(time.Hour)
	b := use(3, 0, later)
	b.FetchedAt, b.Err, b.ReadFailed = now.Add(-40*time.Minute), "HTTP 429", true
	u := map[state.AccountKey]state.Usage{kA: use(100, 0, later), kB: b, kC: use(40, 0, later)}
	if k, ok := Best(accs, u, kA, SwitchPoint(set), now); !ok || k != kC {
		t.Fatalf("a good reading must win over a failed one: %v %v", k, ok)
	}
	delete(u, kC)
	if k, ok := Best(accs, u, kA, SwitchPoint(set), now); !ok || k != kB {
		t.Fatalf("Best refuses what Decide switches to: %v %v", k, ok)
	}
}

// A switch saved while the Mac's clock was wrong must not stop auto-switch until the clock gets there.
func TestDecideIgnoresALastSwitchFarAhead(t *testing.T) {
	u := map[state.AccountKey]state.Usage{kA: use(99, 0, later), kB: use(10, 0, later)}
	st := active()
	st.LastSwitch = now.Add(24 * time.Hour)
	if d := Decide(now, st, set, accs, u); !d.Switch {
		t.Fatal("no switch: the last one is dated tomorrow")
	}
	st.LastSwitch = now.Add(time.Second) // the clock was nudged back right after a switch
	if d := Decide(now, st, set, accs, u); d.Switch {
		t.Fatal("switched inside cooldown")
	}
}

// One model's full weekly limit puts an account last, whatever the strategy, but doesn't rule it out, and is no
// reason to leave it.
func TestAFullModelLimitComesLast(t *testing.T) {
	now := time.Now()
	full := func(reset time.Time) state.Usage {
		u := use(1, 1, now.Add(time.Hour))
		u.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: 100, ResetsAt: reset}}}
		return u
	}
	accts := []state.Account{{Slot: 1, Key: kA}, {Slot: 2, Key: kB}, {Slot: 3, Key: kC}}
	us := map[state.AccountKey]state.Usage{kA: use(99, 0, now.Add(time.Hour)), kB: full(now.Add(time.Hour)), kC: use(50, 50, now.Add(time.Hour))}
	for _, s := range []string{state.StrategyBest, state.StrategyOrder} {
		set := state.Settings{Strategy: s}
		if k, ok := Next(accts, us, kA, Point{90, 90}, now, set); !ok || k != kC {
			t.Errorf("%s: %v %v, want C", s, k, ok)
		}
		if k, ok := Next(accts[:2], us, kA, Point{90, 90}, now, set); !ok || k != kB {
			t.Errorf("%s, no other: %v %v, want B", s, k, ok)
		}
		reset := map[state.AccountKey]state.Usage{kB: full(now.Add(-time.Minute)), kC: us[kC]}
		if k, ok := Next(accts, reset, kA, Point{90, 90}, now, set); !ok || k != kB {
			t.Errorf("%s, limit reset: %v %v, want B", s, k, ok)
		}
	}
	if Exhausted(us[kB], state.Settings{ThresholdPct: 95}, now) {
		t.Error("left for one model's limit")
	}
}

// Claude waits at a limit and goes on by itself after the reset; a change of login would end that wait.
func TestDecideStaysWhenTheResetIsNear(t *testing.T) {
	win := func(pct float64, in time.Duration) *state.Window {
		return &state.Window{Pct: pct, ResetsAt: now.Add(in)}
	}
	for _, c := range []struct {
		name string
		cur  state.Usage
		stay time.Duration // 0: switches
	}{
		{"full, back in 4 minutes", state.Usage{FiveHour: win(100, 4*time.Minute), SevenDay: win(50, 48*time.Hour)}, 4 * time.Minute},
		{"at the switch point, back in 15", state.Usage{FiveHour: win(95, 15*time.Minute)}, 15 * time.Minute},
		{"back in 16", state.Usage{FiveHour: win(100, 16*time.Minute)}, 0},
		{"the week is full too", state.Usage{FiveHour: win(100, 4*time.Minute), SevenDay: win(100, 48*time.Hour)}, 0},
		{"the week ends a little later", state.Usage{FiveHour: win(100, 4*time.Minute), SevenDay: win(97, 12*time.Minute)}, 12 * time.Minute},
		{"the week's reset isn't known", state.Usage{FiveHour: win(100, 4*time.Minute), SevenDay: &state.Window{Pct: 97}}, 0},
		{"no reset known", state.Usage{HitUntil: now.Add(10 * time.Minute)}, 0},
		{"Claude Code hit a limit the reading doesn't show", state.Usage{FiveHour: win(80, 4*time.Minute), HitUntil: now.Add(10 * time.Minute)}, 0},
	} {
		d := Decide(now, active(), set, accs, map[state.AccountKey]state.Usage{kA: c.cur, kB: use(10, 10, later)})
		if c.stay == 0 && (!d.Switch || d.Target != kB || !d.StayUntil.IsZero()) {
			t.Errorf("%s: %+v, want a switch to B", c.name, d)
		}
		if c.stay > 0 && (d.Switch || d.NotifyAllExhausted || !d.StayUntil.Equal(now.Add(c.stay))) {
			t.Errorf("%s: %+v, want to stay for %v", c.name, d, c.stay)
		}
	}
	// with auto-continue on, baton wakes the session itself after the switch, whether or not Claude would have
	own := set
	own.AutoContinue = true
	if d := Decide(now, active(), own, accs, map[state.AccountKey]state.Usage{kA: {FiveHour: win(100, 4*time.Minute)}, kB: use(10, 10, later)}); !d.Switch || d.Target != kB {
		t.Errorf("auto-continue on: %+v, want a switch to B", d)
	}
	// nothing to stay for when there is nowhere to go either: that is what NotifyAllExhausted says
	d := Decide(now, active(), set, accs, map[state.AccountKey]state.Usage{kA: {FiveHour: win(100, 4*time.Minute)}, kB: use(99, 10, later)})
	if d.Switch || !d.NotifyAllExhausted || !d.StayUntil.IsZero() {
		t.Errorf("all full: %+v", d)
	}
	// Over a low switch point in its other window, the account is no worse after the reset than one that is over it as well
	low := set
	low.ThresholdPct = 80
	for name, cur := range map[string]state.Usage{
		"the week":   {FiveHour: win(100, 4*time.Minute), SevenDay: win(85, 48*time.Hour)},
		"five hours": {FiveHour: win(85, 3*time.Hour), SevenDay: win(100, 4*time.Minute)},
	} {
		for _, c := range []struct {
			name  string
			b     state.Usage
			stays bool
		}{{"B is over it too", use(90, 40, later), true}, {"B is under it", use(70, 40, later), false}} {
			d := Decide(now, active(), low, accs, map[state.AccountKey]state.Usage{kA: cur, kB: c.b})
			if d.Switch == c.stays || d.StayUntil.Equal(now.Add(4*time.Minute)) != c.stays {
				t.Errorf("%s, %s: %+v, stays %v", name, c.name, d, c.stays)
			}
		}
	}
}

// Auto-continue is a reason to leave shortly before the reset only when it wakes every session that has stopped.
func TestDecideStaysForASessionNobodyWakes(t *testing.T) {
	own := set
	own.AutoContinue = true
	b := use(10, 10, later)
	b.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: 100, ResetsAt: later}}}
	for _, c := range []struct {
		name    string
		stopped map[string]state.StoppedSession
		leaves  bool
	}{
		{"none has stopped", nil, true},
		{"its hook waits", map[string]state.StoppedSession{"1": {Hook: 7}}, true},
		{"its hook has given up", map[string]state.StoppedSession{"1": {}}, false},
		{"that of one of two has", map[string]state.StoppedSession{"1": {Hook: 7}, "2": {}}, false},
		{"Claude Code asks the user first", map[string]state.StoppedSession{"1": {Hook: 7, Asks: true}}, false},
		{"B has no room for its model", map[string]state.StoppedSession{"1": {Hook: 7, Model: "Fable"}}, false},
		{"B has", map[string]state.StoppedSession{"1": {Hook: 7, Model: "Opus"}}, true},
	} {
		st := active()
		st.StoppedSessions = c.stopped
		d := Decide(now, st, own, accs, map[state.AccountKey]state.Usage{kA: {FiveHour: &state.Window{Pct: 100, ResetsAt: now.Add(4 * time.Minute)}}, kB: b})
		if d.Switch != c.leaves || d.StayUntil.IsZero() != c.leaves {
			t.Errorf("%s: %+v, leaves %v", c.name, d, c.leaves)
		}
	}
}

// "You've hit your Fable limit": every other model still works on the account, so only one with room for Fable helps.
func TestDecideAtOneModelsLimit(t *testing.T) {
	fable := func(u state.Usage, pct float64) state.Usage {
		u.Models = []state.Model{{Name: "Opus", Window: state.Window{Pct: 99, ResetsAt: later}}, {Name: "Fable", Window: state.Window{Pct: pct, ResetsAt: later}}}
		return u
	}
	stopped := func(u state.Usage) state.Usage { u.HitModel, u.HitUntil = "Fable", now.Add(30*time.Minute); return u }
	a := stopped(use(40, 30, later))
	for _, c := range []struct {
		name string
		b    state.Usage
		want bool
	}{
		{"room for Fable", fable(use(20, 20, later), 10), true},
		{"nothing known about its Fable limit", use(20, 20, later), true},
		{"Fable used up there too", fable(use(20, 20, later), 95), false},
		{"stopped at Fable there too", stopped(use(20, 20, later)), false},
		{"nearly full itself", fable(use(90, 20, later), 10), false},
	} {
		d := Decide(now, active(), set, accs[:2], map[state.AccountKey]state.Usage{kA: a, kB: c.b})
		if d.Switch != c.want || d.NotifyAllExhausted {
			t.Errorf("%s: %+v, want a switch: %v", c.name, d, c.want)
		}
	}
	room := fable(use(20, 20, later), 10)
	if d := Decide(now.Add(31*time.Minute), active(), set, accs[:2], map[state.AccountKey]state.Usage{kA: a, kB: room}); d.Switch {
		t.Errorf("left for a stop half an hour ago: %+v", d)
	}
	// out of room altogether it leaves as always, and an account without room for Fable is better than none
	if d := Decide(now, active(), set, accs[:2], map[state.AccountKey]state.Usage{kA: stopped(use(100, 30, later)), kB: fable(use(20, 20, later), 100)}); !d.Switch {
		t.Errorf("the whole account is out: %+v", d)
	}
	if Limited(a, now) || Exhausted(a, set, now) {
		t.Error("one model's limit made the whole account full")
	}
}

func TestHasRoom(t *testing.T) {
	fable := use(20, 30, later)
	fable.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: 96, ResetsAt: later}}}
	hit := use(20, 30, later)
	hit.HitModel, hit.HitUntil = "Fable", now.Add(time.Minute)
	for _, c := range []struct {
		name  string
		u     state.Usage
		model string
		want  bool
	}{
		{"nothing known", state.Usage{}, "", true},
		{"nearly full", use(99, 30, later), "", true},
		{"week full", use(10, 100, later), "", false},
		{"week full", use(10, 100, later), "Fable", false},
		{"Fable full, any model", fable, "", true},
		{"Fable full, Fable", fable, "Fable", false},
		{"Fable full, Opus", fable, "Opus", true},
		{"stopped at Fable, any model", hit, "", true},
		{"stopped at Fable, Fable", hit, "Fable", false},
		{"stopped at Fable, Opus", hit, "Opus", true},
	} {
		if got := HasRoom(c.u, c.model, now); got != c.want {
			t.Errorf("%s: HasRoom(%q) = %v", c.name, c.model, got)
		}
	}
	if !HasRoom(fable, "Fable", later.Add(time.Minute)) {
		t.Error("Fable's limit outlived its reset")
	}
}

// Claude Code's own limit moves both apps. A Desktop on another account than Claude Code goes by the limit of the
// account it is on.
func TestDecideDesktop(t *testing.T) {
	kA2 := state.AccountKey{AccountUUID: "a", OrgUUID: "other"}
	all := []state.Account{{Slot: 1, Key: kA, HasDesktop: true}, {Slot: 2, Key: kB, HasDesktop: true}, {Slot: 3, Key: kC, HasDesktop: true}}
	near := use(96, 10, later)
	soon := use(96, 10, now.Add(10*time.Minute))
	fable := func(u state.Usage, pct float64) state.Usage {
		u.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: pct, ResetsAt: later}}}
		return u
	}
	stopped := use(40, 30, later)
	stopped.HitModel, stopped.HitUntil = "Fable", now.Add(30*time.Minute)
	stoppedAndOut := stopped
	stoppedAndOut.FiveHour = &state.Window{Pct: 100, ResetsAt: later}
	with := func(f func(as []state.Account)) []state.Account { as := slices.Clone(all); f(as); return as }
	for _, c := range []struct {
		name    string
		st      func(*state.State)
		accts   []state.Account
		a, b, c state.Usage
		want    state.AccountKey // zero: stays
	}{
		{name: "to Claude Code's account", a: near, b: use(50, 0, later), c: use(1, 0, later), want: kB},
		{name: "below the switch point", a: use(94, 10, later), b: use(1, 0, later)},
		{name: "has room again in 10 minutes", a: soon, b: use(1, 0, later)},
		{name: "Claude Code's account is filling up too", a: near, b: use(88, 0, later), c: use(20, 0, later), want: kC},
		{name: "out altogether: any account with room will do", a: use(100, 0, later), b: use(88, 0, later), c: use(20, 0, later), want: kB},
		{name: "all full", a: use(100, 0, later), b: use(97, 0, later), c: use(99, 0, later)},
		{name: "Claude Code's account has no room for one model", a: near, b: fable(use(1, 0, later), 97), c: use(20, 0, later), want: kC},
		{name: "Desktop isn't signed in to Claude Code's account", accts: with(func(as []state.Account) { as[1].HasDesktop = false }), a: near, b: use(1, 0, later), c: use(20, 0, later), want: kC},
		{name: "nor to any with room", accts: with(func(as []state.Account) { as[1].HasDesktop, as[2].HasDesktop = false, false }), a: near, b: use(1, 0, later), c: use(20, 0, later), want: kB},
		{name: "Claude Code's account is left out of auto-switch", accts: with(func(as []state.Account) { as[1].Disabled = true }), a: near, b: use(1, 0, later), c: use(20, 0, later), want: kC},
		{name: "stopped at Fable", a: stopped, b: fable(use(1, 0, later), 97), c: fable(use(20, 0, later), 10), want: kC},
		{name: "stopped at Fable, no room for it anywhere", a: stopped, b: fable(use(1, 0, later), 97), c: fable(use(20, 0, later), 99)},
		{name: "out altogether by now: any account with room will do", a: stoppedAndOut, b: fable(use(1, 0, later), 100), c: fable(use(20, 0, later), 100), want: kB},
		{name: "same account as Claude Code", st: func(s *state.State) { s.ActiveCode = &kA }, a: near, b: use(1, 0, later)},
		{name: "same account, another organization", st: func(s *state.State) { s.ActiveCode = &kA2 }, a: near, b: use(1, 0, later)},
		{name: "a switch is pending already", st: func(s *state.State) { s.PendingDesktop = &kC }, a: near, b: use(1, 0, later)},
		{name: "one that waits for a sign-in gives way to one that needs none", st: func(s *state.State) { s.PendingDesktop = &kB }, accts: with(func(as []state.Account) { as[1].HasDesktop = false }), a: near, b: use(1, 0, later), c: use(20, 0, later), want: kC},
		{name: "but not to another that needs one", st: func(s *state.State) { s.PendingDesktop = &kB }, accts: with(func(as []state.Account) { as[1].HasDesktop, as[2].HasDesktop = false, false }), a: near, b: use(40, 0, later), c: use(20, 0, later)},
		{name: "nor when the user asked for it", st: func(s *state.State) { s.PendingDesktop, s.PendingManual = &kB, true }, accts: with(func(as []state.Account) { as[1].HasDesktop = false }), a: near, b: use(1, 0, later), c: use(20, 0, later)},
		{name: "one to an account that is out as well gives way", st: func(s *state.State) { s.PendingDesktop = &kB }, a: use(100, 0, later), b: use(100, 0, later), c: use(20, 0, later), want: kC},
		{name: "or that is out of the same model", st: func(s *state.State) { s.PendingDesktop = &kB }, a: stopped, b: fable(use(1, 0, later), 100), c: fable(use(20, 0, later), 10), want: kC},
		{name: "but not when only another model is out there", st: func(s *state.State) { s.PendingDesktop = &kB }, a: use(100, 0, later), b: fable(use(1, 0, later), 100), c: use(20, 0, later)},
		{name: "auto-switch off", st: func(s *state.State) { s.AutoSwitch = false }, a: near, b: use(1, 0, later)},
		{name: "Desktop switching paused", st: func(s *state.State) { s.DesktopDisabled = true }, a: near, b: use(1, 0, later)},
		{name: "Desktop on no account baton knows", st: func(s *state.State) { s.ActiveDesktop = nil }, a: near, b: use(1, 0, later)},
	} {
		st := state.State{AutoSwitch: true, ActiveCode: &kB, ActiveDesktop: &kA}
		if c.st != nil {
			c.st(&st)
		}
		accts := c.accts
		if accts == nil {
			accts = all
		}
		got, ok := DecideDesktop(now, st, set, accts, map[state.AccountKey]state.Usage{kA: c.a, kB: c.b, kC: c.c})
		if got != c.want || ok != (c.want != state.AccountKey{}) {
			t.Errorf("%s: %v %v, want %v", c.name, got, ok, c.want)
		}
	}
}

// A stop at a model's limit counts for longer when a switch waits because of it.
func TestStillStopped(t *testing.T) {
	before := now.Add(-39 * time.Minute)
	for _, c := range []struct {
		name       string
		until      time.Time // HitUntil: half an hour after the stop
		since      time.Time
		pct        float64
		reset      time.Time
		stillFable bool
	}{
		{"just stopped", now.Add(20 * time.Minute), now, 40, later, true}, // the readings lag behind
		{"a switch waits since then", now.Add(-10 * time.Minute), before, 100, later, true},
		{"none waited then", now.Add(-10 * time.Minute), now, 100, later, false},
		{"Fable has room", now.Add(-10 * time.Minute), before, 40, later, false},
		{"its limit reset since the last reading", now.Add(-10 * time.Minute), before, 100, now.Add(-time.Minute), false},
		{"over a day ago", now.Add(-25 * time.Hour), now.Add(-26 * time.Hour), 100, later, false},
	} {
		u := use(40, 30, later)
		u.HitModel, u.HitUntil = "Fable", c.until
		u.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: c.pct, ResetsAt: c.reset}}}
		if got := StillStopped(u, c.since, now) == "Fable"; got != c.stillFable {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// Before its account is full Desktop restarts only when that disturbs nothing, and only for an account with clearly
// more room.
func TestCanRestartBeforeTheLimit(t *testing.T) {
	in := RestartInputs{InputIdle: time.Hour, Now: now, NearLimit: true, Quiet: true}
	if g, r := CanRestartDesktop(in, set); !g {
		t.Fatalf("refused: %s", r)
	}
	for _, c := range []struct {
		mut  func(*RestartInputs)
		want string
	}{
		{func(i *RestartInputs) { i.Quiet = false }, "waiting for a quiet moment"},
		{func(i *RestartInputs) { i.NearLimit = false }, "account still has room"},
		{func(i *RestartInputs) { i.BackAt = now.Add(5 * time.Minute) }, "room again at 12:05"},
		{func(i *RestartInputs) { i.SessionBusy = true }, "session busy"},
		{func(i *RestartInputs) { i.PendingSince, i.Notice = now, set.DesktopNotice }, "switching at 12:02"},
	} {
		x := in
		c.mut(&x)
		if g, r := CanRestartDesktop(x, set); g || r != c.want {
			t.Errorf("want %q, got %v %q", c.want, g, r)
		}
	}

	failed := func(readOnly bool, ago time.Duration) state.Usage { // nothing but the reading, or the login
		u := use(10, 0, later)
		u.Err, u.ReadFailed, u.FetchedAt = "HTTP 500", readOnly, now.Add(-ago)
		return u
	}
	for _, c := range []struct {
		name    string
		cur, to state.Usage
		want    bool
	}{
		{"at the switch point", use(95, 0, later), use(40, 0, later), true},
		{"below it", use(94, 0, later), use(0, 0, later), false},
		{"the other is filling up too", use(99, 0, later), use(85, 0, later), false},
		{"the other's last reading failed", use(99, 0, later), failed(true, 10*time.Minute), true},
		{"all have for hours", use(99, 0, later), failed(true, 3*time.Hour), false},
		{"the other's login fails", use(99, 0, later), failed(false, 10*time.Minute), false},
		{"nothing known about the other", use(99, 0, later), state.Usage{}, false},
	} {
		if got := LeavesEarly(c.cur, c.to, set, now); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
