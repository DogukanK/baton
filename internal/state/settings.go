package state

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Settings are what the user can change, from settings.json. AllSettings says what each is for.
type Settings struct {
	ThresholdPct, HysteresisPct    float64
	WeeklyPct                      float64 // ThresholdPct for the 7-day limit; 0: the same
	WarnPct                        float64 // 0: never
	Strategy                       string  // StrategyBest or StrategyOrder
	Cooldown, PollEvery, InputIdle time.Duration
	ReadEvery                      time.Duration // how often an account's usage is read
	StayWithin                     time.Duration // 0: never
	Desktop                        string        // DesktopAuto, DesktopAsk or DesktopOff
	DesktopNotice, ChatNotice      time.Duration // 0: none
	Postpone                       time.Duration
	Quiet                          time.Duration // 0: Desktop never leaves an account that isn't full
	Notifications                  string        // NotifyAll or NotifyImportant
	MenuBar                        string        // BarAccount, BarBoth, BarUsage or BarIcon
	Language                       string        // LanguageAuto, LanguageEnglish or LanguageTurkish
	Shortcut                       string        // the keys for Switch to best, like "ctrl+opt+b", or "off"
	AutoContinue                   bool
	CatchUp                        time.Duration // how long ago a limit may have stopped a chat for AutoContinue to take it up
	ChatHandoff                    bool
	KeepCopies                     time.Duration // the copies baton puts aside
	UpdateCheck                    time.Duration // how often baton looks for a new version; 0: only when asked
	AutoUpdate                     bool
}

// Strategies for picking the next account.
const (
	StrategyBest  = "best"  // the account with the most room
	StrategyOrder = "order" // the first account with room, by slot
)

// What baton does with Claude Desktop when Claude Code moves, or when Desktop's own account is full.
const (
	DesktopAuto = "auto" // switch it once a restart is safe
	DesktopAsk  = "ask"  // the same, but the user has to say yes to a restart
	DesktopOff  = "off"  // nothing
)

// Which notifications the user gets.
const (
	NotifyAll       = "all"
	NotifyImportant = "important" // what needs them, or went wrong
)

// What the menu bar shows.
const (
	BarAccount = "account" // the active account's name and its 5-hour usage
	BarBoth    = "both"    // its weekly usage too
	BarUsage   = "usage"   // the icon and the 5-hour usage
	BarIcon    = "icon"
)

// The language of the menu, the Settings window and notifications.
const (
	LanguageAuto    = "auto" // the one macOS is in, if baton has it
	LanguageEnglish = "en"
	LanguageTurkish = "tr"
)

const (
	MaxPostpone = 24 * time.Hour     // the longest a Desktop switch can be postponed at once
	MaxCatchUp  = 7 * 24 * time.Hour // the most CatchUp can be
)

// Config is all that `baton config` shows: the Settings and two that aren't in settings.json.
type Config struct {
	Settings
	AutoSwitch   bool // in state.json, because adding the first account turns it on
	KeepSessions bool // in Claude Code's settings
}

// Setting is one thing the user can change.
type Setting struct {
	Name     string                // in `baton config <name> <value>`
	Group    string                // its tab in the Settings window; "": General
	Label    string                // in the window
	Help     string                // what it does, in a line
	Default  string                // as Set takes it
	Offer    []string              // what the window offers of a number or a time, as Set takes it
	Advanced bool                  // few people need it: the window has it folded away
	Unused   func(c Config) string // why it does nothing with the others as they are, like "Auto-switch is off"; "" or nil: it does
	values
	key string // in settings.json; "" when it isn't there
	at  func(c *Config) any
}

