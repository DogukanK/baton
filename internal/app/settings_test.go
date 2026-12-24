package app

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	// what the user wrote into Claude Code's settings without baton stays
	own := `{"env":{"` + doctor.AccountDialogEnv + `":"1"}}`
	os.WriteFile(filepath.Join(paths.ClaudeHome(), "settings.json"), []byte(own), 0o600)
	if err := e.a.ResetConfig(); err != nil || claudeSettings(t) != own {
		t.Fatalf("err %v, Claude Code's settings %s", err, claudeSettings(t))
	}
	// and it is the way out of a file that can't be read
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"cooldown": "soon"}`), 0o600)
	if err := e.a.Configure("threshold", "80"); err == nil {
		t.Fatal("a broken file was overwritten")
	}
	if err := e.a.ResetConfig(); err != nil || e.config(t) != state.DefaultConfig() {
		t.Fatalf("err %v, config %+v", err, e.config(t))
	}
}

func TestConfigText(t *testing.T) {
	c := state.DefaultConfig()
	c.ThresholdPct = 90
	text := ConfigText(c)
	for _, x := range state.AllSettings {
		if !strings.Contains(text, "\n  "+x.Name+" ") || !strings.Contains(text, x.Help) {
			t.Errorf("%s isn't in\n%s", x.Name, text)
		}
		if x.Group != "" && !strings.Contains(text, "\n"+x.Group+"\n") {
			t.Errorf("no heading %s in\n%s", x.Group, text)
		}
	}
	if !strings.Contains(text, "(default 95%)") || strings.Count(text, "(default") != 1 {
		t.Errorf("only the changed setting shows its default:\n%s", text)
	}
	x, _ := state.FindSetting("threshold")
	if got, want := SettingText(x, c), "threshold is 90% (default 95%).\nHow full an account gets before baton switches.\nIt takes a number from 20 to 100.\n"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// what a word stands for is told too
	if want := "strategy      best    which account comes next: best or order\n"; !strings.Contains(text, want) {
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

// leaves are the items of a menu that aren't submenus, by the labels that lead there.
func leaves(items []MenuItem, path string) map[string]MenuItem {
	all := map[string]MenuItem{}
	for _, it := range items {
		if len(it.Sub) > 0 {
			maps.Copy(all, leaves(it.Sub, path+it.Label+" > "))
		} else if it.Label != "" {
			all[path+it.Label] = it
		}
	}
	return all
}

// Every value the menu offers can be clicked, and has the check mark from then on.
func TestSettingsMenuSetsEverySetting(t *testing.T) {
	e := newEnv(t)
	e.set(t, "autoswitch", "on")
	for _, x := range state.AllSettings {
		if x.Name == "autoswitch" { // has its place in the main menu
			continue
		}
		values := x.Choices()
		if len(values) == 0 {
			values = []state.Choice{{Value: "on", Label: x.Label}, {Value: "off", Label: x.Label}}
		}
		for _, v := range values {
			at := func() (path string, it MenuItem) {
				for p, i := range leaves(e.a.SettingsMenu(e.config(t), e.state(t)), "") {
					if i.Name == x.Name && i.Label == v.Label && i.Ask == "" {
						if path != "" {
							t.Errorf("%s: %q is there twice", x.Name, v.Label)
						}
						path, it = p, i
					}
				}
				return path, it
			}
			path, it := at()
			if path == "" {
				t.Fatalf("%s: %q isn't in the menu", x.Name, v.Label)
			}
			if err := it.Click(""); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if c := e.config(t); x.Text(c) != v.Value {
				t.Errorf("%s: %s is %s, want %s", path, x.Name, x.Text(c), v.Value)
			}
			if _, it := at(); it.Checked == (len(x.Choices()) == 0 && v.Value == "off") {
				t.Errorf("%s: %s shows a check mark: %v", path, v.Value, it.Checked)
			}
		}
	}
}

// What there is to pick from isn't deeper in the menu than it has to be, and every setting says what it does.
func TestSettingsMenuShape(t *testing.T) {
	e := newEnv(t)
	menu := e.a.SettingsMenu(e.config(t), e.state(t))
	all := leaves(menu, "")
	for path, checked := range map[string]bool{
		"Next account: The one with the most room > The next one in order": false, // without a group it needs its name
		"Claude Desktop > Switch it when it's safe":                        true,  // the group is about it
		"Claude Desktop > Leave it alone":                                  false,
		"Notifications > Tell me about every step":                         true,
		"Updates > Install automatically":                                  false,
	} {
		if it, ok := all[path]; !ok || it.Checked != checked {
			t.Errorf("%s: there %v, checked %v", path, ok, it.Checked)
		}
	}
	for _, g := range menu {
		if g.Label != "Claude Desktop" {
			continue
		}
		var labels []string
		for _, it := range g.Sub {
			labels = append(labels, it.Label)
		}
		if len(labels) < 5 || labels[3] != "" || !strings.HasPrefix(labels[4], "Tell me before it restarts") {
			t.Errorf("no line below the first three: %q", labels)
		}
	}
	tips := map[string]bool{}
	var walk func([]MenuItem)
	walk = func(items []MenuItem) {
		for _, it := range items {
			tips[it.Tip] = true
			walk(it.Sub)
		}
	}
	walk(append(menu, e.a.AutoSwitchItem(e.config(t))))
	for _, x := range state.AllSettings {
		if !tips[strings.ToUpper(x.Help[:1])+x.Help[1:]+"."] {
			t.Errorf("%s doesn't say what it does", x.Name)
		}
	}
}

func TestSettingsMenuCustomValue(t *testing.T) {
	e := newEnv(t)
	custom := func() (label string, it MenuItem) {
		for path, it := range leaves(e.a.SettingsMenu(e.config(t), e.state(t)), "") {
			if it.Name == "cooldown" && it.Ask != "" {
				return path, it
			}
		}
		t.Fatal("no way to type a value")
		return
	}
	path, it := custom()
	if path != "Switching > Pause between switches: 5 minutes > Custom…" || it.Checked || it.Answer != "5m" || !strings.Contains(it.Ask, "a time from 10s to 1d, like 5m, or off") {
		t.Errorf("%s: %+v", path, it)
	}
	if err := it.Click("40 min"); err != nil {
		t.Fatal(err)
	}
	if path, it = custom(); path != "Switching > Pause between switches: 40 minutes > Custom (40 minutes)…" || !it.Checked || it.Answer != "40m" {
		t.Errorf("%s: %+v", path, it)
	}
	if err := it.Click("forty"); err == nil || e.config(t).Cooldown.Minutes() != 40 {
		t.Errorf("forty: %v", err)
	}
}
