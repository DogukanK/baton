package app

import (
	"context"
	"errors"
	"os"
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
				s.StoppedSessions = map[string]state.StoppedSession{"s1": {Hook: os.Getpid(), Since: time.Now()}} // its hook waits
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

// Used up, the account is left for one that is over a low switch point as well. The user hears about that one too: it is
// where Claude Code is now, and may be used up next.
func TestEverythingFullIsToldOfEachAccount(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	e.set(t, "desktop", "off")
	e.set(t, "threshold", "50")
	e.set(t, "cooldown", "off")
	for i, c := range []struct {
		work, home float64
		want       string
	}{
		{51, 55, "All accounts are near their limit. Staying on work."},
		{51, 55, ""}, // once
		{100, 55, "Switched Claude Code from work to home."},
		{100, 56, "All accounts are near their limit. Staying on home."},
		{100, 100, ""},
		{100, 5, "home has room again."},
		{100, 5, ""},
	} {
		e.notes, e.a.notified = nil, nil
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: at5h(c.work, 3*time.Hour), keyB: at5h(c.home, 3*time.Hour)})
		if err := e.a.autoSwitch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(e.notes, "\n"); !strings.HasPrefix(got, c.want) || (got == "") != (c.want == "") {
			t.Fatalf("look %d, at %v and %v: %q, want %q", i+1, c.work, c.home, got, c.want)
		}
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
