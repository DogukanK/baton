package app

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/l10n"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

var english = regexp.MustCompile(`(^|\s)(the|is|are|you|your|and|of|to|by|at)(\s|$|[).])`)

// wantTurkish checks that everything in texts has a translation. The tests of notices use it, so a new notice needs one.
func wantTurkish(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if out, ok := l10n.Turkish(s); !ok || english.MatchString(strings.ReplaceAll(out, "unexpected end of JSON input", "")) { // that is Go's
			t.Errorf("not in internal/l10n/tr.go: %q gives %q", s, out)
		}
	}
}

// Everything the Settings window can show is translated.
func TestTabsInTurkish(t *testing.T) {
	now := time.Now()
	e := newSwitchEnv(t)
	rows, err := e.a.List()
	if err != nil {
		t.Fatal(err)
	}
	rows[1].Disabled, rows[1].Unhealthy = true, true
	for _, x := range []state.Switched{{Why: state.WhyAsked}, {Why: state.WhyLogin}, {Why: state.WhyLimit}, {Desktop: true},
		{Why: state.WhyLimit, Limit: "5-hour", Pct: 96}, {Why: state.WhyLimit, Limit: "weekly", Pct: 96}} {
		x.From, x.To = keyA, keyB
		if err := e.a.Store.AddHistory(x); err != nil {
			t.Fatal(err)
		}
	}
	check := func(c state.Config, st state.State, mistake error) {
		t.Helper()
		for _, tab := range e.a.SettingsTabs(rows, c, st, mistake) {
			wantTurkish(t, tab.Title)
			for _, r := range tab.Rows {
				wantTurkish(t, r.Label, r.Help, r.Type, r.Button, strings.TrimSuffix(r.Button, "…"), r.Confirm)
				for _, x := range r.Choices {
					wantTurkish(t, x.Label)
				}
				for _, x := range r.Items {
					wantTurkish(t, x.Label, x.Ask, x.Help, x.Button)
				}
			}
		}
	}
	c := state.DefaultConfig()
	check(c, state.State{ActiveDesktop: &keyA}, nil)
	check(c, state.State{ActiveDesktop: &keyB, UpdateCheckedAt: now}, nil)
	c.AutoSwitch, c.Desktop, c.AutoContinue = false, state.DesktopOff, true
	check(c, state.State{UpdateCheckedAt: now.Add(-48 * time.Hour), UpdateCheckFailed: true}, nil)
	c.Desktop, c.Cooldown, c.HysteresisPct = state.DesktopAsk, 100*time.Minute, 1
	check(c, state.State{}, nil)
	e.a.checking = true
	check(c, state.State{}, nil)
	e.a.checking, e.a.checked, e.a.checks = false, now, []doctor.Check{{Name: "Settings", OK: true}}
	check(c, state.State{}, nil)
	e.a.RunChecks(t.Context(), func() {})
	check(c, state.State{}, nil)
	for _, json := range []string{`{"cooldown": "x"}`, `{"threshold": []}`, `{"shortcut": "b"}`} {
		os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(json), 0o600)
		_, err := e.a.Store.Settings()
		if err == nil {
			t.Fatalf("%s was taken", json)
		}
		check(c, state.State{}, err)
	}

	for name, values := range map[string][]string{"cooldown": {"x"}, "threshold": {"x"}, "weekly": {"x"}, "shortcut": {"b"}, "poll": {"x"}, accountAct(ActRename, keyB): {"3", "work"}} {
		os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte("{}"), 0o600)
		for _, v := range values {
			wrong := e.a.CheckTyped(name, v)
			if wrong == "" {
				t.Errorf("%s %s was taken", name, v)
			}
			wantTurkish(t, wrong)
		}
	}

	l10n.SetTurkish(true)
	defer l10n.SetTurkish(false)
	rows[0].Name = "Save" // a name is no word of baton's
	tabs := Localized(e.a.SettingsTabs(rows, c, state.State{}, nil))
	if tabs[0].Title != "Genel" || tabs[1].Rows[0].Label != "Save" || tabs[1].Rows[0].Items[1].Label != "Otomatik Geçişin Dışında Tut" {
		t.Errorf("%+v", tabs[:2])
	}
	history := tabs[1].Rows[len(tabs[1].Rows)-1].Help
	if !strings.Contains(history, "· Claude Code: work → home (haftalık limit: %96)\n") || !strings.Contains(history, "· Desktop: work → home\n") || !strings.HasSuffix(history, "(siz)") {
		t.Error(history)
	}
	if a, b := LocalTitle("Save"), LocalTitle("work 97%"); a != "Save" || b != "work %97" {
		t.Error(a, b)
	}
	if tabs[0].Key != "General" {
		t.Error(tabs[0].Key)
	}
	if got := LocalChat("Save · Dec 4"); got != "Save · 4 Ara" {
		t.Error(got)
	}
}