// AllSettings has them all: settings.json, `baton config` and the Settings window are made from it, in this order.
var AllSettings = []Setting{
	{Name: "autoswitch", Label: "Auto-switch", Default: "on", values: onOff{},
		Help: "switch by itself when an account is nearly full",
		at:   func(c *Config) any { return &c.AutoSwitch }},
	{Name: "threshold", Label: "Switch at", Default: "95%", values: percent(20, 100, "", ""), Offer: []string{"80%", "90%", "95%", "98%"},
		Help: "how full an account gets before baton switches",
		key:  "thresholdPct", at: func(c *Config) any { return &c.ThresholdPct }},
	{Name: "weekly", Label: "Weekly limit", Default: "same", values: percent(20, 100, "same", "Same as Switch at"), Offer: []string{"same", "80%", "90%", "95%", "98%", "100%"},
		Help: "the switch point of the 7-day limit, if it should have its own",
		key:  "weeklyPct", at: func(c *Config) any { return &c.WeeklyPct }},
	{Name: "strategy", Unused: manual, Label: "Next account", Default: StrategyBest, values: oneOf{{StrategyBest, "The one with the most room"}, {StrategyOrder, "The next one in order"}},
		Help: "which account comes next",
		key:  "strategy", at: func(c *Config) any { return &c.Strategy }},
	{Name: "menubar", Label: "Menu bar", Default: BarAccount, values: oneOf{{BarAccount, "Account and 5-hour usage"}, {BarBoth, "Account, 5-hour and weekly usage"}, {BarUsage, "5-hour usage"}, {BarIcon, "Only the icon"}},
		Help: "what the menu bar shows",
		key:  "menuBar", at: func(c *Config) any { return &c.MenuBar }},
	{Name: "language", Label: "Language", Default: LanguageAuto, values: oneOf{{LanguageAuto, "Same as macOS"}, {LanguageEnglish, "English"}, {LanguageTurkish, "Türkçe"}},
		Help: "the language of the menu, this window and notifications",
		key:  "language", at: func(c *Config) any { return &c.Language }},
	{Name: "shortcut", Label: "Shortcut for Switch to best", Default: "off", values: keys{}, Offer: []string{"off", "ctrl+opt+b", "ctrl+opt+s", "ctrl+opt+cmd+b"},
		Help: "keys that switch to the account with the most room, in any app",
		key:  "shortcut", at: func(c *Config) any { return &c.Shortcut }},

	{Name: "margin", Advanced: true, Unused: manual, Label: "Room the next account needs", Default: "10", values: points(0, 50, "", ""), Offer: []string{"5", "10", "20", "30"},
		Help: "how many points below the switch point the next account has to be, up to half of it",
		key:  "hysteresisPct", at: func(c *Config) any { return &c.HysteresisPct }},
	{Name: "cooldown", Advanced: true, Unused: manual, Label: "Pause between switches", Default: "5m", values: span(10*time.Second, 24*time.Hour, "off", "None"), Offer: []string{"off", "1m", "5m", "15m", "1h"},
		Help: "how long auto-switch rests after a switch, 5m at most once the account is used up",
		key:  "cooldown", at: func(c *Config) any { return &c.Cooldown }},
	{Name: "stay", Advanced: true, Unused: manual, Label: "Stay if there is room again within", Default: "15m", values: span(time.Minute, 5*time.Hour, "off", "Don't wait"), Offer: []string{"off", "5m", "15m", "30m", "1h"},
		Help: "don't leave a full account that has room again within this time, unless work goes on by itself after a switch",
		key:  "stayWithin", at: func(c *Config) any { return &c.StayWithin }},
	{Name: "poll", Advanced: true, Label: "Look whether to switch every", Default: "1m", values: span(20*time.Second, 3*time.Minute, "", ""), Offer: []string{"30s", "1m", "2m", "3m"}, // Claude Code's hook waits 4 minutes for a switch
		Help: "how often baton looks whether there is something to do",
		key:  "pollEvery", at: func(c *Config) any { return &c.PollEvery }},
	{Name: "refresh", Advanced: true, Label: "Read each account's usage every", Default: "3m", values: span(3*time.Minute, time.Hour, "", ""), Offer: []string{"3m", "5m", "10m", "30m"}, // the server answers about 28 times an hour
		Help: "how often baton asks Claude how full an account is; asked more often than 3m it stops answering",
		key:  "readEvery", at: func(c *Config) any { return &c.ReadEvery }},

	{Name: "desktop", Group: "Claude Desktop", Label: "Claude Desktop", Default: DesktopAuto, values: oneOf{{DesktopAuto, "Switch it when it's safe"}, {DesktopAsk, "Ask me before restarting it"}, {DesktopOff, "Leave it alone"}},
		Help: "what baton does with Claude Desktop",
		key:  "desktop", at: func(c *Config) any { return &c.Desktop }},
	{Name: "notice", Group: "Claude Desktop", Unused: asksFirst, Label: "Tell me before it restarts", Default: "2m", values: span(30*time.Second, 24*time.Hour, "off", "Don't tell me"), Offer: []string{"off", "1m", "2m", "5m", "10m"},
		Help: "how long before a restart baton tells you",
		key:  "desktopNotice", at: func(c *Config) any { return &c.DesktopNotice }},
	{Name: "chatnotice", Group: "Claude Desktop", Advanced: true, Unused: asksFirst, Label: "If a chat waits for your answer", Default: "10m", values: span(30*time.Second, 24*time.Hour, "off", "No extra time"), Offer: []string{"off", "5m", "10m", "30m", "1h"},
		Help: "how long before a restart baton tells you when a chat waits for your answer, which would be lost",
		key:  "chatNotice", at: func(c *Config) any { return &c.ChatNotice }},
	{Name: "postpone", Group: "Claude Desktop", Unused: noDesktop, Label: "Postpone for", Default: "30m", values: span(time.Minute, MaxPostpone, "", ""), Offer: []string{"15m", "30m", "1h", "2h"},
		Help: "how long Postpone holds a restart back",
		key:  "postpone", at: func(c *Config) any { return &c.Postpone }},
	{Name: "quiet", Group: "Claude Desktop", Advanced: true, Unused: notEarly, Label: "Switch early when quiet for", Default: "5m", values: span(time.Minute, 24*time.Hour, "off", "Never early"), Offer: []string{"off", "5m", "15m", "30m"},
		Help: "after this long with nothing going on, Desktop leaves an account that is only nearly full",
		key:  "quietFor", at: func(c *Config) any { return &c.Quiet }},
	{Name: "away", Group: "Claude Desktop", Advanced: true, Unused: asksFirst, Label: "You're away after", Default: "1m", values: span(5*time.Second, time.Hour, "off", "Don't check"), Offer: []string{"off", "30s", "1m", "2m", "5m"},
		Help: "while Desktop is in front, it restarts only this long after your last key or click",
		key:  "inputIdle", at: func(c *Config) any { return &c.InputIdle }},

	{Name: "notifications", Group: "Notifications", Label: "Notifications", Default: NotifyAll, values: oneOf{{NotifyAll, "Tell me about every step"}, {NotifyImportant, "Only what needs me or went wrong"}},
		Help: "what baton tells you",
		key:  "notifications", at: func(c *Config) any { return &c.Notifications }},
	{Name: "warn", Group: "Notifications", Unused: manual, Label: "Warn before the switch point", Default: "10", values: points(1, 50, "off", "Don't warn"), Offer: []string{"off", "5", "10", "20"},
		Help: "how many points before the switch point baton tells you, up to half of it",
		key:  "warnPct", at: func(c *Config) any { return &c.WarnPct }},

	{Name: "sessions", Group: "Chats and sessions", Label: "Keep open sessions going", Default: "off", values: onOff{},
		Help: "Claude Code doesn't stop open sessions after a switch to ask about the account",
		at:   func(c *Config) any { return &c.KeepSessions }},
	{Name: "autocontinue", Group: "Chats and sessions", Label: "Continue after a switch", Default: "off", values: onOff{},
		Help: "work that a limit stopped goes on by itself after a switch",
		key:  "autoContinue", at: func(c *Config) any { return &c.AutoContinue }},
	{Name: "catchup", Group: "Chats and sessions", Advanced: true, Unused: noContinue, Label: "Continue chats stopped within", Default: "1d", values: span(time.Hour, MaxCatchUp, "", ""), Offer: []string{"6h", "12h", "1d", "3d", "7d"},
		Help: "how long ago a limit may have stopped a Code tab chat for it to go on after a switch",
		key:  "catchUp", at: func(c *Config) any { return &c.CatchUp }},
	{Name: "handoff", Group: "Chats and sessions", Label: "Chat handoff (unofficial)", Default: "off", values: onOff{},
		Help: "offer to take along a chat from the Chat tab, through claude.ai's undocumented API",
		key:  "chatHandoff", at: func(c *Config) any { return &c.ChatHandoff }},

	{Name: "keep", Group: "Chats and sessions", Advanced: true, Label: "Keep copies for", Default: "30d", values: span(24*time.Hour, 365*24*time.Hour, "", ""), Offer: []string{"7d", "30d", "90d", "365d"},
		Help: "how long baton keeps what it puts aside: a Desktop login it didn't know, entries of deleted chats, chats you took along",
		key:  "keepCopies", at: func(c *Config) any { return &c.KeepCopies }},

	{Name: "updatecheck", Group: "Updates", Label: "Check every", Default: "1d", values: span(time.Hour, 30*24*time.Hour, "off", "Never"), Offer: []string{"off", "1h", "6h", "1d", "7d"},
		Help: "how often baton looks for a new version by itself",
		key:  "updateCheck", at: func(c *Config) any { return &c.UpdateCheck }},
	{Name: "autoupdate", Group: "Updates", Label: "Install automatically", Default: "off", values: onOff{},
		Help: "install new versions of baton by itself",
		key:  "autoUpdate", at: func(c *Config) any { return &c.AutoUpdate }},
}

