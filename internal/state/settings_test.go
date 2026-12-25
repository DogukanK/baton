package state

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSettingsDefaults(t *testing.T) {
	got, err := open(t).Settings()
	want := Settings{ThresholdPct: 95, HysteresisPct: 10, WarnPct: 10, Strategy: "best", Cooldown: 5 * time.Minute, StayWithin: 15 * time.Minute,
		PollEvery: time.Minute, ReadEvery: 3 * time.Minute, InputIdle: time.Minute, Desktop: "auto", DesktopNotice: 2 * time.Minute, ChatNotice: 10 * time.Minute,
		Postpone: 30 * time.Minute, Quiet: 5 * time.Minute, Notifications: "all", MenuBar: "account", Language: "auto", Shortcut: "off",
		CatchUp: 24 * time.Hour, KeepCopies: 30 * 24 * time.Hour, UpdateCheck: 24 * time.Hour}
	if err != nil || got != want {
		t.Fatalf("got %+v, err %v, want %+v", got, err, want)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	s := open(t)
	in := Settings{ThresholdPct: 87.5, HysteresisPct: 5, WeeklyPct: 90, WarnPct: 3, Strategy: "order", Cooldown: 150 * time.Second, StayWithin: time.Hour,
		PollEvery: 30 * time.Second, ReadEvery: 10 * time.Minute, InputIdle: 15 * time.Second, Desktop: "ask", DesktopNotice: time.Minute, ChatNotice: time.Hour,
		Postpone: 2 * time.Hour, Quiet: 20 * time.Minute, Notifications: "important", MenuBar: "icon", Language: "tr", Shortcut: "ctrl+opt+b",
		CatchUp: 12 * time.Hour, KeepCopies: 90 * 24 * time.Hour, UpdateCheck: 6 * time.Hour, ChatHandoff: true, AutoUpdate: true}
	if err := s.SaveSettings(in); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Settings(); err != nil || got != in {
		t.Fatalf("got %+v, err %v", got, err)
	}
}

func settingsFrom(t *testing.T, json string) (Settings, error) {
	t.Helper()
	s := open(t)
	if err := os.WriteFile(filepath.Join(s.dir, "settings.json"), []byte(json), 0o600); err != nil {
		t.Fatal(err)
	}
	return s.Settings()
}

// The file baton 0.2 wrote, with a value of the user's own in it.
func TestSettingsFromAnOldFile(t *testing.T) {
	got, err := settingsFrom(t, `{"thresholdPct": 80, "hysteresisPct": 10, "cooldown": "5m0s", "pollEvery": "1m0s", "inputIdle": "2m0s",
		"strategy": "order", "chatHandoff": true, "autoContinue": true, "autoUpdate": false, "keepSessions": true}`)
	want := DefaultConfig().Settings
	want.ThresholdPct, want.InputIdle, want.Strategy = 80, 2*time.Minute, "order"
	want.ChatHandoff, want.AutoContinue = true, true
	if err != nil || got != want {
		t.Fatalf("got %+v, err %v, want %+v", got, err, want)
	}
}

// Someone edits the file by hand. What `baton config` takes can stand there too.
func TestSettingsByHand(t *testing.T) {
	got, err := settingsFrom(t, `{"thresholdPct": "85%", "weeklyPct": "same", "warnPct": "off", "cooldown": "off", "stayWithin": "1 hour", "autoUpdate": "on", "autoContinue": true, "desktop": " Ask "}`)
	want := DefaultConfig().Settings
	want.ThresholdPct, want.WarnPct, want.Cooldown, want.StayWithin, want.AutoUpdate, want.AutoContinue, want.Desktop = 85, 0, 0, time.Hour, true, true, "ask"
	if err != nil || got != want {
		t.Fatalf("got %+v, err %v, want %+v", got, err, want)
	}
}

// Capitals never mattered in it, and someone who knows a setting from `baton config` uses the name it has there.
func TestSettingNamesByHand(t *testing.T) {
	got, err := settingsFrom(t, `{"ThresholdPct": 80, "strategY": "order", "quiet": "off", "Notice": "5m"}`)
	want := DefaultConfig().Settings
	want.ThresholdPct, want.Strategy, want.Quiet, want.DesktopNotice = 80, StrategyOrder, 0, 5*time.Minute
	if err != nil || got != want {
		t.Fatalf("got %+v, err %v, want %+v", got, err, want)
	}
	for json, want := range map[string]string{ // which of them is meant, nobody knows
		`{"quietFor": "5m", "quiet": "off"}`:        "quiet and quietFor are the same setting",
		`{"desktop": "auto", "Desktop": "off"}`:     "Desktop and desktop are the same setting",
		`{"quiet": "off", "quietFor": "off"}`:       "quiet and quietFor are the same setting",
		`{"quietFor": "of", "quiet": "off"}`:        "quiet and quietFor are the same setting",
		`{"desktop": "of", "x": 1, "quiet": "off"}`: `desktop: "of" is not auto, ask or off`,
		`{"menubar": "big"}`:                        `menubar: "big" is not account, both, usage or icon`, // named as in the file
	} {
		if got, err := settingsFrom(t, json); err == nil || err.Error() != "settings.json: "+want || got != DefaultConfig().Settings {
			t.Errorf("%s: %+v, err %v, want %s", json, got, err, want)
		}
	}
}

// A name nothing reads is no mistake that stops baton, since a newer version may have written it. But the user has to know.
func TestUnknownSettings(t *testing.T) {
	s := open(t)
	for json, want := range map[string][]string{
		`{"dekstop": "off", "autoswitch": "off", "desktop": "ask", "x": {"y": 1}}`: {"autoswitch", "dekstop", "x"}, // auto-switch isn't in this file
		`{"thresholdPct": 80, "quiet": "off", "keepSessions": true}`:               nil,                            // the last one is from baton 0.3.0
		`{"dekstop": "off", "desktop": "of"}`:                                      nil,                            // first the mistake
	} {
		os.WriteFile(filepath.Join(s.dir, "settings.json"), []byte(json), 0o600)
		if got := s.UnknownSettings(); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", json, got, want)
		}
	}
	os.Remove(filepath.Join(s.dir, "settings.json"))
	if got := s.UnknownSettings(); got != nil {
		t.Errorf("without a file: %q", got)
	}
	if err := s.SaveSettings(DefaultConfig().Settings); err != nil || s.UnknownSettings() != nil {
		t.Errorf("what baton writes: %q, err %v", s.UnknownSettings(), err)
	}
	if got, err := settingsFrom(t, `{"dekstop": "off", "desktop": "ask"}`); err != nil || got.Desktop != DesktopAsk {
		t.Errorf("the rest doesn't count: %+v, err %v", got, err)
	}
}

