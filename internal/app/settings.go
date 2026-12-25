package app

import (
	"cmp"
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

// AutoSwitchItem is auto-switch's line in the menu: what it says, and whether it is on. With a mistake, Config's error,
// there is nothing to click.
func AutoSwitchItem(c state.Config, mistake error) (label, tip string, on, click bool) {
	if mistake != nil {
		return "Auto-switch is off: settings.json has a mistake", "", false, false
	}
	x, _ := state.FindSetting("autoswitch")
	return x.Label, sentence(x.Help), c.AutoSwitch, true
}

// SettingsTab is a tab of the Settings window. internal/ui hands the tabs to the window as JSON.
type SettingsTab struct {
	Key   string // its title in English, set by Localized
	Title string
	Icon  string // an SF Symbol
	Rows  []SettingsRow
}

// SettingsRow is a line of a tab: a label with what it does below, and one control.
type SettingsRow struct {
	Name        string // the setting, or one of the actions below
	Label, Help string
	Kind        string         // RowSwitch, RowChoice, RowButton, RowMenu or RowText
	On          bool           // RowSwitch
	Value       string         // RowChoice: which of Choices it is on
	Choices     []state.Choice // RowChoice
	Type        string         // RowChoice: what to say when the user wants to type a value; "": they can't
	Button      string         // RowButton, RowMenu: its title
	Off         bool           // it does nothing now
	Advanced    bool           // folded away
	Items       []RowItem      // RowMenu
	Confirm     string         // RowButton: what to ask first
}

// RowItem is something to do in the menu of a RowMenu. One without a Label is a line.
type RowItem struct {
	Name   string // see CutAccountAct
	Label  string
	Off    bool   // it can't be done now
	Ask    string // what to ask first, with Help below it and Button to go on; "": nothing
	Help   string
	Button string
	Type   bool // the answer is a text, and Value the one to begin with
	Value  string
}

// The kinds of SettingsRow.
const (
	RowSwitch = "switch"
	RowChoice = "choice"
	RowButton = "button"
	RowMenu   = "menu"
	RowText   = "text"
)

// What the buttons in the Settings window do. No setting has such a name.
const (
	ActAdd          = "add account"
	ActCheckUpdate  = "check for updates"
	ActDoctor       = "run doctor"
	ActOpenLog      = "open log"
	ActOpenSettings = "open settings.json"
	ActReset        = "reset settings"
)

const generalTab, accountsTab, troubleTab = "General", "Accounts", "Troubleshooting"

var tabIcons = map[string]string{
	generalTab:           "gearshape",
	accountsTab:          "person.2",
	"Claude Desktop":     "macwindow",
	"Notifications":      "bell",
	"Chats and sessions": "bubble.left.and.bubble.right",
	"Updates":            "arrow.down.circle",
	troubleTab:           "wrench.and.screwdriver",
}

// SettingsTabs is the Settings window: the settings without a group, then a tab for each group. With a mistake, Config's
// error, it has the way out of that instead of the settings.
func (a *App) SettingsTabs(rows []Row, c state.Config, st state.State, mistake error) []SettingsTab {
	var tabs []SettingsTab
	add := func(title string, rows ...SettingsRow) {
		i := slices.IndexFunc(tabs, func(t SettingsTab) bool { return t.Title == title })
		if i < 0 {
			i, tabs = len(tabs), append(tabs, SettingsTab{Title: title, Icon: tabIcons[title]})
		}
		tabs[i].Rows = append(tabs[i].Rows, rows...)
	}
	accounts := append(accountRows(rows, st, a.clock()), SettingsRow{Name: ActAdd, Label: "Add an account", Kind: RowButton, Button: "Add",
		Help: "Saves the account Claude Code is logged in to now."})
	if row, ok := a.historyRow(a.clock()); ok {
		accounts = append(accounts, row)
	}
	reset := SettingsRow{Name: ActReset, Label: "Reset all settings", Help: "Your accounts stay as they are.", Kind: RowButton, Button: "Reset…",
		Confirm: "Put every setting back to its default?"}
	log := SettingsRow{Name: ActOpenLog, Label: "Log", Help: "What baton did and why. It never contains tokens, emails or chat text.", Kind: RowButton, Button: "Open Log"}
	if mistake != nil {
		add(generalTab,
			SettingsRow{Label: "baton can't read your settings", Kind: RowText,
				Help: "It does nothing by itself until this is fixed: " + strings.TrimPrefix(mistake.Error(), "settings.json: ") + "."},
			SettingsRow{Name: ActOpenSettings, Label: "Fix it yourself", Help: "The file is ~/.baton/settings.json.", Kind: RowButton, Button: "Open File"},
			reset)
		add(accountsTab, accounts...)
		add(troubleTab, append(a.checkRows(), log)...)
		return tabs
	}
	add(generalTab)
	add(accountsTab, accounts...)
	for _, x := range state.AllSettings {
		add(cmp.Or(x.Group, generalTab), settingRow(x, c))
	}
	add("Updates", SettingsRow{Name: ActCheckUpdate, Label: "Look for a new version", Help: lastCheck(st, a.clock()) + ".", Kind: RowButton, Button: "Check Now"})
	add(troubleTab, append(a.checkRows(), log, reset)...)
	return tabs
}

// settingRow is x in the Settings window: a switch for on and off, else the values to pick from.
func settingRow(x state.Setting, c state.Config) SettingsRow {
	row := SettingsRow{Name: x.Name, Label: x.Label, Help: sentence(x.Help), Advanced: x.Advanced}
	if x.Unused != nil {
		if why := x.Unused(c); why != "" {
			row.Off = true
			row.Help += " Not used now: " + why + "."
		}
	}
	if on, ok := x.Value(c).(bool); ok {
		row.Kind, row.On = RowSwitch, on
		return row
	}
	row.Kind, row.Value, row.Choices = RowChoice, x.Text(c), slices.Clone(x.Choices())
	if !slices.ContainsFunc(row.Choices, func(v state.Choice) bool { return v.Value == row.Value }) { // the user typed it
		row.Choices = append(row.Choices, state.Choice{Value: row.Value, Label: x.Shown(c)})
	}
	if x.Open() {
		row.Type = "Type " + x.Takes() + "."
	}
	return row
}

// OpenSettingsFile opens settings.json in the user's text editor.
func (a *App) OpenSettingsFile() error {
	_, err := a.runCmd("/usr/bin/open", "-t", filepath.Join(paths.Home(), "settings.json"))
	return err
}
