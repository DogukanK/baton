package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/state"
)

// With notifications on important baton is silent as long as it gets by without the user.
func TestImportantNotificationsOnly(t *testing.T) {
	soon, later := time.Now().Add(10*time.Minute), hour()
	usage := func(e *switchEnv, a, b float64, reset time.Time) {
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: a, ResetsAt: reset}}, keyB: {FiveHour: &state.Window{Pct: b, ResetsAt: reset}}})
	}
	const switched = "Switched Claude Code from work to home."
	desktop := []string{"Switching Claude Desktop to home", "Continue a chat from work?"}
	for name, c := range map[string]struct {
		do              func(e *switchEnv)
		news, important []string // how the texts begin; the important ones come first
	}{
		"a switch in time":                    {func(e *switchEnv) { usage(e, 97, 10, later) }, append([]string{switched}, desktop...), nil},
		"a switch once a session has stopped": {func(e *switchEnv) { usage(e, 100, 10, later) }, desktop, []string{switched}},
		"one that stopped at a model's limit": {func(e *switchEnv) {
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 10}, HitUntil: later, HitModel: "Fable"}, keyB: {FiveHour: &state.Window{Pct: 10}}})
		}, desktop, []string{switched}},
		"one that goes on by itself": {func(e *switchEnv) {
			usage(e, 100, 10, later)
			e.set(t, "autocontinue", "on")
			e.a.updateState(func(s *state.State) {
				s.StoppedSessions = map[string]state.StoppedSession{"s1": {WakesUntil: time.Now().Add(time.Minute)}} // its hook waits
			})
		}, append([]string{switched}, desktop...), nil},
		"a switch that fails": {func(e *switchEnv) {
			usage(e, 97, 10, later)
			e.a.swap = func(keychain.Keychain, state.AccountKey, state.AccountKey, map[string]any) error {
				return errors.New("locked")
			}
		}, nil, []string{"Couldn't switch Claude Code."}},
		"a reset soon":               {func(e *switchEnv) { usage(e, 97, 10, soon) }, []string{"work has room again at "}, nil},
		"nearly full":                {func(e *switchEnv) { usage(e, 90, 10, later) }, []string{"work is at 90% of its 5-hour limit. baton moves"}, nil},
		"nearly full, nowhere to go": {func(e *switchEnv) { usage(e, 90, 90, later) }, nil, []string{"work is at 90% of its 5-hour limit. Every other"}},
		"everything full":            {func(e *switchEnv) { usage(e, 97, 97, later) }, nil, []string{"All accounts are near their limit."}},
		"room again after everything": {func(e *switchEnv) {
			usage(e, 10, 97, later)
			e.a.updateState(func(s *state.State) { s.NotifiedAllExhausted = true })
		}, []string{"work has room again."}, nil},
	} {
		for _, mode := range []string{"all", "important"} {
			e := newSwitchEnv(t)
			e.autoSwitch(t)
			e.set(t, "notifications", mode)
			c.do(e)
			e.notes = nil
			e.a.autoSwitch(context.Background()) // one of them fails on purpose
			want := c.important
			if mode == "all" {
				want = slices.Concat(c.important, c.news)
			}
			if !slices.EqualFunc(e.notes, want, strings.HasPrefix) {
				t.Errorf("%s, %s: %q, want %q", name, mode, e.notes, want)
			}
		}
	}
}

// Used up, the account is left for one that is over a low switch point as well. That is still everything near its limit,
// which the user has heard.
func TestEverythingFullIsToldOnce(t *testing.T) {
	const full, switched = "All accounts are near their limit.", "Switched Claude Code from work to home."
	for _, byHand := range []bool{false, true} {
		e := newSwitchEnv(t)
		e.autoSwitch(t)
		e.set(t, "threshold", "50")
		e.set(t, "cooldown", "off")
		look := func(a, b float64, want ...string) {
			t.Helper()
			e.notes, e.a.notified = nil, nil
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: at5h(a, 3*time.Hour), keyB: at5h(b, 3*time.Hour)})
			if err := e.a.autoSwitch(context.Background()); err != nil {
				t.Fatal(err)
			}
			about := slices.DeleteFunc(e.notes, func(n string) bool { // Claude Code
				return !strings.HasPrefix(n, "All") && !strings.HasPrefix(n, "Switched") && !strings.Contains(n, "has room again")
			})
			if !slices.EqualFunc(about, want, strings.HasPrefix) {
				t.Fatalf("by hand %v, at %v and %v: %q, want %q", byHand, a, b, about, want)
			}
		}
		look(51, 55, full)
		if byHand {
			if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
				t.Fatal(err)
			}
			look(99, 55)
		} else {
			look(100, 55, switched)
		}
		look(100, 56)
		look(100, 5, "home has room again.")
		look(100, 56, full) // the next time is told again
		look(5, 56, "Switched Claude Code from home to work.")
		look(5, 56) // that says it all
	}
}

// Who goes back to the full account by hand and is moved off it again hears of that too, however soon.
func TestEverySwitchIsTold(t *testing.T) {
	for _, mode := range []string{"all", "important"} {
		e := newSwitchEnv(t)
		e.autoSwitch(t)
		e.setPct(keyA, 100)
		e.setPct(keyB, 10)
		e.set(t, "notifications", mode)
		e.set(t, "cooldown", "off")
		for range 2 {
			if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
				t.Fatal(err)
			}
			e.notes = nil
			if err := e.a.autoSwitch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(e.notes) == 0 || !strings.HasPrefix(e.notes[0], "Switched Claude Code from work to home.") {
				t.Fatalf("%s: notes %q", mode, e.notes)
			}
		}
	}
}

func TestImportantNotificationsAboutUpdates(t *testing.T) {
	for mode, want := range map[string]int{"all": 1, "important": 0} {
		e := newUpdateEnv(t)
		e.set(t, "notifications", mode)
		e.a.noteUpdated()
		if e.a.autoCheckUpdate(e.ctx); len(e.notes) != want {
			t.Errorf("%s, found one: %q", mode, e.notes)
		}
		e.a.notified = nil
		if err := e.a.CheckUpdate(e.ctx, true); err != nil || len(e.notes) != want+1 { // the user asked
			t.Errorf("%s, asked: %q, err %v", mode, e.notes, err)
		}
		e.notes, e.a.version = nil, "v1.3.0"
		if e.a.noteUpdated(); len(e.notes) != want {
			t.Errorf("%s, updated: %q", mode, e.notes)
		}
	}
}
