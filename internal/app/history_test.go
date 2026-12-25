package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// history is what the Settings window says about the last switches, without the times.
func (e *switchEnv) history(t *testing.T) string {
	t.Helper()
	row, ok := e.a.historyRow(e.a.clock())
	if !ok {
		return ""
	}
	var lines []string
	for l := range strings.SplitSeq(row.Help, "\n") {
		_, l, _ = strings.Cut(l, " · ")
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

func (e *switchEnv) wantHistory(t *testing.T, lines ...string) {
	t.Helper()
	if got, want := e.history(t), strings.Join(lines, "\n"); got != want {
		t.Errorf("history:\n%s\nwant:\n%s", got, want)
	}
}

func TestHistory(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}
	api.serve(t, e)
	e.wantHistory(t)
	e.autoSwitch(t)
	e.a.idle = func() (time.Duration, error) { return 0, nil } // Desktop waits
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	auto := "Claude Code: work → home (5-hour limit at 97%)"
	e.wantHistory(t, auto)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil { // it is there already
		t.Fatal(err)
	}
	e.wantHistory(t, auto)
	if switched, reason, err := e.a.TryDesktop(context.Background(), true); !switched {
		t.Fatal(reason, err)
	}
	desk := "Desktop: work → home (by you)" // it was asked for again while Desktop waited
	e.wantHistory(t, desk, auto)
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	asked := "Claude Code: home → work (by you)"
	e.wantHistory(t, asked, desk, auto)
	e.login(t, acctB, orgB, hour()) // in Claude Code itself
	e.a.FollowCodeLogin(context.Background())
	e.a.FollowCodeLogin(context.Background())
	e.wantHistory(t, "Claude Code: work → home (you logged in)", asked, desk, auto)
	if _, row := e.row(t, "history"); row.Label != "Recent switches" || row.Kind != RowText {
		t.Errorf("%+v", row)
	}

	// it never stands in the way of a switch
	p := filepath.Join(paths.Home(), "history.json")
	if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.wantHistory(t)
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	e.wantHistory(t, asked)
	for range 30 {
		e.a.remember(state.Switched{From: keyA, To: state.AccountKey{AccountUUID: "gone"}, Why: state.WhyLimit})
	}
	if h, err := e.a.Store.History(); err != nil || len(h) != 20 {
		t.Errorf("%d kept, err %v", len(h), err)
	}
	if got := strings.Split(e.history(t), "\n"); len(got) != historyShow || got[0] != "Claude Code: work → a removed account (at a limit)" {
		t.Errorf("%q", got)
	}
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "@") {
		t.Error("an email in history.json")
	}
}

func TestWhyLimit(t *testing.T) {
	now := time.Now()
	win := func(pct float64) *state.Window { return &state.Window{Pct: pct, ResetsAt: now.Add(time.Hour)} }
	p := engine.Point{FiveHour: 95, SevenDay: 80}
	for _, c := range []struct {
		u     state.Usage
		limit string
		pct   float64
	}{
		{state.Usage{FiveHour: win(96), SevenDay: win(10)}, "5-hour", 96},
		{state.Usage{FiveHour: win(96), SevenDay: win(85)}, "weekly", 85},
		{state.Usage{FiveHour: win(95), SevenDay: win(10)}, "5-hour", 95},
		{state.Usage{FiveHour: win(20), HitUntil: now.Add(time.Minute), HitModel: "Opus"}, "Opus", 100},
		{state.Usage{FiveHour: win(20), HitUntil: now.Add(time.Minute)}, "", 0},
	} {
		if limit, pct := whyLimit(c.u, p, now); limit != c.limit || pct != c.pct {
			t.Errorf("%+v: %s %v, want %s %v", c.u, limit, pct, c.limit, c.pct)
		}
	}
}

// The notice about an automatic switch can undo it, and auto-switch then keeps its hands off until the account is used up.
func TestSwitchBack(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.a.idle = func() (time.Duration, error) { return 0, nil }
	var from, to state.AccountKey
	text := ""
	e.a.NotifySwitched = func(s string, f, t state.AccountKey) bool { text, from, to = s, f, t; return true }
	tick := func() state.State {
		t.Helper()
		if err := e.a.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		return e.state(t)
	}
	tick()
	if from != keyA || to != keyB || !strings.HasPrefix(text, "Switched Claude Code from work to home.") || countOf(e.notes, text) != 0 {
		t.Fatalf("%q from %v to %v, notes %q", text, from, to, e.notes)
	}
	if err := e.a.SwitchBack(context.Background(), from, to); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.ActiveCode != keyA || st.PendingDesktop != nil || st.Stay == nil {
		t.Fatalf("%+v", st)
	}
	e.skew += 20 * time.Minute // the pause after a switch is over
	if st := tick(); *st.ActiveCode != keyA {
		t.Fatal("auto-switch took it away again")
	}
	// clicked again, in an old notice
	if err := e.a.SwitchBack(context.Background(), keyA, keyB); !errors.Is(err, errMovedOn) || *e.state(t).ActiveCode != keyA {
		t.Errorf("%v", err)
	}
	api.set(func() { api.usage["at-"+acctA] = 100 })
	from, text = state.AccountKey{}, ""
	e.skew += 20 * time.Minute
	if st := tick(); *st.ActiveCode != keyB || st.Stay != nil {
		t.Fatalf("%+v", st)
	}
	if text != "" || countOf(e.notes, "Switched Claude Code from work to home. A session stopped by the limit goes on when you send it a message.") != 1 {
		t.Errorf("a button to go back to a used-up account: %q, notes %q", text, e.notes)
	}
}

func TestSwitchBackThatFails(t *testing.T) {
	e := newSwitchEnv(t)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	accts, _ := e.a.Store.Accounts()
	accts[0].Unhealthy = true
	e.a.Store.SaveAccounts(accts)
	if err := e.a.SwitchBack(context.Background(), keyA, keyB); err == nil || e.state(t).Stay != nil {
		t.Errorf("err %v, stay %v", err, e.state(t).Stay)
	}
}

// An account that has room again needs no holding: auto-switch leaves it at the switch point as ever.
func TestSwitchBackOnceThereIsRoom(t *testing.T) {
	e := newSwitchEnv(t)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 5, ResetsAt: hour()}}})
	if err := e.a.SwitchBack(context.Background(), keyA, keyB); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.ActiveCode != keyA || st.Stay != nil {
		t.Errorf("%+v", st)
	}
}

// A login the user made is noted once, also when the switches after it are refused.
func TestHistoryOfARefusedSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	writeHook(t, "pre-switch", "exit 3\n", 0o700)
	e.login(t, acctB, orgB, hour())
	for range 3 {
		if err := e.a.SwitchCode(context.Background(), keyA); err == nil {
			t.Fatal("not refused")
		}
	}
	e.wantHistory(t, "Claude Code: work → home (you logged in)")
}
