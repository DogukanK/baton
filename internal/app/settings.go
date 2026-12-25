package app

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// Config is what the user has set. With a mistake in settings.json it has the defaults and the error.
func (a *App) Config() (state.Config, error) {
	set, err := a.Store.Settings()
	st, serr := a.Store.State()
	auto := st.AutoSwitch || st.ActiveCode == nil && !st.AutoSwitchChosen // the first account turns it on
	return state.Config{Settings: set, AutoSwitch: auto, KeepSessions: sessionsGoOn()}, cmp.Or(err, serr)
}

// tellMistake tells the user, once for each, what baton can't read in settings.json. With err, the one from Settings, it
// does nothing by itself, as it doesn't know what they want.
func (a *App) tellMistake(err error) {
	msg := ""
	if err != nil {
		msg = "baton does nothing by itself until this is fixed: " + err.Error() + "."
	} else if names := a.Store.UnknownSettings(); len(names) > 0 {
		msg = "Nothing reads this in settings.json: " + strings.Join(names, ", ") + ". baton config shows every setting."
	}
	if msg != "" && msg != a.mistake {
		a.notify(msg)
	}
	a.mistake = msg
}

// FindSetting is state.FindSetting with an error for people.
func FindSetting(name string) (state.Setting, error) {
	x, ok := state.FindSetting(name)
	if !ok {
		return x, fmt.Errorf("There is no setting called %q. baton config shows them all.", name)
	}
	return x, nil
}

// Configure sets the setting called name to value, as `baton config <name> <value>` has them. Its errors are for people.
func (a *App) Configure(name, value string) error {
	x, err := FindSetting(name)
	if err != nil {
		return err
	}
	if x.Name == "sessions" { // that one is in Claude Code's settings
		var c state.Config
		if err := x.Set(&c, value); err != nil {
			return err
		}
		return a.SetKeepSessions(c.KeepSessions)
	}
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	c, err := a.Config()
	if err != nil {
		return err
	}
	was := c.Settings
	if err := x.Set(&c, value); err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	if c.Settings != was {
		if err := a.Store.SaveSettings(c.Settings); err != nil {
			return err
		}
	}
	switch x.Name {
	case "autoswitch":
		st.AutoSwitch, st.AutoSwitchChosen = c.AutoSwitch, true
	case "desktop":
		if c.Desktop == state.DesktopOff {
			st.PendingAsked = false // their last word, also about a switch they had asked for
		}
	}
	if ruledOut(st, c.Settings) { // now, not with the next tick: the menu would still offer it
		st.ClearPending()
	}
	return a.Store.SaveState(st)
}

// ResetConfig puts every setting back to its default, also when settings.json can't be read any more. What the user wrote
// into Claude Code's settings stays.
func (a *App) ResetConfig() error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	st, err := a.Store.State()
	if err == nil {
		err = a.Store.SaveSettings(state.DefaultConfig().Settings)
	}
	if err == nil {
		st.AutoSwitch = true
		err = a.Store.SaveState(st)
	}
	unlock()
	if err != nil {
		return err
	}
	if err := a.undoKeepSessions(false); err != nil {
		return fmt.Errorf("Every setting is back to its default, except sessions: %w.", err)
	}
	return nil
}

// ConfigText is what `baton config` prints: every setting with its value in c, and the default of those that differ.
func ConfigText(c state.Config) string {
	var b strings.Builder
	group := ""
	for _, x := range state.AllSettings {
		if x.Group != group {
			group = x.Group
			b.WriteString("\n" + group)
		}
		help := x.Help
		if x.Means() != x.Takes() {
			help += ": " + x.Takes()
		}
		fmt.Fprintf(&b, "\n  %-13s %-9s %s%s", x.Name, x.Text(c), help, unlessDefault(x, c))
	}
	return "Settings" + b.String() + "\n"
}

// SettingText is what `baton config <name>` prints.
func SettingText(x state.Setting, c state.Config) string {
	return fmt.Sprintf("%s is %s%s.\n%s\nIt takes %s.\n", x.Name, x.Text(c), unlessDefault(x, c), sentence(x.Help), x.Means())
}

func sentence(s string) string { return strings.ToUpper(s[:1]) + s[1:] + "." }

func unlessDefault(x state.Setting, c state.Config) string {
	if x.Text(c) == x.Default {
		return ""
	}
	return " (default " + x.Default + ")"
}

