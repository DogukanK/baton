package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// set changes settings the way `baton config` does.
func (e *env) set(t *testing.T, name, value string) {
	t.Helper()
	if err := e.a.Configure(name, value); err != nil {
		t.Fatalf("baton config %s %s: %v", name, value, err)
	}
}

func (e *env) config(t *testing.T) state.Config {
	t.Helper()
	c, err := e.a.Config()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfigure(t *testing.T) {
	e := newSwitchEnv(t)
	e.autoSwitch(t)
	e.set(t, "handoff", "off")
	e.set(t, "threshold", "90")
	e.set(t, "Strategy", "order")
	e.set(t, "cooldown", "off")
	e.set(t, "autoswitch", "off")
	want := state.DefaultConfig()
	want.ThresholdPct, want.Strategy, want.Cooldown, want.AutoSwitch = 90, state.StrategyOrder, 0, false
	want.DesktopNotice = 0 // newEnv's
	if got := e.config(t); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if st := e.state(t); st.AutoSwitch || *st.ActiveCode != keyA {
		t.Fatalf("state = %+v", st)
	}
	if err := e.a.Configure("threshold", "150"); err == nil || err.Error() != "Pick a number from 20 to 100." {
		t.Errorf("150%%: %v", err)
	}
	if err := e.a.Configure("treshold", "80"); err == nil || !strings.Contains(err.Error(), `"treshold"`) || !strings.Contains(err.Error(), "baton config") {
		t.Errorf("a name that doesn't exist: %v", err)
	}
	if got := e.config(t); got != want {
		t.Errorf("a refused value changed something: %+v", got)
	}
}

// Auto-switch isn't in settings.json, and a value that is there already needs no saving.
func TestConfigureTouchesOnlyItsOwnFile(t *testing.T) {
	e := newSwitchEnv(t)
	p := filepath.Join(paths.Home(), "settings.json")
	const theirs = `{"threshold": "80"}`
	os.WriteFile(p, []byte(theirs), 0o600)
	e.set(t, "autoswitch", "on")
	if e.set(t, "threshold", "80"); readFile(t, p) != theirs || !e.state(t).AutoSwitch {
		t.Fatalf("settings.json: %s, state %+v", readFile(t, p), e.state(t))
	}
	// An error means that nothing has changed. Here the file can be read but not written: it is a link into a folder
	// that takes no new files.
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	dir := t.TempDir()
	os.Remove(p)
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "settings.json"), []byte(theirs), 0o600), os.Symlink(filepath.Join(dir, "settings.json"), p), os.Chmod(dir, 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	e.pendingB(t)
	if err := e.a.Configure("desktop", "off"); err == nil || e.state(t).PendingDesktop == nil {
		t.Errorf("err %v, state %+v", err, e.state(t))
	}
}

// Keeping open sessions going is a setting of Claude Code's too.
func TestConfigureSessions(t *testing.T) {
	e := newEnv(t)
	e.set(t, "sessions", "on")
	if !e.config(t).KeepSessions || !strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Fatalf("on: %s", claudeSettings(t))
	}
	if err := e.a.Configure("sessions", "maybe"); err == nil || !e.config(t).KeepSessions {
		t.Fatalf("maybe: %v", err)
	}
	e.set(t, "sessions", "default")
	if e.config(t).KeepSessions || strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Fatalf("default: %s", claudeSettings(t))
	}
}

func TestResetConfig(t *testing.T) {
	e := newEnv(t)
	for name, value := range map[string]string{"threshold": "80", "cooldown": "1h", "autoupdate": "on", "sessions": "on", "autoswitch": "off"} {
		e.set(t, name, value)
	}
	if err := e.a.ResetConfig(); err != nil || e.config(t) != state.DefaultConfig() || strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Fatalf("err %v, config %+v, Claude Code's settings %s", err, e.config(t), claudeSettings(t))
	}
	// it is the way out of a file that can't be read
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"cooldown": "soon"}`), 0o600)
	if err := e.a.Configure("threshold", "80"); err == nil {
		t.Fatal("a broken file was overwritten")
	}
	if err := e.a.ResetConfig(); err != nil || e.config(t) != state.DefaultConfig() {
		t.Fatalf("err %v, config %+v", err, e.config(t))
	}
	e.set(t, "sessions", "on")
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"cooldown": "soon"}`), 0o600)
	if err := e.a.ResetConfig(); err != nil || e.config(t) != state.DefaultConfig() || strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) || e.state(t).SessionsKept {
		t.Fatalf("err %v, config %+v, Claude Code's settings %s", err, e.config(t), claudeSettings(t))
	}
	if !e.state(t).SessionsAsked {
		t.Error("baton asks about open sessions again, although the user has chosen")
	}
}