// So is the menu.
func TestMenuInTurkish(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.Local)
	win := func(pct float64, in time.Duration) *state.Window {
		return &state.Window{Pct: pct, ResetsAt: now.Add(in)}
	}
	work := Row{Name: "work", Email: "a@x.com", Active: true, Key: keyA, Usage: &state.Usage{FiveHour: win(97, 150*time.Minute), SevenDay: win(80, 50*time.Hour)}}
	home := Row{Name: "home", Email: "b@x.com", Key: keyB, Disabled: true, Stale: "usage not updated in 1h 5m", Usage: &state.Usage{FiveHour: win(99, time.Hour)}}
	sick := Row{Name: "sick", Email: "c@x.com", Unhealthy: true}
	rows := []Row{work, home, sick}
	home.Disabled = false
	set := state.DefaultConfig().Settings
	for in, want := range map[string]string{
		RowLabel(work, now):                       "✓ work  5 sa %97 (yenilenme 14:30) · 7 gün %80 (yenilenme 27 Ara 14:00)",
		RowLabel(rows[1], now):                    "\u2003 home  5 sa %99 (yenilenme 13:00)  otomatik geçiş dışında · kullanım 1 sa 5 dk önce okundu",
		RowLabel(sick, now):                       "\u2003 sick  yeniden giriş gerekli",
		RowTip(work, now):                         "a@x.com\nYenilenme: 5 sa limiti 2 sa 30 dk sonra · 7 gün limiti 2 gün 2 sa sonra\nClaude Code bu hesapta",
		RowTip(sick, now):                         "c@x.com\nYeniden giriş yapmak için tıklayın",
		AllFullLabel([]Row{work, home}, set, now): "Bütün hesaplar dolmak üzere. İlk yenilenen: home, 13:00",
		MenuTitle(rows, state.BarBoth):            "work %97 · 7 gün %80",
		MenuTitle(rows, state.BarUsage) + " ↑":    "%97 ↑",
	} {
		if got, ok := l10n.Turkish(in); !ok || got != want {
			t.Errorf("%q gives %q, %v, want %q", in, got, ok, want)
		}
	}
	for _, show := range []string{state.BarAccount, state.BarBoth, state.BarUsage, state.BarIcon} {
		for _, update := range []string{"", "1.2.3"} {
			title, tip, _ := MenuBar(rows, show, update, now)
			wantTurkish(t, title, tip)
		}
	}
	for _, mistake := range []error{nil, errors.New("x")} {
		label, tip, _, _ := AutoSwitchItem(state.DefaultConfig(), mistake)
		wantTurkish(t, label, tip)
	}
	for _, check := range []string{"Desktop folder", "Desktop login files", "Desktop config", "Desktop version"} {
		wantTurkish(t, DesktopPausedLabel(state.State{DesktopDisabled: true, DesktopDisabledReason: check}, ""))
	}
}
