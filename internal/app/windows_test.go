package app

import (
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

// Every account shows its usage, also one without a 5-hour or 7-day limit.
func TestLabelsWithoutAFiveHourWindow(t *testing.T) {
	now := time.Now()
	fable := []state.Model{{Name: "Fable", Window: state.Window{Pct: 30, ResetsAt: now.Add(time.Hour)}}, {Name: "Old", Window: state.Window{Pct: 80, ResetsAt: now.Add(-time.Hour)}}}
	for _, c := range []struct {
		u                  state.Usage
		title, status, row string
	}{
		{state.Usage{FiveHour: &state.Window{Pct: 5}, SevenDay: &state.Window{Pct: 7}, Models: fable}, "me 5%", "baton: me 5h 5%", "✓ me  5h 5% · 7d 7% · Fable 30%"},
		{state.Usage{SevenDay: &state.Window{Pct: 7}}, "me 7d 7%", "baton: me 7d 7%", "✓ me  7d 7%"},
		{state.Usage{Models: fable}, "me Fable 30%", "baton: me Fable 30%", "✓ me  Fable 30% · Old 0%"},
		{state.Usage{}, "me", "baton: me", "✓ me"},
	} {
		u := shown(c.u, now)
		rows := []Row{{Alias: "me", Active: true, Usage: &u}}
		if a, b, d := MenuTitle(rows, "account"), StatusLine(rows), RowLabel(rows[0], time.Now()); a != c.title || b != c.status || d != c.row {
			t.Errorf("%q %q %q, want %+v", a, b, d, c)
		}
	}
	if fable[1].Pct != 80 {
		t.Error("shown changed the saved reading")
	}
}

// A window whose number is missing from the answer keeps its last one; the rest of the answer counts.
func TestAMissingNumberKeepsTheLastOne(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 40}, SevenDay: &state.Window{Pct: 100}}})
	if _, err := e.a.saveReadings([]pollResult{{key: keyA, usage: state.Usage{FiveHour: &state.Window{Pct: 10}, SevenDayUnknown: true}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	us, _ := e.a.Store.Usage()
	if u := us[keyA]; u.FiveHour.Pct != 10 || u.SevenDay == nil || u.SevenDay.Pct != 100 || !u.Limited {
		t.Fatalf("%+v", u)
	}
}
