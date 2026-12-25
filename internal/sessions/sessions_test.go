package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

func TestLiveStatusIgnoresDeadPids(t *testing.T) {
	home := t.TempDir()
	d := filepath.Join(home, "sessions")
	os.MkdirAll(d, 0o700)
	os.WriteFile(filepath.Join(d, "1.json"), []byte(`{"pid":1,"entrypoint":"claude-desktop","status":"busy"}`), 0o600)
	os.WriteFile(filepath.Join(d, "2.json"), []byte(`{"pid":2,"entrypoint":"cli","status":"idle"}`), 0o600)
	os.WriteFile(filepath.Join(d, "2.abc.key"), []byte(`x`), 0o600)
	got, err := Live(home, func(pid int) bool { return pid == 2 })
	if err != nil || len(got) != 1 || got[0].PID != 2 || CodeTabOf(got).Busy {
		t.Fatalf("%v %v", got, err)
	}
}

// Whether a session is still open can only be said when every record can be read. Claude Code doesn't write them in one go.
func TestIsOpen(t *testing.T) {
	const s1, s2 = `{"pid":1,"sessionId":"s1"}`, `{"pid":2,"sessionId":"s2"}`
	for name, c := range map[string]struct {
		files       map[string]string // nil: no folder
		open, known bool
	}{
		"open":                             {map[string]string{"1.json": s1, "2.json": s2}, true, true},
		"closed":                           {map[string]string{"2.json": s2}, false, true},
		"it was the only one":              {map[string]string{}, false, true},
		"it ended without a word":          {map[string]string{"9.json": `{"pid":9,"sessionId":"s1"}`}, false, true},
		"one is being written":             {map[string]string{"1.json": `{"pid":1,"sess`, "2.json": s2}, false, false},
		"another one is":                   {map[string]string{"1.json": s1, "2.json": ""}, true, true},
		"one that has ended was cut off":   {map[string]string{"2.json": s2, "9.json": `{"pid":9`}, false, true},
		"no record of a session":           {map[string]string{"2.json": s2, "x.json": "{", "2.abc.key": "x"}, false, true},
		"Claude Code calls it by new name": {map[string]string{"1.json": `{"pid":1,"id":"s1"}`}, false, false},
		"Claude Code leaves no records":    {nil, false, false},
	} {
		home := t.TempDir()
		if c.files != nil {
			os.MkdirAll(filepath.Join(home, "sessions"), 0o700)
		}
		for f, body := range c.files {
			os.WriteFile(filepath.Join(home, "sessions", f), []byte(body), 0o600)
		}
		live, err := Live(home, func(pid int) bool { return pid < 9 })
		if open, known := IsOpen(live, "s1"); err != nil || open != c.open || known != c.known {
			t.Errorf("%s: open %v, known %v, %v, %+v", name, open, known, err, live)
		}
	}
}