// An error means that nothing has changed, except where it says so.
func TestAFailedResetChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.set(t, "threshold", "80")
	e.set(t, "desktop", "off")
	e.set(t, "sessions", "on")
	file := filepath.Join(paths.Home(), "state.json")
	good := readFile(t, file)
	os.WriteFile(file, []byte(`{"autoSwitch": tru`), 0o600)
	err := e.a.ResetConfig()
	os.WriteFile(file, []byte(good), 0o600)
	if c := e.config(t); err == nil || c.ThresholdPct != 80 || c.Desktop != state.DesktopOff || !c.KeepSessions {
		t.Errorf("err %v, config %+v", err, c)
	}
}

// Whether open sessions go on is up to Claude Code's settings, whoever wrote it there: that is what baton shows, and a
// reset takes out only what baton put in.
func TestSessionsSettingSaysWhatClaudeCodeDoes(t *testing.T) {
	e := newSwitchEnv(t)
	own := `{"env":{"` + doctor.AccountDialogEnv + `":"1"}}`
	claudeSettings(t, own)
	if due, err := e.a.keepSessionsDue(); due || err != nil || !e.config(t).KeepSessions { // the daemon has taken note of it
		t.Fatalf("due %v, err %v, config %+v", due, err, e.config(t))
	}
	if err := e.a.ResetConfig(); err != nil || claudeSettings(t) != own || !e.config(t).KeepSessions {
		t.Fatalf("err %v, config %+v, Claude Code's settings %s", err, e.config(t), claudeSettings(t))
	}
	claudeSettings(t, `{}`) // taken out by hand
	if e.config(t).KeepSessions {
		t.Error("shown as on although Claude Code asks")
	}
	if due, err := e.a.keepSessionsDue(); due || err != nil {
		t.Errorf("baton asks about what the user has chosen themselves: %v, err %v", due, err)
	}
	if e.set(t, "sessions", "on"); !e.config(t).KeepSessions || !strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Errorf("on: %s", claudeSettings(t))
	}
}