// Why a setting does nothing.

func manual(c Config) string {
	if !c.AutoSwitch {
		return "Auto-switch is off"
	}
	return ""
}

func noDesktop(c Config) string {
	if c.Desktop == DesktopOff {
		return "baton leaves Claude Desktop alone"
	}
	return ""
}

func asksFirst(c Config) string { // it asks at once, and a yes counts at once
	if c.Desktop == DesktopAsk {
		return "baton asks before it restarts Claude Desktop"
	}
	return noDesktop(c)
}

func notEarly(c Config) string { return cmp.Or(asksFirst(c), manual(c)) } // when it asks, its account is full

func noContinue(c Config) string {
	if !c.AutoContinue {
		return "Continue after a switch is off"
	}
	return ""
}

// FindSetting is the setting called name.
func FindSetting(name string) (Setting, bool) {
	i := slices.IndexFunc(AllSettings, func(x Setting) bool { return strings.EqualFold(x.Name, name) })
	if i < 0 {
		return Setting{}, false
	}
	return AllSettings[i], true
}

// DefaultConfig has every setting at its default.
func DefaultConfig() (c Config) {
	for _, x := range AllSettings {
		_ = x.Set(&c, x.Default) // a test sets them all
	}
	return c
}

// Set changes the setting to what text says in a person's words: "85%", "90s", "off", or "default". So is its error.
func (x Setting) Set(c *Config, text string) error {
	if text = clean(text); text == "default" {
		text = x.Default
	}
	v, ok := x.read(text)
	if !ok || x.fit(v) != v {
		return errors.New("Pick " + x.Takes() + ".")
	}
	x.set(c, v)
	return nil
}