// Saving changes baton's own settings. The other names in the file stay: another version may read them, and a slip of the
// user's must not be gone, and the word about it, before they have put it right.
func TestSavingKeepsWhatNothingReads(t *testing.T) {
	s := open(t)
	p := filepath.Join(s.dir, "settings.json")
	const theirs = `"dekstop": "off", "later": {"y": [1.50, null, 12345678901234567890]}`
	for json, want := range map[string]string{
		`{` + theirs + `, "threshold": 80, "keepSessions": true}`: theirs, // the last one was baton 0.3.0's own
		`{` + theirs + `, "desktop": "of"}`:                       theirs,
		`{` + theirs:                                              ``, // nobody can say what is in there
		`null`:                                                    ``,
	} {
		os.WriteFile(p, []byte(json), 0o600)
		set := DefaultConfig().Settings
		set.WarnPct = 7
		if err := s.SaveSettings(set); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Settings(); err != nil || got != set {
			t.Errorf("%s: %+v, err %v", json, got, err)
		}
		b, _ := os.ReadFile(p)
		text := strings.Join(strings.Fields(string(b)), "")
		if strings.Contains(text, "keepSessions") || strings.Contains(text, `"threshold"`) {
			t.Errorf("%s: an old name stays: %s", json, b)
		}
		for _, part := range []string{`"dekstop":"off"`, `"later":{"y":[1.50,null,12345678901234567890]}`} {
			if strings.Contains(text, part) != (want != "") {
				t.Errorf("%s: saved as %s", json, b)
			}
		}
	}
}

