package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/paths"
)

const dialogLine = `"` + doctor.AccountDialogEnv + `": "1"`

func claudeSettings(t *testing.T, write ...string) string {
	t.Helper()
	p := filepath.Join(paths.ClaudeHome(), "settings.json")
	if len(write) > 0 {
		os.MkdirAll(paths.ClaudeHome(), 0o700)
		if err := os.WriteFile(p, []byte(write[0]), 0o640); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, 0o640)
	}
	b, _ := os.ReadFile(p)
	return string(b)
}

// Adding and taking out the setting changes one spot and leaves the user's file as it was.
func TestKeepSessionsEditsOneSpot(t *testing.T) {
	for in, want := range map[string]string{
		"{\n  \"model\": \"x\",\n  \"env\": {\n    \"B\": \"1.50\",\n    \"A\": \"<&>\"\n  }\n}\n": "{\n  \"model\": \"x\",\n  \"env\": {\n    " + dialogLine + ",\n    \"B\": \"1.50\",\n    \"A\": \"<&>\"\n  }\n}\n",
		`{"env":{"A":"env"}}`:       `{"env":{` + dialogLine + `,"A":"env"}}`,
		`{"x":{"env":{}},"env":{}}`: `{"x":{"env":{}},"env":{` + dialogLine + `}}`,
	} {
		got, err := addClaudeEnv([]byte(in), doctor.AccountDialogEnv, "1")
		if err != nil || string(got) != want {
			t.Errorf("add to %q = %q, %v", in, got, err)
		}
		if back, err := dropClaudeEnv(got, doctor.AccountDialogEnv); err != nil || string(back) != in {
			t.Errorf("drop from %q = %q, %v", got, back, err)
		}
	}
	for in, want := range map[string]string{
		"{\n  \"a\": 1\n}": "{\n  \"env\": {" + dialogLine + "},\n  \"a\": 1\n}",
		"{\n}\n":           "{\n  \"env\": {" + dialogLine + "}\n}\n",
		`{}`:               `{"env": {` + dialogLine + `}}`,
	} {
		if got, err := addClaudeEnv([]byte(in), doctor.AccountDialogEnv, "1"); err != nil || string(got) != want {
			t.Errorf("add to %q = %q, %v", in, got, err)
		}
	}
	if got, err := dropClaudeEnv([]byte(`{"env": {"A": "1", "K": "0" }}`), "K"); err != nil || string(got) != `{"env": {"A": "1" }}` {
		t.Errorf("drop the last = %q, %v", got, err)
	}
	for _, bad := range []string{`{not json`, `[]`, `{"env":[]}`, `{"env":null}`, "// comment\n{}", `{"env":{"A":"1"},"env":{}} x`} {
		if got, err := addClaudeEnv([]byte(bad), "K", "1"); err == nil {
			t.Errorf("add to %q = %q", bad, got)
		}
	}
}

// The daemon adds the setting once, tells the user, and leaves what the user did to it afterwards alone.
func TestKeepSessionsAddsItOnce(t *testing.T) {
	e := newSwitchEnv(t)
	claudeSettings(t, `{"a":1}`)
	accts, _ := e.a.Store.Accounts()
	keep := func() {
		t.Helper()
		if err := e.a.keepSessions(); err != nil {
			t.Fatal(err)
		}
	}
	e.a.Store.SaveAccounts(accts[:1])
	if keep(); claudeSettings(t) != `{"a":1}` {
		t.Fatal("added with one account")
	}
	e.a.Store.SaveAccounts(accts)
	n := len(e.notes)
	if keep(); !strings.Contains(claudeSettings(t), dialogLine) || len(e.notes) != n+1 || !e.state(t).SessionsKept {
		t.Fatalf("%s, notes %q", claudeSettings(t), e.notes)
	}
	if fi, _ := os.Stat(filepath.Join(paths.ClaudeHome(), "settings.json")); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	claudeSettings(t, `{"a":2}`) // taken out by hand
	if keep(); claudeSettings(t) != `{"a":2}` {
		t.Fatal("put back")
	}
}

func TestKeepSessionsLeavesTheUsersChoice(t *testing.T) {
	e := newSwitchEnv(t)
	own := `{"env":{"` + doctor.AccountDialogEnv + `":"0"}}`
	claudeSettings(t, own)
	if err := e.a.keepSessions(); err != nil || claudeSettings(t) != own || e.state(t).SessionsKept {
		t.Fatalf("%v %s", err, claudeSettings(t))
	}
	if err := e.a.undoKeepSessions(); err != nil || claudeSettings(t) != own {
		t.Fatalf("uninstall: %v %s", err, claudeSettings(t))
	}
	// asked for in the menu, it wins
	if err := e.a.SetKeepSessions(true); err != nil || !strings.Contains(claudeSettings(t), dialogLine) {
		t.Fatalf("on: %v %s", err, claudeSettings(t))
	}
	if err := e.a.SetKeepSessions(false); err != nil || strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Fatalf("off: %v %s", err, claudeSettings(t))
	}
	if err := e.a.keepSessions(); err != nil || strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Fatalf("added while off: %v %s", err, claudeSettings(t))
	}
	claudeSettings(t, `{broken`)
	if err := e.a.SetKeepSessions(true); err == nil || claudeSettings(t) != `{broken` {
		t.Fatalf("broken file: %v %s", err, claudeSettings(t))
	}
	if set, _ := e.a.Store.Settings(); set.KeepSessions {
		t.Error("shown as on although it isn't")
	}
}

func TestUninstallTakesTheSettingOut(t *testing.T) {
	e := newSwitchEnv(t)
	claudeSettings(t, `{"env":{"A":"1"}}`)
	if err := e.a.keepSessions(); err != nil {
		t.Fatal(err)
	}
	if err := e.a.undoKeepSessions(); err != nil || claudeSettings(t) != `{"env":{"A":"1"}}` || e.state(t).SessionsKept {
		t.Fatalf("%v %s", err, claudeSettings(t))
	}
}

// A settings.json from an older baton doesn't name it: on.
func TestKeepSessionsIsOnAfterAnUpgrade(t *testing.T) {
	e := newSwitchEnv(t)
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"thresholdPct":80,"hysteresisPct":10,"cooldown":"5m","pollEvery":"1m","inputIdle":"1m","strategy":"best"}`), 0o600)
	if set, err := e.a.Store.Settings(); err != nil || !set.KeepSessions || set.ThresholdPct != 80 {
		t.Fatalf("%+v %v", set, err)
	}
}