func clean(text string) string { return strings.ToLower(strings.TrimSpace(text)) }

func (x Setting) set(c *Config, v any) { reflect.ValueOf(x.at(c)).Elem().Set(reflect.ValueOf(v)) }

func (x Setting) get(c Config) any { return reflect.ValueOf(x.at(&c)).Elem().Interface() }

// Text is the setting's value in c, as Set takes it.
func (x Setting) Text(c Config) string { return x.text(x.get(c)) }

// Value is Text for a script: a number, or on and off, as such.
func (x Setting) Value(c Config) any {
	v, text := x.get(c), x.Text(c)
	if _, err := strconv.ParseFloat(strings.TrimSuffix(text, "%"), 64); err == nil {
		return v
	}
	if on, ok := v.(bool); ok {
		return on
	}
	return text
}

// Choice is a value the window offers: Value as Set takes it, Label as people read it.
type Choice struct{ Value, Label string }

// Choices are the values the window offers; none for on or off.
func (x Setting) Choices() (cs []Choice) {
	if w, ok := x.values.(oneOf); ok {
		return w
	}
	for _, v := range x.Offer {
		c := DefaultConfig()
		_ = x.Set(&c, v)
		cs = append(cs, Choice{v, x.Shown(c)})
	}
	return cs
}

// Means is Takes with what each word stands for.
func (x Setting) Means() string {
	w, ok := x.values.(oneOf)
	if !ok {
		return x.Takes()
	}
	return w.list(func(c Choice) string { return c.Value + " (" + strings.ToLower(c.Label[:1]) + c.Label[1:] + ")" })
}