// A number or a time out of range counts as the nearest one in it.
func TestSettingsOutOfRange(t *testing.T) {
	got, err := settingsFrom(t, `{"thresholdPct": 0, "hysteresisPct": -5, "pollEvery": "1s", "readEvery": "1m0s", "cooldown": "0s", "inputIdle": "90 days"}`)
	if err != nil || got.ThresholdPct != 20 || got.HysteresisPct != 0 || got.PollEvery != 20*time.Second || got.ReadEvery != 3*time.Minute || got.Cooldown != 0 ||
		got.InputIdle != time.Hour {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if got, err := settingsFrom(t, `{"thresholdPct": 500}`); err != nil || got.ThresholdPct != 100 {
		t.Fatalf("got %+v, err %v", got, err)
	}
	if got, err := settingsFrom(t, `{"cooldown": "99999999999999 days", "keepCopies": "9999999999h 9999999999h", "notice": "0.2s"}`); err != nil ||
		got.Cooldown != 24*time.Hour || got.KeepCopies != 365*24*time.Hour || got.DesktopNotice != 30*time.Second {
		t.Fatalf("got %+v, err %v", got, err)
	}
}

// Anything else is a mistake, and the user has to find it. With "of" for off baton must not do as it likes.
func TestBrokenSettingSaysWhich(t *testing.T) {
	for json, want := range map[string]string{
		`{"cooldown": "soon"}`:    `cooldown: "soon" is not a time from 10s to 1d, like 5m, or off`,
		`{"cooldown": 5}`:         `cooldown: 5 is not a time from 10s to 1d, like 5m, or off`,
		`{"cooldown": null}`:      `cooldown: null is not a time from 10s to 1d, like 5m, or off`,
		`{"desktop": "of"}`:       `desktop: "of" is not auto, ask or off`,
		`{"desktop": false}`:      `desktop: false is not auto, ask or off`,
		`{"strategy": 1}`:         `strategy: 1 is not best or order`,
		`{"autoUpdate": "yes"}`:   `autoUpdate: "yes" is not on or off`,
		`{"autoUpdate": 1}`:       `autoUpdate: 1 is not on or off`,
		`{"thresholdPct": true}`:  `thresholdPct: true is not a number from 20 to 100`,
		`{"thresholdPct": "NaN"}`: `thresholdPct: "NaN" is not a number from 20 to 100`,
		`{"thresholdPct": ""}`:    `thresholdPct: "" is not a number from 20 to 100`,
		`{"thresholdPct": 80, "desktop": "off", "cooldown": "soon", "autoUpdate": true}`: `cooldown: "soon" is not a time from 10s to 1d, like 5m, or off`,
		"{\n \"desktop\": \"off\",\n}": `line 3: invalid character '}' looking for beginning of object key string`,
		"":                             `line 1: unexpected end of JSON input`,
	} {
		if got, err := settingsFrom(t, json); err == nil || err.Error() != "settings.json: "+want || got != DefaultConfig().Settings {
			t.Errorf("%s: %+v, err %v, want %s", json, got, err, want)
		}
	}
}

// `baton config`, the menu and settings.json are made from AllSettings: a field without a row would be in none of them.
func TestEverySettingIsListed(t *testing.T) {
	var c Config
	rows, names, keys := map[any]string{}, map[string]bool{}, map[string]bool{}
	for _, x := range AllSettings {
		if p := x.at(&c); rows[p] != "" {
			t.Errorf("%s and %s are the same setting", rows[p], x.Name)
		} else {
			rows[p] = x.Name
		}
		if names[x.Name] || !regexp.MustCompile(`^[a-z]+$`).MatchString(x.Name) || x.Name == "reset" {
			t.Errorf("%q can't be the name of a setting", x.Name)
		}
		if x.key != "" && keys[x.key] {
			t.Errorf("%s: key %q is taken", x.Name, x.key)
		}
		names[x.Name], keys[x.key] = true, true
		for _, y := range AllSettings { // both can stand in settings.json
			if y.Name != x.Name && strings.EqualFold(y.Name, x.key) {
				t.Errorf("%s is the key of %s", y.Name, x.Name)
			}
		}
		if x.Label == "" || x.Help == "" {
			t.Errorf("%s has no label or no help", x.Name)
		}
		for _, v := range append([]string{x.Default}, x.Offer...) { // the menu ticks the value that is set by its text
			c := DefaultConfig()
			if err := x.Set(&c, v); err != nil || x.Text(c) != v {
				t.Errorf("%s: %q reads back as %q, err %v", x.Name, v, x.Text(c), err)
			}
		}
	}
	var fields func(v reflect.Value)
	fields = func(v reflect.Value) {
		for i := range v.NumField() {
			if f := v.Field(i); f.Kind() == reflect.Struct {
				fields(f)
			} else if rows[f.Addr().Interface()] == "" {
				t.Errorf("%s has no row in AllSettings", v.Type().Field(i).Name)
			}
		}
	}
	fields(reflect.ValueOf(&c).Elem())
}

// The README has every setting with its default, and the Settings window's name for it.
func TestReadmeListsEverySetting(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range AllSettings {
		row := regexp.MustCompile("(?m)^\\| (.*) \\| `" + x.Name + "` \\| " + regexp.QuoteMeta(x.Default) + "[ ;]").FindSubmatch(b)
		if row == nil {
			t.Errorf("no row for %s with its default %s", x.Name, x.Default)
			continue
		}
		names := []string{x.Label}
		if w, ok := x.values.(oneOf); ok && x.Group != "" { // the tab is called like it: the README has what there is to pick from
			names = nil
			for _, c := range w {
				names = append(names, c.Label)
			}
		}
		for _, n := range names {
			if !strings.Contains(string(row[1]), "**"+n+"**") {
				t.Errorf("the row for %s doesn't call it %q as the window does: %s", x.Name, n, row[1])
			}
		}
	}
}

func TestSettingValues(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{ // want "": refused
		{"threshold", "85", "85%"}, {"threshold", " 85 % ", "85%"}, {"threshold", "87.5", "87.5%"}, {"threshold", "20", "20%"}, {"threshold", "100%", "100%"},
		{"threshold", "default", "95%"}, {"threshold", "19.9", ""}, {"threshold", "101", ""}, {"threshold", "NaN", ""}, {"threshold", "", ""}, {"threshold", "off", ""},
		{"margin", "0", "0"}, {"margin", "15", "15"}, {"margin", "51", ""}, {"margin", "-1", ""},
		{"cooldown", "90s", "1m30s"}, {"cooldown", "2 hours", "2h"}, {"cooldown", "1 h 30 min", "1h30m"}, {"cooldown", "1.5h", "1h30m"},
		{"cooldown", "5 mins", "5m"}, {"cooldown", "1 hr 2 min 3 secs", "1h2m3s"}, {"cooldown", "2hrs", "2h"}, {"cooldown", "5 ms", ""}, {"cooldown", "5 hs", ""},
		{"cooldown", "5m0s", "5m"}, {"cooldown", "1 Day", "1d"}, {"cooldown", "off", "off"}, {"cooldown", "0", "off"}, {"cooldown", "0s", "off"},
		{"cooldown", "5", ""}, {"cooldown", "25h", ""}, {"cooldown", "-5m", ""}, {"cooldown", "5 apples", ""}, {"cooldown", "", ""}, {"cooldown", "5m x", ""},
		{"cooldown", "10.5s", "11s"}, {"cooldown", "2.3h", "2h18m"}, {"cooldown", "0.4s", ""}, {"cooldown", "99999999999999d", ""}, // whole seconds
		{"poll", "10s", ""}, {"poll", "off", ""}, {"poll", "0", ""}, {"poll", "3m", "3m"}, {"poll", "4m", ""},
		{"refresh", "2m", ""}, {"refresh", "15m", "15m"},
		{"strategy", "order", "order"}, {"strategy", "ORDER", "order"}, {"strategy", "random", ""},
		{"autoupdate", "on", "on"}, {"autoupdate", "off", "off"}, {"autoupdate", "default", "off"}, {"autoupdate", "maybe", ""},
		{"autoswitch", "off", "off"}, {"autoswitch", "default", "on"},
		{"shortcut", "ctrl+opt+b", "ctrl+opt+b"}, {"shortcut", "Command + Alt + 7", "opt+cmd+7"}, {"shortcut", "shift-control-B", "ctrl+shift+b"}, {"shortcut", "⌃⌥B", "ctrl+opt+b"},
		{"shortcut", "off", "off"}, {"shortcut", "ctrl+b", ""}, {"shortcut", "b", ""}, {"shortcut", "ctrl+ctrl+b", ""}, {"shortcut", "ctrl+opt", ""}, {"shortcut", "ctrl+opt+b+c", ""},
		{"shortcut", "ctrl+opt+ş", ""}, {"shortcut", "ctrl+opt+f1", ""}, {"shortcut", "", ""},
	} {
		x, ok := FindSetting(c.name)
		if !ok {
			t.Fatalf("no setting %s", c.name)
		}
		cfg := DefaultConfig()
		before := cfg
		switch err := x.Set(&cfg, c.in); {
		case c.want == "" && (err == nil || cfg != before):
			t.Errorf("%s %q was taken: %q", c.name, c.in, x.Text(cfg))
		case c.want != "" && (err != nil || x.Text(cfg) != c.want):
			t.Errorf("%s %q gives %q, err %v, want %q", c.name, c.in, x.Text(cfg), err, c.want)
		}
		if d, ok := x.get(cfg).(time.Duration); ok && d%time.Second != 0 {
			t.Errorf("%s %q is %v, but shown as %s", c.name, c.in, d, x.Text(cfg))
		}
	}
	if x, ok := FindSetting("Threshold"); !ok || x.Name != "threshold" {
		t.Error("a name in capitals isn't found")
	}
	if _, ok := FindSetting("nosuch"); ok {
		t.Error("found a setting that isn't there")
	}
}

// What a refusal says is all the user has to go by, in the menu as well.
func TestSettingRefusals(t *testing.T) {
	for name, want := range map[string]string{
		"threshold":  "Pick a number from 20 to 100.",
		"cooldown":   "Pick a time from 10s to 1d, like 5m, or off.",
		"poll":       "Pick a time from 20s to 3m, like 1m.",
		"keep":       "Pick a time from 1d to 365d, like 30d.",
		"strategy":   "Pick best or order.",
		"autoupdate": "Pick on or off.",
		"shortcut":   "Pick a letter or a digit with at least two of ctrl, opt, shift and cmd, like ctrl+opt+b, or off.",
	} {
		x, _ := FindSetting(name)
		c := DefaultConfig()
		if err := x.Set(&c, "?"); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", name, err, want)
		}
	}
}