// With a mistake in settings.json baton can't know what the user wants and does nothing by itself. It has to say so.
func TestAMistakeInTheSettingsIsTold(t *testing.T) {
	e := newSwitchEnv(t)
	(&fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}).serve(t, e)
	e.autoSwitch(t)
	e.a.updateState(func(s *state.State) { s.PendingDesktop, s.PendingSince = &keyB, time.Now() })
	mistake := func(text string) {
		os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(text), 0o600)
		for range 3 {
			e.skew += 3 * time.Minute
			e.a.notified = nil // the same text is held back for 10 minutes only
			if err := e.a.Tick(context.Background()); err == nil {
				t.Fatal("no error")
			}
		}
	}
	first := `baton does nothing by itself until this is fixed: settings.json: desktop: "of" is not auto, ask or off.`
	second := `baton does nothing by itself until this is fixed: settings.json: cooldown: 5 is not a time from 10s to 1d, like 5m, or off.`
	mistake(`{"desktop": "of"}`)
	mistake(`{"cooldown": 5}`)
	if st := e.state(t); !slices.Equal(e.notes, []string{first, second}) || *st.ActiveCode != keyA || e.dt.quits != 0 {
		t.Fatalf("Claude Code on %v, %d quits, notes %q", *st.ActiveCode, e.dt.quits, e.notes)
	}
	if us, err := e.a.Store.Usage(); err != nil || us[keyA].FiveHour == nil || us[keyA].FiveHour.Pct != 97 { // which the menu shows
		t.Fatalf("usage %+v, err %v", us[keyA], err)
	}

	c, err := e.a.Config()
	if err == nil || c.Settings != state.DefaultConfig().Settings || !c.AutoSwitch {
		t.Fatalf("%+v, err %v", c, err)
	}
	if label, _, on, click := AutoSwitchItem(c, err); on || click || label != "Auto-switch is off: settings.json has a mistake" {
		t.Errorf("%q, on %v, click %v", label, on, click)
	}
	tabs := e.a.SettingsTabs(nil, c, e.state(t), err)
	var there []string
	for _, tab := range tabs {
		for _, r := range tab.Rows {
			there = append(there, r.Name)
		}
	}
	if !slices.Equal(there, []string{"", ActOpenSettings, ActReset, ActAdd, ActDoctor, ActOpenLog}) || tabs[0].Rows[0].Help != "It does nothing by itself until this is fixed: cooldown: 5 is not a time from 10s to 1d, like 5m, or off." {
		t.Fatalf("%+v", tabs)
	}
	var opened []string
	e.a.run = func(name string, args ...string) ([]byte, error) { opened = append(args, name); return nil, nil }
	if err := e.a.OpenSettingsFile(); err != nil || !slices.Equal(opened, []string{"-t", filepath.Join(paths.Home(), "settings.json"), "/usr/bin/open"}) {
		t.Errorf("opened %q, err %v", opened, err)
	}

	if c := e.settingsCheck(); c.OK || c.Warn || !strings.HasPrefix(c.Detail, "settings.json: cooldown: 5 is not") {
		t.Errorf("doctor: %+v", c)
	}

	e.notes = nil
	os.Remove(filepath.Join(paths.Home(), "settings.json"))
	if c := e.settingsCheck(); !c.OK {
		t.Errorf("doctor: %+v", c)
	}
	e.skew += 3 * time.Minute
	if err := e.a.Tick(context.Background()); err != nil || *e.state(t).ActiveCode != keyB {
		t.Fatalf("fixed: Claude Code on %v, err %v", *e.state(t).ActiveCode, err)
	}
	mistake(`{"cooldown": 5}`)
	if countOf(e.notes, second) != 1 {
		t.Errorf("made again: %q", e.notes)
	}
}

// settingsCheck is what baton doctor says about settings.json.
func (e *env) settingsCheck() doctor.Check {
	all := doctor.Run(e.a.DoctorEnv())
	return all[slices.IndexFunc(all, func(c doctor.Check) bool { return c.Name == "Settings" })]
}