// Shown is the setting's value in c as the window shows it.
func (x Setting) Shown(c Config) string { return x.label(x.get(c)) }

// Open reports whether the setting takes any number or time within limits, not only its Choices.
func (x Setting) Open() bool { return len(x.Offer) > 0 }

// Settings reads settings.json. What isn't in it is at its default. With an error every setting is.
func (s *Store) Settings() (Settings, error) {
	set, _, err := s.settings()
	return set, err
}

// UnknownSettings are the names in settings.json that nothing reads. They are no error: another version of baton may have
// put them there.
func (s *Store) UnknownSettings() []string {
	_, unknown, _ := s.settings()
	return unknown
}

// settings is Settings and UnknownSettings. Someone who edits the file can use a setting's name in `baton config` too, and
// capitals don't matter.
func (s *Store) settings() (set Settings, unknown []string, err error) {
	c, as := DefaultConfig(), map[string]string{}
	var file map[string]json.RawMessage
	if err := s.load("settings.json", &file); err != nil {
		return c.Settings, nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(file)) {
		x, ok := named(name)
		if !ok {
			if name != formerKey {
				unknown = append(unknown, name)
			}
			continue
		}
		err := x.load(&c, file[name])
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
		}
		if as[x.Name] != "" {
			err = fmt.Errorf("%s and %s are the same setting", as[x.Name], name)
		}
		if err != nil {
			return DefaultConfig().Settings, nil, fmt.Errorf("settings.json: %w", err)
		}
		as[x.Name] = name
	}
	return c.Settings, unknown, nil
}

// formerKey is a setting that baton 0.3.0 had in settings.json. Now it is in Claude Code's settings alone.
const formerKey = "keepSessions"

// named is the setting that name in settings.json stands for.
func named(name string) (Setting, bool) {
	i := slices.IndexFunc(AllSettings, func(x Setting) bool {
		return x.key != "" && (strings.EqualFold(name, x.key) || strings.EqualFold(name, x.Name))
	})
	if i < 0 {
		return Setting{}, false
	}
	return AllSettings[i], true
}

// load sets x to what settings.json has for it: what Set takes, or what SaveSettings writes. A number or a time out of
// range counts as the nearest one in it.
func (x Setting) load(c *Config, b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	ok := true
	if text, isText := v.(string); isText {
		v, ok = x.read(clean(text))
	}
	if !ok || reflect.TypeOf(v) != reflect.TypeOf(x.at(c)).Elem() || x.fit(v) == nil {
		return fmt.Errorf("%s is not %s", b, x.Takes())
	}
	x.set(c, x.fit(v))
	return nil
}

// SaveSettings writes settings.json. What is in it under names that nothing reads stays.
func (s *Store) SaveSettings(v Settings) error {
	var was map[string]json.RawMessage
	_ = s.load("settings.json", &was) // unreadable: it is replaced
	file := map[string]any{}
	for name, value := range was {
		if _, ok := named(name); !ok && name != formerKey {
			file[name] = value
		}
	}
	for _, x := range AllSettings {
		if x.key == "" {
			continue
		}
		file[x.key] = x.get(Config{Settings: v})
		if d, ok := file[x.key].(time.Duration); ok {
			file[x.key] = d.String()
		}
	}
	return s.save("settings.json", file)
}