// A setting that does nothing with the others as they are says why. All of them work with the defaults and auto-continue on.
func TestSettingsUnused(t *testing.T) {
	for _, c := range []struct{ set, to, unused string }{
		{"autocontinue", "on", ""},
		{"autocontinue", "off", "catchup"},
		{"autoswitch", "off", "strategy margin cooldown stay quiet warn"},
		{"desktop", "off", "notice postpone chatnotice quiet away"},
		{"desktop", "ask", "notice chatnotice quiet away"},
	} {
		cfg := DefaultConfig()
		cfg.AutoContinue = true
		x, _ := FindSetting(c.set)
		if err := x.Set(&cfg, c.to); err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{}
		for _, name := range strings.Fields(c.unused) {
			want[name] = true
		}
		for _, x := range AllSettings {
			if got := x.Unused != nil && x.Unused(cfg) != ""; got != want[x.Name] {
				t.Errorf("%s %s: %s unused %v", c.set, c.to, x.Name, got)
			}
		}
	}
}

func TestShortcutLabel(t *testing.T) {
	x, _ := FindSetting("shortcut")
	for in, want := range map[string]string{"off": "Off", "ctrl+opt+b": "⌃⌥B", "cmd+shift+opt+ctrl+0": "⌃⌥⇧⌘0"} {
		c := DefaultConfig()
		if err := x.Set(&c, in); err != nil || x.Shown(c) != want {
			t.Errorf("%s: %s, err %v, want %s", in, x.Shown(c), err, want)
		}
	}
}
