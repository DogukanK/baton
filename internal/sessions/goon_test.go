package sessions

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// transcript writes the chat with Claude Code's id in the project folder dir, last changed at.
func transcript(t *testing.T, claude, dir, id string, at time.Time, lines ...string) {
	t.Helper()
	p := filepath.Join(claude, "projects", dir, id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestStoppedChats(t *testing.T) {
	desk, claude := t.TempDir(), t.TempDir()
	at := time.Date(2026, 12, 24, 17, 48, 14, 571e6, time.UTC) // when fiveHour was written
	fable := strings.NewReplacer("five_hour", "seven_day_overage_included", "5-hour", "Fable").Replace(fiveHour)
	add := func(n int, record string, lines ...string) {
		id := "cli-" + strconv.Itoa(n)
		put(t, desk, kb, "local_"+strconv.Itoa(n)+".json", 0, strings.Replace(record, "{", `{"cliSessionId":"`+id+`",`, 1))
		transcript(t, claude, "-Users-me-app", id, at, lines...)
	}
	add(1, `{"isArchived":false}`, userLine, fiveHour, afterward)
	add(2, `{"isArchived":false}`, userLine, fable)
	add(3, `{"isArchived":true}`, userLine, fiveHour)
	add(4, `{"isArchived":false}`, userLine, fiveHour, reply)
	add(6, `{"isArchived":false,"scheduledTaskId":"daily"}`, userLine, fiveHour)           // nobody waits for it: Desktop never goes on with those
	add(7, `{"isArchived":false}`, userLine, strings.Replace(fiveHour, "-24T", "-22T", 1)) // two days ago; the file was only touched
	add(8, `{"isArchived":false}`, userLine, fiveHour)
	transcript(t, claude, "-Users-me-app-worktree", "cli-8", at.Add(time.Hour), userLine, reply) // it moved to another folder and went on
	put(t, desk, kb, "local_9.json", 0, `{"cliSessionId":"cli-gone"}`)
	put(t, desk, kb, "local_10.json", 0, `{"cliSessionId":"../../secret"}`)
	put(t, desk, kb, "local_11.json", 0, `{}`)
	put(t, desk, kb, "local_12.json", 0, `not json`)
	put(t, desk, ka, "local_13.json", 0, `{"cliSessionId":"cli-1"}`) // not on this account

	got, err := Stopped(desk, claude, kb, at.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "local_1" || got[0].Limit.Kind != "five_hour" || got[1].ID != "local_2" || got[1].Limit.Model != "Fable" {
		t.Fatalf("%+v", got)
	}

	if got, err := Stopped(desk, filepath.Join(claude, "none"), kb, at); len(got) != 0 || err != nil {
		t.Fatalf("no Claude Code folder: %+v %v", got, err)
	}
	if got, err := Stopped(t.TempDir(), claude, kb, at); len(got) != 0 || err != nil {
		t.Fatalf("no chats: %+v %v", got, err)
	}
}

// Desktop's two lists of chats that go on by themselves after their reset. The clock is 14:00:00 (1798135200).
var goNow = time.Unix(1798135200, 0)

const (
	in2h  = "1798142400"
	ago2h = "1798128000"
	hours = "1798113000" // over 6 hours ago
)

func lists(t *testing.T, main, prefs string) string {
	t.Helper()
	desk := t.TempDir()
	for name, body := range map[string]string{"ccd-limit-auto-resume.json": main, "claude_desktop_config.json": prefs} {
		if body == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(desk, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"x", "y", "z", "w"} {
		put(t, desk, ka, "local_"+id+".json", 1, `{"cliSessionId":"cli-`+id+`"}`)
		put(t, desk, kb, "local_"+id+".json", 1, `{"cliSessionId":"cli-`+id+`"}`)
	}
	return desk
}

func file(t *testing.T, desk, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(desk, name))
	if err != nil {
		return ""
	}
	return string(b)
}

const (
	mainList  = "ccd-limit-auto-resume.json"
	prefsList = "claude_desktop_config.json"
)

func TestGoOnMovesTheListToTheNewAccount(t *testing.T) {
	desk := lists(t, `{
	"choices": {
		"a": true
	},
	"migrated": [
		"a"
	],
	"windows": {
		"c/q": {
			"local_x": {
				"resetsAt": 1798113000,
				"attempt": 0,
				"optedIn": true,
				"armed": true
			}
		},
		"a/o": {
			"local_x": {
				"resetsAt": 1798142400,
				"attempt": 1,
				"optedIn": true,
				"armed": true
			},
			"local_y": {
				"resetsAt": 1798142400,
				"attempt": 0,
				"optedIn": false,
				"armed": false
			}
		}
	},
	"later": 1
}`, `{
  "zeta": "a < b",
  "preferences": {
    "sidebarMode": "code",
    "epitaxyPrefs": {
      "autoResumeRateLimit.a": {
        "local_x": {
          "resetsAt": 1798142400,
          "attempt": 0,
          "optedIn": true
        }
      },
      "starred": [],
      "autoResumeRateLimitOptIn.a": true
    }
  },
  "alpha": {}
}`)
	ids, err := GoOn(desk, ka, kb, nil, nil, goNow, goNow)
	if !slices.Equal(ids, []string{"local_x"}) || err != nil {
		t.Fatal(ids, err)
	}
	if got, want := file(t, desk, mainList), `{
	"choices": {
		"a": true
	},
	"migrated": [
		"a"
	],
	"windows": {
		"c/q": {},
		"a/o": {
			"local_y": {
				"resetsAt": 1798142400,
				"attempt": 0,
				"optedIn": false,
				"armed": false
			}
		},
		"b/p": {
			"local_x": {
				"resetsAt": 1798135200,
				"attempt": 1,
				"optedIn": true,
				"armed": true
			}
		}
	},
	"later": 1
}`; got != want {
		t.Errorf("main list:\n%s", got)
	}
	if got, want := file(t, desk, prefsList), `{
  "zeta": "a < b",
  "preferences": {
    "sidebarMode": "code",
    "epitaxyPrefs": {
      "autoResumeRateLimit.a": {},
      "starred": [],
      "autoResumeRateLimitOptIn.a": true,
      "autoResumeRateLimit.b": {
        "local_x": {
          "resetsAt": 1798135200,
          "attempt": 1,
          "optedIn": true
        }
      }
    }
  },
  "alpha": {}
}`; got != want {
		t.Errorf("page's list:\n%s", got)
	}
}

// stopped is a chat that its weekly limit stopped so long ago.
func stopped(id string, ago time.Duration) StoppedChat {
	return StoppedChat{ID: "local_" + id, Limit: Limit{Kind: SevenDay, At: goNow.Add(-ago), Resets: goNow.Add(50 * time.Hour)}}
}

func TestGoOn(t *testing.T) {
	x, z := []StoppedChat{stopped("x", time.Hour)}, []StoppedChat{stopped("z", time.Hour)}
	over := stopped("z", 12*time.Hour)
	over.Limit.Kind, over.Limit.Resets = FiveHour, goNow.Add(-7*time.Hour)
	entry := func(id, reset, rest string) string {
		return `"local_` + id + `":{"resetsAt":` + reset + `,"attempt":0,` + rest + `}`
	}
	armed, plain := `"optedIn":true,"armed":true`, `"optedIn":true`
	main := func(id, body string) string {
		return `{"choices":{},"migrated":[],"windows":{"` + id + `":{` + body + `}}}`
	}
	page := func(acct, body string) string {
		return `{"preferences":{"epitaxyPrefs":{"autoResumeRateLimit.` + acct + `":{` + body + `}}}}`
	}
	for _, c := range []struct {
		name        string
		main, prefs string
		also        []StoppedChat
		ownReset    bool
		setup       func(desk string)
		want        string // what b's main list says after it, "" when neither file may change
	}{
		{"each keeps its own reset", main("a/o", entry("x", in2h, armed)), `{}`, nil, true, nil, `{"local_x":{"resetsAt":1798142400,"attempt":0,"optedIn":true,"armed":true}}`},
		{"only the page kept a list", "", page("a", entry("x", in2h, plain)), nil, false, nil, `{"local_x":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},
		{"a chat Desktop doesn't list", main("a/o", ""), `{}`, z, false, nil, `{"local_z":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},
		{"Desktop never kept a list", "", "", z, false, nil, `{"local_z":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},
		{"listed and found again", main("a/o", entry("x", in2h, armed)), `{}`, []StoppedChat{stopped("x", time.Hour), stopped("z", time.Hour)}, false, nil,
			`{"local_x":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true},"local_z":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},
		{"an old entry of the new account", main("b/p", entry("z", in2h, `"optedIn":true,"armed":false`)), `{}`, z, false, nil,
			`{"local_z":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},

		{"what is too old for Desktop goes", main("b/p", entry("w", hours, armed)), page("b", entry("w", hours, plain)), z, false, nil,
			`{"local_z":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},

		{"the page's list is the newer one", main("a/o", entry("x", hours, armed)), page("a", entry("x", in2h, plain)), nil, false, nil,
			`{"local_x":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},

		{"it stopped again, and only the page's list says so", main("a/o", entry("x", ago2h, armed)), page("a", entry("x", in2h, plain)), nil, true, nil,
			`{"local_x":{"resetsAt":1798142400,"attempt":0,"optedIn":true,"armed":true}}`},

		{"unticked for an earlier reset on another account", `{"windows":{"a/o":{` + entry("x", in2h, armed) + `},"c/q":{` + entry("x", ago2h, `"optedIn":false,"armed":false`) + `}}}`, `{}`, nil, true, nil,
			`{"local_x":{"resetsAt":1798142400,"attempt":0,"optedIn":true,"armed":true}}`},
		{"unticked at an earlier stop", main("a/o", entry("x", hours, `"optedIn":false,"armed":false`)), `{}`, x, false, nil,
			`{"local_x":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},

		{"nothing waits", main("a/o", ""), `{}`, nil, false, nil, ""},
		{"Desktop went on with it, the page's list is older", main("a/o", `"local_x":{"resetsAt":`+in2h+`,"attempt":1,"optedIn":true,"armed":false}`), page("a", entry("x", in2h, plain)), nil, false, nil, ""},
		{"the user unticked it", main("a/o", entry("x", in2h, `"optedIn":false,"armed":false`)), `{}`, x, false, nil, ""},
		{"unticked so long ago that Desktop drops the entry", main("a/o", entry("x", hours, `"optedIn":false,"armed":false`)), `{}`, []StoppedChat{stopped("x", 12*time.Hour)}, false, nil, ""},
		{"its limit reset too long ago for Desktop", main("a/o", ""), `{}`, []StoppedChat{over}, false, nil, ""},
		{"unticked on the page", "", page("a", entry("x", in2h, `"optedIn":false`)), x, false, nil, ""},
		{"unticked on the page after it stopped again", main("a/o", entry("x", ago2h, armed)), page("a", entry("x", in2h, `"optedIn":false`)), nil, true, nil, ""},
		{"unticked on the page for the reset both lists have", main("a/o", entry("x", in2h, armed)), page("a", entry("x", in2h, `"optedIn":false`)), nil, true, nil, ""},
		{"unticked on the page after Desktop had moved its list", `{"choices":{},"migrated":["a"],"windows":{"a/o":{` + entry("x", in2h, armed) + `}}}`, page("a", entry("x", in2h, `"optedIn":false`)), nil, true, nil, ""},
		{"only in the page's list, which Desktop left behind", `{"choices":{},"migrated":["a"],"windows":{"a/o":{}}}`, page("a", entry("x", in2h, plain)), nil, true, nil, ""},
		{"unticked on the new account", `{"windows":{"a/o":{` + entry("x", in2h, armed) + `},"b/p":{` + entry("x", in2h, `"optedIn":false,"armed":false`) + `}}}`, `{}`, nil, false, nil, ""},
		{"it already went on three times without the user", main("a/o", entry("x", in2h, `"optedIn":true,"armed":true,"personCapped":true`)), `{}`, x, false, nil, ""},
		{"switched off on the account it leaves", `{"choices":{"a":false}}`, `{}`, x, false, nil, ""},
		{"switched off there on the page", "", `{"preferences":{"epitaxyPrefs":{"autoResumeRateLimitOptIn.a":false,"autoResumeRateLimit.a":{` + entry("x", in2h, plain) + `}}}}`, x, false, nil, ""},
		{"switched off on a third account it waits on", `{"choices":{"c":false},"windows":{"c/q":{` + entry("x", in2h, armed) + `}}}`, `{}`, nil, false, nil, ""},
		{"switched off on the new account", `{"choices":{"b":false},"windows":{"a/o":{` + entry("x", in2h, armed) + `}}}`, `{}`, z, false, nil, ""},
		{"10 minutes too old for Desktop", main("a/o", entry("x", "1798113000", armed)), `{}`, nil, false, nil, ""},
		{"10 minutes before that", main("a/o", entry("x", "1798114200", armed)), `{}`, nil, false, nil,
			`{"local_x":{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}}`},
		{"not on the new account", main("a/o", entry("other", in2h, armed)), `{}`, []StoppedChat{stopped("another", time.Hour)}, false, nil, ""},
		{"odd entries", main("a/o", `"local_x":7,"local_y":{"resetsAt":"soon","attempt":0,"optedIn":true,"armed":true},"local_z":{"resetsAt":`+in2h+`,"attempt":0.5,"optedIn":true,"armed":true}`), `{}`, nil, false, nil, ""},
		{"the user typed the next message already", main("a/o", entry("x", in2h, armed)), `{}`, x, false, func(desk string) {
			p := filepath.Join(desk, "claude-code-sessions", "a", "o", "waiting-input")
			os.MkdirAll(p, 0o700)
			os.WriteFile(filepath.Join(p, "local_x.json"), []byte(`{}`), 0o600)
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			desk := lists(t, c.main, c.prefs)
			if c.setup != nil {
				c.setup(desk)
			}
			at := goNow
			if c.ownReset {
				at = time.Time{}
			}
			ids, err := GoOn(desk, ka, kb, c.also, nil, at, goNow)
			if err != nil {
				t.Fatal(err)
			}
			n := len(ids)
			main, prefs := file(t, desk, mainList), file(t, desk, prefsList)
			if c.want == "" {
				if n != 0 || main != c.main || prefs != c.prefs {
					t.Fatalf("n = %d\n%s\n%s", n, main, prefs)
				}
				return
			}
			if n != strings.Count(c.want, "resetsAt") || !strings.Contains(strings.Join(strings.Fields(main), ""), `"b/p":`+c.want) {
				t.Errorf("n = %d, main list:\n%s", n, main)
			}
			if c.prefs != "" && !strings.Contains(strings.Join(strings.Fields(prefs), ""), `"autoResumeRateLimit.b":`+strings.ReplaceAll(c.want, `,"armed":true`, "")) {
				t.Errorf("page's list:\n%s", prefs)
			}
			if c.prefs == "" && prefs != "" {
				t.Errorf("made up settings for the page:\n%s", prefs)
			}
			if fi, err := os.Stat(filepath.Join(desk, mainList)); err != nil {
				t.Error(err)
			} else if fi.Mode().Perm() != 0o600 {
				t.Errorf("mode %v", fi.Mode())
			}
		})
	}
}

// What the user unticked can't be told from a file that can't be read, so nothing changes then.
func TestGoOnLeavesWhatItCannotRead(t *testing.T) {
	good, bad := `{"windows":{"a/o":{"local_x":{"resetsAt":`+in2h+`,"attempt":0,"optedIn":true,"armed":true}}}}`, `{"windows":{`
	for _, f := range [][2]string{{good, bad}, {bad, `{}`}, {good, `[]`}} {
		desk := lists(t, f[0], f[1])
		if ids, err := GoOn(desk, ka, kb, []StoppedChat{stopped("z", time.Hour)}, nil, goNow, goNow); len(ids) != 0 || err == nil || strings.Contains(err.Error(), "local_") {
			t.Errorf("%q: %v %v", f, ids, err)
		}
		if file(t, desk, mainList) != f[0] || file(t, desk, prefsList) != f[1] {
			t.Errorf("%q changed", f)
		}
	}
}

// A chat that is open in a terminal is left to the terminal: two of them on one chat would work against each other.
func TestGoOnLeavesChatsOpenInATerminal(t *testing.T) {
	list := `{"windows":{"a/o":{"local_x":{"resetsAt":` + in2h + `,"attempt":0,"optedIn":true,"armed":true},"local_y":{"resetsAt":` + in2h + `,"attempt":0,"optedIn":true,"armed":true}}}}`
	live := []LiveSession{{ID: "cli-x", Entrypoint: "cli"}, {ID: "cli-z", Entrypoint: "cli"}, {ID: "cli-y", Entrypoint: "claude-desktop"}, {Entrypoint: "cli"}}
	desk := lists(t, list, `{}`)
	put(t, desk, kb, "local_w.json", 0, `{}`) // names no session: nothing says it is open anywhere
	ids, err := GoOn(desk, ka, kb, []StoppedChat{stopped("z", time.Hour), stopped("w", time.Hour)}, live, goNow, goNow)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(file(t, desk, mainList)), "")
	const e = `{"resetsAt":1798135200,"attempt":0,"optedIn":true,"armed":true}`
	if want := `"b/p":{"local_w":` + e + `,"local_y":` + e + `}`; !slices.Equal(ids, []string{"local_w", "local_y"}) || !strings.Contains(got, want) {
		t.Errorf("%v, main list: %s", ids, got)
	}
}

// Nothing goes on when Desktop's list can't be written.
func TestGoOnTellsWhenItCannotWrite(t *testing.T) {
	desk := lists(t, `{"windows":{}}`, `{}`)
	os.Chmod(desk, 0o500)
	defer os.Chmod(desk, 0o700)
	if ids, err := GoOn(desk, ka, kb, []StoppedChat{stopped("z", time.Hour)}, nil, goNow, goNow); len(ids) != 0 || err == nil {
		t.Fatalf("%v %v", ids, err)
	}
}