// values are what a setting can be: as text, which `baton config` shows and takes, and as label, for the window.
type values interface {
	read(text string) (v any, ok bool) // v may be out of range
	fit(v any) any                     // the one nearest to v; nil when none is
	text(v any) string
	label(v any) string
	Takes() string // all of them, to go on after "Pick"
}

type onOff struct{}

func (onOff) read(text string) (any, bool) { return text == "on", text == "on" || text == "off" }
func (onOff) label(v any) string           { return onOff{}.text(v) }
func (onOff) Takes() string                { return "on or off" }
func (onOff) fit(v any) any                { return v }
func (onOff) text(v any) string {
	if v == true {
		return "on"
	}
	return "off"
}

type oneOf []Choice

func (o oneOf) find(v any) int {
	return slices.IndexFunc(o, func(c Choice) bool { return c.Value == v })
}
func (o oneOf) text(v any) string            { return v.(string) }
func (o oneOf) label(v any) string           { return o[max(0, o.find(v))].Label }
func (o oneOf) read(text string) (any, bool) { return text, true }
func (o oneOf) fit(v any) any {
	if o.find(v) < 0 {
		return nil
	}
	return v
}
func (o oneOf) Takes() string { return o.list(func(c Choice) string { return c.Value }) }
func (o oneOf) list(show func(Choice) string) string {
	var all []string
	for _, c := range o {
		all = append(all, show(c))
	}
	last := len(all) - 1
	return strings.Join(all[:last], ", ") + " or " + all[last]
}

// keys is a keyboard shortcut: one letter or digit with at least two of modifiers.
type keys struct{}

// modifiers in the order macOS shows them, with the other names people have for them.
var modifiers = []struct{ name, sign, other string }{{"ctrl", "⌃", "control"}, {"opt", "⌥", "option alt"}, {"shift", "⇧", ""}, {"cmd", "⌘", "command"}}

func (keys) Takes() string {
	return "a letter or a digit with at least two of ctrl, opt, shift and cmd, like ctrl+opt+b, or off"
}
func (keys) fit(v any) any     { return v }
func (keys) text(v any) string { return v.(string) }
func (keys) label(v any) string {
	text := keys{}.text(v)
	if text == "off" {
		return "Off"
	}
	for _, m := range modifiers {
		text = strings.Replace(text, m.name+"+", m.sign, 1)
	}
	return strings.ToUpper(text)
}

func (keys) read(text string) (any, bool) {
	if text == "off" {
		return text, true
	}
	for _, m := range modifiers {
		text = strings.ReplaceAll(text, m.sign, m.name+"+")
	}
	var key string
	held := map[string]bool{}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == '+' || r == '-' || r == ' ' }) {
		i := slices.IndexFunc(modifiers, func(m struct{ name, sign, other string }) bool {
			return part == m.name || slices.Contains(strings.Fields(m.other), part)
		})
		switch {
		case i >= 0:
			held[modifiers[i].name] = true
		case key != "" || len(part) != 1 || !strings.Contains("abcdefghijklmnopqrstuvwxyz0123456789", part):
			return "", false
		default:
			key = part
		}
	}
	if key == "" || len(held) < 2 { // with only one it would take a key that other apps need
		return "", false
	}
	out := ""
	for _, m := range modifiers {
		if held[m.name] {
			out += m.name + "+"
		}
	}
	return out + key, true
}

// amount is a number or a time from min to max, or zero if that has a name.
type amount[T float64 | time.Duration] struct {
	min, max    T
	zero        Choice
	takes       string // without zero
	number      func(string) (T, bool)
	write, show func(T) string
}

func (a amount[T]) read(text string) (any, bool) {
	if a.zero.Value != "" && text == a.zero.Value {
		return T(0), true
	}
	return a.number(text)
}

func (a amount[T]) text(v any) string {
	if v == any(T(0)) && a.zero.Value != "" {
		return a.zero.Value
	}
	return a.write(v.(T))
}

func (a amount[T]) label(v any) string {
	if v == any(T(0)) && a.zero.Value != "" {
		return a.zero.Label
	}
	return a.show(v.(T))
}