// ConfigValues are the settings in c by the names `baton config --json` has for them.
func ConfigValues(c state.Config) map[string]any {
	names := map[string]string{"autoswitch": "autoSwitch", "handoff": "chatHandoff", "sessions": "keepSessions", "autocontinue": "autoContinue", "autoupdate": "autoUpdate"} // since 0.2; the others are called what they are called
	all := map[string]any{}
	for _, x := range state.AllSettings {
		name := x.Name
		if n, ok := names[name]; ok {
			name = n
		}
		all[name] = x.Value(c)
	}
	return all
}

// MenuItem is a line of the Settings menu, for internal/ui to show.
type MenuItem struct {
	Name    string // the setting it is about, or what it does: for baton.log
	Label   string // "" is a line between items
	Tip     string // shown when the pointer rests on it
	Checked bool
	Sub     []MenuItem
	Click   func(answer string) error // nil: there is nothing to click
	Ask     string                    // to ask before Click, which gets the answer
	Answer  string                    // the answer to begin with
}

// AutoSwitchItem is auto-switch's line in the main menu. mistake is Config's error.
func (a *App) AutoSwitchItem(c state.Config, mistake error) MenuItem {
	if mistake != nil {
		return MenuItem{Label: "Auto-switch is off: settings.json has a mistake"}
	}
	x, _ := state.FindSetting("autoswitch")
	return a.settingItem(x, c)
}

// SettingsMenu has all the other settings: those without a group first, then a submenu for each group. With a mistake,
// Config's error, it has the way to that instead.
func (a *App) SettingsMenu(c state.Config, st state.State, mistake error) []MenuItem {
	if mistake != nil {
		return []MenuItem{{Label: strings.TrimPrefix(mistake.Error(), "settings.json: ")},
			{Name: "open settings.json", Label: "Open settings.json", Click: func(string) error {
				_, err := a.runCmd("/usr/bin/open", "-t", filepath.Join(paths.Home(), "settings.json"))
				return err
			}}}
	}
	var top, groups []MenuItem
	add := func(group string, items ...MenuItem) {
		if group == "" {
			top = append(top, items...)
			return
		}
		i := slices.IndexFunc(groups, func(g MenuItem) bool { return g.Label == group })
		if i < 0 {
			i, groups = len(groups), append(groups, MenuItem{Label: group})
		}
		groups[i].Sub = append(groups[i].Sub, items...)
	}
	for _, x := range state.AllSettings {
		if x.Name == "autoswitch" {
			continue
		}
		item := a.settingItem(x, c)
		if x.Group != "" && item.Sub != nil && !x.Open() { // the group is about this one: its few words need no submenu
			add(x.Group, append(item.Sub, MenuItem{})...)
			continue
		}
		add(x.Group, item)
	}
	add("Updates", MenuItem{},
		MenuItem{Name: "check for updates", Label: "Check now", Click: func(string) error { return a.CheckUpdate(context.Background(), true) }},
		MenuItem{Label: lastCheck(st, a.clock())})
	return slices.Concat(top, []MenuItem{{}}, groups)
}

// settingItem is x in a menu: a check mark for on and off, else a submenu with the values to pick from.
func (a *App) settingItem(x state.Setting, c state.Config) MenuItem {
	to := func(value string) func(string) error {
		return func(string) error { return a.Configure(x.Name, value) }
	}
	now, tip := x.Text(c), sentence(x.Help)
	if on, ok := x.Value(c).(bool); ok {
		return MenuItem{Name: x.Name, Label: x.Label, Tip: tip, Checked: on, Click: to(map[bool]string{true: "off", false: "on"}[on])}
	}
	item, other := MenuItem{Name: x.Name, Label: x.Label + ": " + x.Shown(c), Tip: tip}, true
	for _, v := range x.Choices() {
		item.Sub = append(item.Sub, MenuItem{Name: x.Name, Label: v.Label, Tip: tip, Checked: v.Value == now, Click: to(v.Value)})
		other = other && v.Value != now
	}
	if x.Open() {
		custom := MenuItem{Name: x.Name, Label: "Custom…", Tip: tip, Checked: other, Answer: now,
			Ask:   x.Label + ": " + x.Help + ".\n\nType " + x.Takes() + ".",
			Click: func(answer string) error { return a.Configure(x.Name, answer) }}
		if other {
			custom.Label = "Custom (" + x.Shown(c) + ")…"
		}
		item.Sub = append(item.Sub, custom)
	}
	return item
}