// A name nothing reads doesn't stop baton, but what the user meant with it doesn't happen. So they hear of it, once.
func TestAnUnknownSettingIsTold(t *testing.T) {
	e := newSwitchEnv(t)
	(&fakeAPI{usage: map[string]int{"at-" + acctA: 97, "at-B": 10}}).serve(t, e)
	e.autoSwitch(t)
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"notifications": "important", "tresholdPct": 99, "foo": 1}`), 0o600)
	for range 3 {
		e.a.notified = nil
		e.skew += 3 * time.Minute
		if err := e.a.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if want := "Nothing reads this in settings.json: foo, tresholdPct. baton config shows every setting."; countOf(e.notes, want) != 1 || *e.state(t).ActiveCode != keyB {
		t.Errorf("Claude Code on %v, notes %q, want %q", *e.state(t).ActiveCode, e.notes, want)
	}
	if c := e.settingsCheck(); c.OK || !c.Warn || c.Detail != "nothing reads this in settings.json: foo, tresholdPct" {
		t.Errorf("doctor: %+v", c)
	}
}

func TestConfigText(t *testing.T) {
	c := state.DefaultConfig()
	c.ThresholdPct, c.Notifications = 90, state.NotifyImportant
	text := ConfigText(c)
	for _, x := range state.AllSettings {
		if row := regexp.MustCompile(`(?m)^  ` + x.Name + ` .*`).FindString(text); strings.Index(row, x.Help) != 26 { // all below each other
			t.Errorf("%q in\n%s", row, text)
		}
		if x.Group != "" && !strings.Contains(text, "\n"+x.Group+"\n") {
			t.Errorf("no heading %s in\n%s", x.Group, text)
		}
	}
	if !strings.Contains(text, "(default 95%)") || !strings.Contains(text, "(default all)") || strings.Count(text, "(default") != 2 {
		t.Errorf("only the changed settings show their default:\n%s", text)
	}
	x, _ := state.FindSetting("threshold")
	if got, want := SettingText(x, c), "threshold is 90% (default 95%).\nHow full an account gets before baton switches.\nIt takes a number from 20 to 100.\n"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// what a word stands for is told too
	if want := "strategy      best      which account comes next: best or order\n"; !strings.Contains(text, want) {
		t.Errorf("no %q in\n%s", want, text)
	}
	x, _ = state.FindSetting("strategy")
	if got, want := SettingText(x, c), "strategy is best.\nWhich account comes next.\nIt takes best (the one with the most room) or order (the next one in order).\n"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// Scripts read these names since 0.2.
func TestConfigForScripts(t *testing.T) {
	got := ConfigValues(state.DefaultConfig())
	for name, want := range map[string]any{"threshold": 95.0, "strategy": "best", "autoSwitch": true, "chatHandoff": false, "keepSessions": false,
		"autoContinue": false, "autoUpdate": false, "margin": 10.0, "cooldown": "5m"} {
		if got[name] != want {
			t.Errorf("%s = %v, want %v", name, got[name], want)
		}
	}
	if len(got) != len(state.AllSettings) {
		t.Errorf("%d values for %d settings: %v", len(got), len(state.AllSettings), slices.Sorted(maps.Keys(got)))
	}
}

// row is name's line in the Settings window, and the tab it is on.
func (e *env) row(t *testing.T, name string) (tab string, row SettingsRow) {
	t.Helper()
	for _, x := range e.a.SettingsTabs(nil, e.config(t), e.state(t), nil) {
		for _, r := range x.Rows {
			if r.Name != name {
				continue
			}
			if tab != "" {
				t.Errorf("%s is on %s and on %s", name, tab, x.Title)
			}
			tab, row = x.Title, r
		}
	}
	if tab == "" {
		t.Fatalf("%s isn't in the window", name)
	}
	return tab, row
}

// Every value the window offers can be picked, and shows from then on.
func TestSettingsTabsSetEverySetting(t *testing.T) {
	e := newEnv(t)
	for _, x := range state.AllSettings {
		e.set(t, "autoswitch", "on") // else some have no use
		e.set(t, "autocontinue", "on")
		e.set(t, "desktop", "auto")
		tab, row := e.row(t, x.Name)
		if tab != cmp.Or(x.Group, "General") || row.Label != x.Label || row.Help != sentence(x.Help) || row.Off || row.Advanced != x.Advanced {
			t.Errorf("%s on %s: %+v", x.Name, tab, row)
		}
		if row.Kind == RowSwitch {
			for _, v := range []string{"on", "off"} {
				e.set(t, x.Name, v)
				if _, row := e.row(t, x.Name); row.On != (v == "on") {
					t.Errorf("%s is %s and shows %v", x.Name, v, row.On)
				}
			}
			continue
		}
		if row.Kind != RowChoice || len(row.Choices) < 2 || (row.Type != "") != x.Open() {
			t.Errorf("%s: %+v", x.Name, row)
		}
		for _, v := range row.Choices {
			e.set(t, x.Name, v.Value)
			if _, now := e.row(t, x.Name); now.Value != v.Value || len(now.Choices) != len(row.Choices) {
				t.Errorf("%s is %s and shows %s of %v", x.Name, v.Value, now.Value, now.Choices)
			}
		}
	}
}

// A value the user typed is one to pick from while it is set.
func TestSettingsTabsTypedValue(t *testing.T) {
	e := newEnv(t)
	_, row := e.row(t, "cooldown")
	if n := len(row.Choices); row.Value != "5m" || row.Type != "Type a time from 10s to 1d, like 5m, or off." {
		t.Errorf("%d choices, %+v", n, row)
	}
	n := len(row.Choices)
	e.set(t, "cooldown", "40 min")
	if _, row = e.row(t, "cooldown"); row.Value != "40m" || len(row.Choices) != n+1 || row.Choices[n] != (state.Choice{Value: "40m", Label: "40 minutes"}) {
		t.Errorf("%+v", row)
	}
	e.set(t, "cooldown", "5m")
	if _, row = e.row(t, "cooldown"); len(row.Choices) != n {
		t.Errorf("%+v", row)
	}
	for value, want := range map[string]string{"40 min": "", "default": "", "forty": "Pick a time from 10s to 1d, like 5m, or off."} {
		if got := e.a.CheckTyped("cooldown", value); got != want {
			t.Errorf("%s: %q, want %q", value, got, want)
		}
	}
}

func TestSettingsTabsShape(t *testing.T) {
	e := newEnv(t)
	rows := []Row{{Name: "main"}, {Name: "backup"}}
	var titles []string
	for _, tab := range e.a.SettingsTabs(rows, e.config(t), e.state(t), nil) {
		titles = append(titles, tab.Title)
		if tab.Icon == "" {
			t.Errorf("%s has no icon", tab.Title)
		}
		for _, r := range tab.Rows {
			if _, setting := state.FindSetting(r.Name); setting == (r.Kind == RowButton || r.Kind == RowMenu) {
				t.Errorf("%s is a setting: %v, and a %s", r.Name, setting, r.Kind)
			}
			if r.Label == "" || r.Help == "" || (r.Kind == RowButton || r.Kind == RowMenu) != (r.Button != "") || r.Name == ActReset && r.Confirm == "" {
				t.Errorf("%s: %+v", tab.Title, r)
			}
		}
	}
	if want := []string{"General", "Accounts", "Claude Desktop", "Notifications", "Chats and sessions", "Updates", "Troubleshooting"}; !slices.Equal(titles, want) {
		t.Errorf("tabs %q, want %q", titles, want)
	}
}

func TestSettingsTabsUnused(t *testing.T) {
	e := newEnv(t)
	e.set(t, "desktop", "off")
	if _, row := e.row(t, "postpone"); !row.Off || row.Help != "How long Postpone holds a restart back. Not used now: baton leaves Claude Desktop alone." {
		t.Errorf("%+v", row)
	}
}

// The window has what the doctor found, without the checks that passed.
func TestDoctorInTheWindow(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.run = func(string, ...string) ([]byte, error) { return nil, errors.New("not loaded") }
	if _, row := e.row(t, ActDoctor); row.Off || row.Help != "Checks whether everything baton needs is in order." {
		t.Errorf("%+v", row)
	}
	e.a.RunChecks(context.Background(), func() {
		if _, row := e.row(t, ActDoctor); !row.Off || row.Help != "Checking…" {
			t.Errorf("%+v", row)
		}
		e.a.RunChecks(context.Background(), func() { t.Error("a second one started") })
	})
	tab, row := e.row(t, "check Login item")
	if tab != "Troubleshooting" || row.Label != "! Login item" || row.Help != "baton won't start at login. Run baton install." || row.Kind != RowText {
		t.Errorf("%s: %+v", tab, row)
	}
	bad := 0
	for _, x := range e.a.SettingsTabs(nil, e.config(t), e.state(t), nil) {
		for _, r := range x.Rows {
			if strings.HasPrefix(r.Name, "check ") && r.Name != ActCheckUpdate {
				bad++
			}
		}
	}
	all := len(e.a.checks)
	if _, row := e.row(t, ActDoctor); row.Off || bad == 0 || !strings.HasPrefix(row.Help, fmt.Sprintf("%d of %d checks passed at ", all-bad, all)) {
		t.Errorf("%d bad: %+v", bad, row)
	}
	e.a.checks = []doctor.Check{{Name: "one", OK: true}, {Name: "two", OK: true, Detail: "version 24"}}
	if _, row := e.row(t, ActDoctor); !strings.HasPrefix(row.Help, "All 2 checks passed at ") {
		t.Errorf("%+v", row)
	}
}