func (a amount[T]) fit(v any) any {
	if v == any(T(0)) && a.zero.Value != "" {
		return v
	}
	return min(max(v.(T), a.min), a.max)
}

func (a amount[T]) Takes() string {
	if a.zero.Value == "" {
		return a.takes
	}
	return a.takes + ", or " + a.zero.Value
}

func readNumber(s string) (float64, bool) {
	n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, "%")), 64)
	return n, err == nil && !math.IsNaN(n)
}

func number(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

// percent and points are numbers. zero, if it isn't "", is the word for 0, which the window shows as zeroLabel.
func percent(min, max float64, zero, zeroLabel string) values {
	show := func(n float64) string { return number(n) + "%" }
	return numbers(min, max, Choice{zero, zeroLabel}, show, show)
}

func points(min, max float64, zero, zeroLabel string) values {
	return numbers(min, max, Choice{zero, zeroLabel}, number, func(n float64) string { return count(number(n), "point") })
}

func numbers(min, max float64, zero Choice, write, show func(float64) string) values {
	return amount[float64]{min: min, max: max, zero: zero, takes: "a number from " + number(min) + " to " + number(max), number: readNumber, write: write, show: show}
}

// span is a time. off, if it isn't "", is the word for none at all, which the window shows as offLabel.
func span(min, max time.Duration, off, offLabel string) values {
	short := func(d time.Duration) string {
		return writeSpan(d, "", func(n string, u unit) string { return n + u.name[:1] })
	}
	like := min
	for _, d := range []time.Duration{5 * time.Minute, time.Minute, 12 * time.Hour, 30 * 24 * time.Hour} {
		if min <= d && d <= max {
			like = d
			break
		}
	}
	return amount[time.Duration]{min: min, max: max, zero: Choice{off, offLabel}, takes: "a time from " + short(min) + " to " + short(max) + ", like " + short(like), number: readSpan, write: short,
		show: Words}
}

// Words is d as people read it: "1 hour 30 minutes".
func Words(d time.Duration) string {
	return writeSpan(d, " ", func(n string, u unit) string { return count(n, u.name) })
}

func count(n, one string) string {
	if n == "1" {
		return n + " " + one
	}
	return n + " " + one + "s"
}

type unit struct {
	name  string // its first letter is short for it
	short string // this too
	d     time.Duration
}

var units = []unit{{"day", "day", 24 * time.Hour}, {"hour", "hr", time.Hour}, {"minute", "min", time.Minute}, {"second", "sec", time.Second}}

var spanPart = regexp.MustCompile(`^(\d+(?:\.\d+)?) *([a-z]+) *`)

// readSpan reads a time as people write it: "90s", "1h30m", "5 minutes", "2 hrs", "1 day". It is in whole seconds, as
// writeSpan shows it.
func readSpan(s string) (d time.Duration, ok bool) {
	if s == "0" {
		return 0, true
	}
	secs := 0.0
	for s != "" {
		m := spanPart.FindStringSubmatch(s)
		if m == nil {
			return 0, false
		}
		i := slices.IndexFunc(units, func(u unit) bool {
			return strings.HasPrefix(u.name+"s", m[2]) || strings.TrimSuffix(m[2], "s") == u.short
		})
		n, err := strconv.ParseFloat(m[1], 64)
		if i < 0 || err != nil {
			return 0, false
		}
		secs += n * units[i].d.Seconds()
		s, ok = s[len(m[0]):], true
	}
	if secs > 0 { // so little isn't none, and 30 years are more than any setting takes
		secs = min(max(math.Round(secs), 1), 1e9)
	}
	return time.Duration(secs) * time.Second, ok
}

func writeSpan(d time.Duration, sep string, part func(n string, u unit) string) string {
	var parts []string
	for _, u := range units {
		if n := d / u.d; n > 0 {
			parts, d = append(parts, part(strconv.Itoa(int(n)), u)), d%u.d
		}
	}
	if len(parts) == 0 {
		return "0s"
	}
	return strings.Join(parts, sep)
}
