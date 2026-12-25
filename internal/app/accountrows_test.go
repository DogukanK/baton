package app

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

// accountsRow is the row of the account called name in the Settings window.
func (e *switchEnv) accountsRow(t *testing.T, name string) SettingsRow {
	t.Helper()
	rows, err := e.a.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range accountRows(rows, e.state(t), e.a.clock()) {
		if r.Label == name {
			return r
		}
	}
	t.Fatalf("no row for %s", name)
	return SettingsRow{}
}

// pickItem clicks label in the menu of the account called name, and types value if it asks for one.
func (e *switchEnv) pickItem(t *testing.T, name, label, value string) error {
	t.Helper()
	for _, it := range e.accountsRow(t, name).Items {
		if it.Label != label {
			continue
		}
		if it.Off {
			t.Fatalf("%s: %s is off", name, label)
		}
		act, k, ok := CutAccountAct(it.Name)
		if !ok {
			t.Fatalf("%s: %q names no account", name, it.Name)
		}
		return e.a.AccountAct(act, k, value)
	}
	t.Fatalf("%s: no %s", name, label)
	return nil
}

func (e *switchEnv) order(t *testing.T) string {
	t.Helper()
	rows, err := e.a.List()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i, r := range rows {
		if r.Slot != i+1 {
			t.Errorf("%s has number %d in place %d", r.Name, r.Slot, i+1)
		}
		names = append(names, r.Name)
	}
	return strings.Join(names, " ")
}

func TestAccountsTab(t *testing.T) {
	e := newSwitchEnv(t)
	off := func(name string) (labels []string) {
		for _, it := range e.accountsRow(t, name).Items {
			if it.Off {
				labels = append(labels, it.Label)
			}
		}
		return labels
	}
	// both apps are on work, so it can't go
	if got := off("work"); !slices.Equal(got, []string{"Move Up", "Remove…"}) {
		t.Errorf("work can't: %q", got)
	}
	if got := off("home"); !slices.Equal(got, []string{"Move Down"}) {
		t.Errorf("home can't: %q", got)
	}
	if got := e.accountsRow(t, "work").Help; got != "a@x.com · Claude Code and Desktop are on it\n5h 100%" {
		t.Errorf("%q", got)
	}
	if got := e.accountsRow(t, "home").Help; got != "b@x.com\nNo usage read yet" {
		t.Errorf("%q", got)
	}

	if err := e.pickItem(t, "home", "Move Up", ""); err != nil || e.order(t) != "home work" {
		t.Errorf("%s, err %v", e.order(t), err)
	}
	if err := e.pickItem(t, "home", "Move Down", ""); err != nil || e.order(t) != "work home" {
		t.Errorf("%s, err %v", e.order(t), err)
	}
	if err := e.pickItem(t, "home", "Leave Out of Auto-Switch", ""); err != nil || !strings.HasSuffix(e.accountsRow(t, "home").Help, "auto-switch off") {
		t.Errorf("%q, err %v", e.accountsRow(t, "home").Help, err)
	}
	// a label can be older than what `baton disable` has done meanwhile
	if err := e.a.AccountAct(ActLeaveOut, keyB, ""); err != nil || !strings.HasSuffix(e.accountsRow(t, "home").Help, "auto-switch off") {
		t.Errorf("%q, err %v", e.accountsRow(t, "home").Help, err)
	}
	if err := e.pickItem(t, "home", "Use for Auto-Switch", ""); err != nil || strings.Contains(e.accountsRow(t, "home").Help, "auto-switch off") {
		t.Errorf("%q, err %v", e.accountsRow(t, "home").Help, err)
	}
	rename := accountAct(ActRename, keyB)
	for value, want := range map[string]string{"main": "", "": "", "3": "An alias can't be a number, it would clash with slot numbers.", "work": `Alias "work" is already in use.`} {
		if got := e.a.CheckTyped(rename, value); got != want {
			t.Errorf("%q: %q, want %q", value, got, want)
		}
	}
	if err := e.pickItem(t, "home", "Rename…", " main "); err != nil || e.order(t) != "work main" {
		t.Errorf("%s, err %v", e.order(t), err)
	}
	if err := e.pickItem(t, "main", "Remove…", ""); err != nil || e.order(t) != "work" {
		t.Errorf("%s, err %v", e.order(t), err)
	}
	if err := e.a.AccountAct(ActMoveUp, keyB, ""); !errors.Is(err, errNotSaved) {
		t.Errorf("a removed account: %v", err)
	}
}

func TestCutAccountAct(t *testing.T) {
	for _, name := range []string{"threshold", ActAdd, ActReset, "", "x"} {
		if act, _, ok := CutAccountAct(name); ok {
			t.Errorf("%q is %q with an account", name, act)
		}
	}
	if act, k, ok := CutAccountAct(accountAct(ActMoveUp, keyB)); !ok || act != ActMoveUp || k != keyB {
		t.Errorf("%q %v %v", act, k, ok)
	}
}

// Near the limit what counts is when there is room again.
func TestRowLabelNearTheLimit(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.Local)
	win := func(pct float64, in time.Duration) *state.Window {
		return &state.Window{Pct: pct, ResetsAt: now.Add(in)}
	}
	r := Row{Name: "work", Email: "a@x.com", Usage: &state.Usage{FiveHour: win(92, 150*time.Minute), SevenDay: win(79.9, 50*time.Hour)}}
	if got := RowLabel(r, now); got != "\u2003 work  5h 92% (resets 14:30) · 7d 79%" {
		t.Errorf("%q", got)
	}
	r.Usage.SevenDay.Pct = 80
	if got := RowLabel(r, now); got != "\u2003 work  5h 92% (resets 14:30) · 7d 80% (resets Dec 27 14:00)" {
		t.Errorf("%q", got)
	}
	for click, r := range map[string]Row{"Click to switch to it": {}, "Claude Code is on this account": {Active: true}, "Click to sign in again": {Active: true, Unhealthy: true}} {
		if got := RowTip(r, now); !strings.HasSuffix(got, "\n"+click) {
			t.Errorf("%q, want %q", got, click)
		}
	}
}

func TestAllFullLabel(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.Local)
	set := state.DefaultConfig().Settings
	row := func(name string, pct float64, in time.Duration) Row {
		return Row{Name: name, Key: state.AccountKey{AccountUUID: name}, Usage: &state.Usage{FiveHour: &state.Window{Pct: pct, ResetsAt: now.Add(in)}}}
	}
	work, home, free := row("work", 97, 3*time.Hour), row("home", 100, 150*time.Minute), row("free", 5, time.Hour)
	work.Active = true
	off, sick, unread, unknown := free, free, free, home
	off.Disabled, sick.Unhealthy, unread.Usage = true, true, nil
	unknown.Usage = &state.Usage{FiveHour: &state.Window{Pct: 100}}
	const both = "All accounts are nearly full. First reset: home at 14:30"
	for _, c := range []struct {
		name, want string
		rows       []Row
	}{
		{"both", both, []Row{work, home}},
		{"one has room", "", []Row{work, home, free}},
		{"baton doesn't use the one with room", both, []Row{work, home, off}},
		{"that one needs a sign-in", both, []Row{work, home, sick}},
		{"one isn't read yet", "", []Row{work, home, unread}},
		{"only one account", "", []Row{home}},
		{"none", "", nil},
		{"the first reset isn't known", "All accounts are nearly full. First reset: work at 15:00", []Row{work, unknown}},
		{"no reset is known", "All accounts are nearly full", []Row{unknown, unknown}},
	} {
		if got := AllFullLabel(c.rows, set, now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