// What the sessions in Desktop's Code tab are at decides whether Desktop can restart. Claude Code writes it down itself,
// in a format that isn't documented: a word baton doesn't know must not pass for "nothing going on".
func TestCodeTab(t *testing.T) {
	at := func(min int) time.Time { return time.UnixMilli(int64(min) * 60_000) }
	home := t.TempDir()
	d := filepath.Join(home, "sessions")
	os.MkdirAll(d, 0o700)
	tab := func(entries ...string) CodeTab {
		t.Helper()
		old, _ := filepath.Glob(filepath.Join(d, "*"))
		for _, p := range old {
			os.Remove(p)
		}
		for i, e := range entries {
			os.WriteFile(filepath.Join(d, fmt.Sprint(i, ".json")), []byte(`{"pid":1,"sessionId":"s","entrypoint":"claude-desktop",`+e+`}`), 0o600)
		}
		live, err := Live(home, func(int) bool { return true })
		if err != nil || len(live) != len(entries) {
			t.Fatal(live, err)
		}
		return CodeTabOf(live)
	}
	const idle = `"status":"idle","statusUpdatedAt":600000`
	for _, c := range []struct {
		name    string
		entries []string
		want    CodeTab
	}{
		{"nothing open", nil, CodeTab{}},
		{"idle", []string{idle, `"status":"idle","statusUpdatedAt":1200000`}, CodeTab{Changed: at(20)}},
		{"at work", []string{`"status":"busy","statusUpdatedAt":300000`, idle}, CodeTab{Busy: true, Changed: at(10)}},
		{"a question open", []string{`"status":"waiting","statusUpdatedAt":300000`, idle}, CodeTab{Waiting: true, Asked: at(5), Changed: at(10)}},
		{"two questions: the newer one counts", []string{`"status":"waiting","statusUpdatedAt":300000`, `"status":"waiting","statusUpdatedAt":240000`}, CodeTab{Waiting: true, Asked: at(5), Changed: at(5)}},
		{"a question nobody dated", []string{`"status":"waiting"`}, CodeTab{Waiting: true}},
		{"idle, but a command it started still runs", []string{`"status":"shell","statusUpdatedAt":300000`}, CodeTab{Running: true, Changed: at(5)}},
		{"a word baton doesn't know", []string{idle, `"status":"compacting","statusUpdatedAt":300000`}, CodeTab{Busy: true, Unknown: "compacting", Changed: at(10)}},
		{"no status at all", []string{`"kind":"interactive"`}, CodeTab{Busy: true, Unknown: "none"}},
	} {
		if got := tab(c.entries...); !got.Changed.Equal(c.want.Changed) || !got.Asked.Equal(c.want.Asked) ||
			got.Busy != c.want.Busy || got.Waiting != c.want.Waiting || got.Running != c.want.Running || got.Unknown != c.want.Unknown {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	if got := CodeTabOf([]LiveSession{{Entrypoint: "cli", Status: "busy", Since: at(5)}, {Entrypoint: "cli", Status: "waiting"}}); got != (CodeTab{}) {
		t.Errorf("terminal sessions counted: %+v", got)
	}
}

func TestInDesktop(t *testing.T) {
	live := []LiveSession{{ID: "d", Entrypoint: "claude-desktop"}, {ID: "t", Entrypoint: "cli"}, {ID: "both", Entrypoint: "cli"},
		{ID: "both", Entrypoint: "claude-desktop"}, {ID: "none"}, {Entrypoint: "claude-desktop"}}
	for _, c := range []struct {
		id, env string
		want    bool
	}{
		{"d", "", true}, {"d", "cli", true},
		{"t", "", false}, {"t", "claude-desktop", false}, // a terminal session started from a Code tab inherits its environment
		{"both", "", false}, {"both", "claude-desktop", true},
		{"none", "", false}, {"none", "claude-desktop", true},
		{"gone", "", false}, {"gone", "cli", false}, {"gone", "claude-desktop", true},
		{"", "", false}, {"", "claude-desktop", true},
	} {
		if got := InDesktop(live, c.id, c.env); got != c.want {
			t.Errorf("InDesktop(%q, %q) = %v", c.id, c.env, got)
		}
	}
}

var ka, kb = state.AccountKey{AccountUUID: "a", OrgUUID: "o"}, state.AccountKey{AccountUUID: "b", OrgUUID: "p"}

func put(t *testing.T, desk string, k state.AccountKey, name string, ts int, body string) {
	t.Helper()
	d := filepath.Join(desk, "claude-code-sessions", k.AccountUUID, k.OrgUUID)
	os.MkdirAll(d, 0o700)
	if body == "" {
		body = fmt.Sprintf(`{"lastActivityAt":%d}`, ts)
	}
	if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(desk string, k state.AccountKey, name string) string {
	b, _ := os.ReadFile(filepath.Join(desk, "claude-code-sessions", k.AccountUUID, k.OrgUUID, name))
	return string(b)
}

func TestShareNewestWins(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	put(t, desk, kb, "local_1.json", 5, "")
	put(t, desk, ka, "local_2.json", 3, "")
	put(t, desk, ka, "account-plugins-sent.json", 0, "{}")
	m, err := Share(desk, bh, []state.AccountKey{ka, kb})
	if err != nil || m.Written != 2 {
		t.Fatal(m, err)
	}
	if read(desk, ka, "local_1.json") != `{"lastActivityAt":5}` || read(desk, kb, "local_2.json") == "" || read(desk, kb, "account-plugins-sent.json") != "" {
		t.Fatal("merge wrong")
	}
}

func TestShareCreatesMissingFolder(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(desk, "claude-code-sessions", "b", "p"))
	if err != nil || st.Mode().Perm() != 0o700 || read(desk, kb, "local_1.json") == "" {
		t.Fatal("folder not created or file not copied", err)
	}
}

func TestShareDeletionPropagates(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	put(t, desk, ka, "local_2.json", 1, "")
	keys := []state.AccountKey{ka, kb}
	Share(desk, bh, keys)
	os.Remove(filepath.Join(desk, "claude-code-sessions", "a", "o", "local_1.json"))
	Share(desk, bh, keys)
	if read(desk, kb, "local_1.json") != "" || read(desk, ka, "local_1.json") != "" || read(desk, kb, "local_2.json") == "" {
		t.Fatal("deletion not propagated")
	}
}

func TestShareSkipsUnparseable(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_bad.json", 0, "{oops")
	put(t, desk, kb, "local_ok.json", 1, "")
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	if read(desk, ka, "local_bad.json") != "{oops" || read(desk, kb, "local_bad.json") != "" || read(desk, ka, "local_ok.json") == "" {
		t.Fatal("unparseable handled wrong")
	}
}

func exists(desk string, k state.AccountKey, name string) bool { return read(desk, k, name) != "" }

func TestShareNewAccountWithEmptyFolderLosesNothing(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	put(t, desk, ka, "local_2.json", 2, "")
	Share(desk, bh, []state.AccountKey{ka})
	os.MkdirAll(filepath.Join(desk, "claude-code-sessions", "b", "p"), 0o700)
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	for _, k := range []state.AccountKey{ka, kb} {
		if !exists(desk, k, "local_1.json") || !exists(desk, k, "local_2.json") {
			t.Fatal("lost sessions", k)
		}
	}
}

func TestShareNewAccountMissingFolderLosesNothing(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 1, "")
	Share(desk, bh, []state.AccountKey{ka})
	if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil || !exists(desk, ka, "local_1.json") || !exists(desk, kb, "local_1.json") {
		t.Fatal("lost sessions", err)
	}
}

func TestShareCorruptIndexDeletesNothing(t *testing.T) {
	for _, idx := range []string{"{oops", `["local_1.json"]`} {
		desk, bh := t.TempDir(), t.TempDir()
		put(t, desk, ka, "local_1.json", 1, "")
		put(t, desk, kb, "local_2.json", 1, "")
		os.WriteFile(filepath.Join(bh, "sessions-index.json"), []byte(idx), 0o600)
		if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
			t.Fatal(err)
		}
		if !exists(desk, ka, "local_2.json") || !exists(desk, kb, "local_1.json") {
			t.Fatal("deleted with index", idx)
		}
	}
}

func names(t *testing.T, desk string, k state.AccountKey) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(desk, "claude-code-sessions", k.AccountUUID, k.OrgUUID, "local_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Nobody deletes most of a long list between two switches: a reset Desktop, a restored backup or a cleaner app did. The
// other account's list must not follow it.
func TestSharePutsBackAListThatVanished(t *testing.T) {
	for _, c := range []struct {
		name        string
		chats, gone int
		want        int // left on each account
	}{
		{"the whole list", 50, 50, 50},
		{"half of it", 50, 25, 50},
		{"a dozen of a hundred, by hand", 100, 12, 88},
		{"ten of a dozen, by hand", 12, 10, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			desk, bh := t.TempDir(), t.TempDir()
			for i := range c.chats {
				put(t, desk, ka, fmt.Sprintf("local_%d.json", i), 1000+i, "")
			}
			keys := []state.AccountKey{ka, kb}
			if _, err := Share(desk, bh, keys); err != nil {
				t.Fatal(err)
			}
			for _, p := range names(t, desk, kb)[:c.gone] {
				os.Remove(p)
			}
			m, err := Share(desk, bh, keys)
			if err != nil {
				t.Fatal(err)
			}
			if a, b := len(names(t, desk, ka)), len(names(t, desk, kb)); a != c.want || b != c.want {
				t.Fatalf("left with %d and %d chats, want %d", a, b, c.want)
			}
			if back := c.want == c.chats; back != (m.PutBack == c.gone) || back == (m.Removed == c.gone) {
				t.Fatalf("reported %+v", m)
			}
		})
	}
}

// Desktop leaves deleted_<id> behind for a chat the user deletes, so however many go at once, those are meant.
func TestShareFollowsAMarkedDeletion(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	for i := range 60 {
		put(t, desk, ka, fmt.Sprintf("local_%02d.json", i), 1000+i, "")
	}
	keys := []state.AccountKey{ka, kb}
	if _, err := Share(desk, bh, keys); err != nil {
		t.Fatal(err)
	}
	for i := range 55 {
		os.Remove(filepath.Join(desk, "claude-code-sessions", "b", "p", fmt.Sprintf("local_%02d.json", i)))
		if i < 30 {
			put(t, desk, kb, fmt.Sprintf("deleted_%02d", i), 0, "1798135393000")
		}
	}
	m, err := Share(desk, bh, keys)
	if err != nil || m.Removed != 30 || m.PutBack != 25 {
		t.Fatalf("%+v %v", m, err)
	}
	if a, b := len(names(t, desk, ka)), len(names(t, desk, kb)); a != 30 || b != 30 {
		t.Fatalf("left with %d and %d chats", a, b)
	}
}

// A chat deleted on one account goes everywhere, but its record is kept aside for a while.
func TestShareKeepsACopyOfWhatItRemoves(t *testing.T) {
	desk, bh := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_1.json", 0, `{"lastActivityAt":1,"title":"plan"}`)
	put(t, desk, ka, "local_2.json", 1, "")
	keys := []state.AccountKey{ka, kb}
	Share(desk, bh, keys)
	os.Remove(filepath.Join(desk, "claude-code-sessions", "a", "o", "local_1.json"))
	if _, err := Share(desk, bh, keys); err != nil || exists(desk, kb, "local_1.json") {
		t.Fatal("not removed", err)
	}
	kept, _ := filepath.Glob(filepath.Join(bh, "backups", "*-chats", "b", "p", "local_1.json"))
	if len(kept) != 1 {
		t.Fatalf("copies = %q", kept)
	}
	if b, _ := os.ReadFile(kept[0]); string(b) != `{"lastActivityAt":1,"title":"plan"}` {
		t.Fatalf("copy = %s", b)
	}
}

// Archiving, un-archiving and renaming a chat don't count as activity, so lastActivityAt can't tell which account has
// the later version. Desktop stamps each of them with its own time.
func TestShareCarriesArchiveAndTitle(t *testing.T) {
	for _, c := range []struct{ name, a, b, wantA, wantB string }{
		{"archived on A",
			`{"lastActivityAt":5,"isArchived":true,"archiveSetAtMs":9,"model":"x"}`, `{"lastActivityAt":5,"isArchived":false,"model":"y"}`,
			`{"lastActivityAt":5,"isArchived":true,"archiveSetAtMs":9,"model":"x"}`, `{"archiveSetAtMs":9,"isArchived":true,"lastActivityAt":5,"model":"y"}`},
		{"opened again on B",
			`{"lastActivityAt":5,"isArchived":true,"archiveSetAtMs":9}`, `{"lastActivityAt":5,"isArchived":false,"archiveSetAtMs":12}`,
			`{"archiveSetAtMs":12,"isArchived":false,"lastActivityAt":5}`, `{"lastActivityAt":5,"isArchived":false,"archiveSetAtMs":12}`},
		{"archived on A, then used on B before the archive came over",
			`{"lastActivityAt":5,"isArchived":true,"archiveSetAtMs":9}`, `{"lastActivityAt":7,"isArchived":false}`,
			`{"archiveSetAtMs":9,"isArchived":true,"lastActivityAt":7}`, `{"archiveSetAtMs":9,"isArchived":true,"lastActivityAt":7}`},
		{"used on B after it was archived on A",
			`{"lastActivityAt":5,"isArchived":true,"archiveSetAtMs":9}`, `{"lastActivityAt":12,"isArchived":false}`,
			`{"lastActivityAt":12,"isArchived":false}`, `{"lastActivityAt":12,"isArchived":false}`},
		{"renamed on B",
			`{"lastActivityAt":5,"title":"<old>","titleSource":"auto","previousTitles":["x"]}`, `{"lastActivityAt":5,"title":"<new> & \"q\"","titleSource":"user","titleSetAtMs":8.5}`,
			`{"lastActivityAt":5,"title":"<new> & \"q\"","titleSetAtMs":8.5,"titleSource":"user"}`, `{"lastActivityAt":5,"title":"<new> & \"q\"","titleSource":"user","titleSetAtMs":8.5}`},
		{"no stamps: nobody can tell",
			`{"lastActivityAt":5,"isArchived":true,"title":"p"}`, `{"lastActivityAt":5,"isArchived":false,"title":"q"}`,
			`{"lastActivityAt":5,"isArchived":true,"title":"p"}`, `{"lastActivityAt":5,"isArchived":false,"title":"q"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			desk, bh := t.TempDir(), t.TempDir()
			put(t, desk, ka, "local_1.json", 0, c.a)
			put(t, desk, kb, "local_1.json", 0, c.b)
			if _, err := Share(desk, bh, []state.AccountKey{ka, kb}); err != nil {
				t.Fatal(err)
			}
			if a, b := read(desk, ka, "local_1.json"), read(desk, kb, "local_1.json"); a != c.wantA || b != c.wantB {
				t.Fatalf("A = %s\nwant %s\nB = %s\nwant %s", a, c.wantA, b, c.wantB)
			}
		})
	}
}

// A record that can't be read has no copy to keep, so it stays where it is.
func TestShareKeepsADeletedChatItCannotCopy(t *testing.T) {
	desk, home := t.TempDir(), t.TempDir()
	put(t, desk, ka, "local_x.json", 1, `{}`)
	put(t, desk, kb, "local_x.json", 1, `{}`)
	if _, err := Share(desk, home, []state.AccountKey{ka, kb}); err != nil {
		t.Fatal(err)
	}
	dir := func(k state.AccountKey) string {
		return filepath.Join(desk, "claude-code-sessions", k.AccountUUID, k.OrgUUID, "local_x.json")
	}
	os.Remove(dir(ka)) // the user deletes it
	os.Chmod(dir(kb), 0)
	m, err := Share(desk, home, []state.AccountKey{ka, kb})
	if _, serr := os.Stat(dir(kb)); serr != nil || err != nil {
		t.Fatalf("%+v %v, record: %v", m, err, serr)
	}
}
