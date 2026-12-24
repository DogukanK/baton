package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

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

// ask runs the daemon's check with a user who answers on, and reports whether the dialog came up.
func (e *switchEnv) ask(t *testing.T, on, ok bool) (asked bool) {
	t.Helper()
	e.a.keepAsked = false // as after a restart
	e.a.AskKeepSessions = func(context.Context) (bool, bool) { asked = true; return on, ok }
	synctest.Test(t, func(t *testing.T) {
		if err := e.a.askKeepSessions(t.Context(), func() {}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
	})
	return asked
}

func (e *switchEnv) keeps(t *testing.T) bool { t.Helper(); return e.config(t).KeepSessions }

// The daemon asks once there are two accounts, until it has an answer, and changes nothing before a yes.
func TestKeepSessionsAsksOnce(t *testing.T) {
	e := newSwitchEnv(t)
	claudeSettings(t, `{"a":1}`)
	accts, _ := e.a.Store.Accounts()
	e.a.Store.SaveAccounts(accts[:1])
	if e.ask(t, true, true) {
		t.Fatal("asked with one account")
	}
	e.a.Store.SaveAccounts(accts)
	if !e.ask(t, false, false) || claudeSettings(t) != `{"a":1}` || e.keeps(t) || e.state(t).SessionsAsked {
		t.Fatalf("no answer: %s", claudeSettings(t))
	}
	if !e.ask(t, true, true) || !strings.Contains(claudeSettings(t), dialogLine) || !e.keeps(t) || !e.state(t).SessionsKept {
		t.Fatalf("yes: %s", claudeSettings(t))
	}
	if fi, _ := os.Stat(filepath.Join(paths.ClaudeHome(), "settings.json")); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	claudeSettings(t, `{"a":2}`) // taken out by hand
	if e.ask(t, true, true) || claudeSettings(t) != `{"a":2}` {
		t.Fatal("asked again or put back")
	}
}

func TestKeepSessionsNo(t *testing.T) {
	e := newSwitchEnv(t)
	claudeSettings(t, `{"a":1}`)
	if !e.ask(t, false, true) || claudeSettings(t) != `{"a":1}` || e.keeps(t) {
		t.Fatalf("no: %s", claudeSettings(t))
	}
	if e.ask(t, true, true) {
		t.Fatal("asked again after a no")
	}
}

// A choice made in the menu while the dialog is open wins over its answer.
func TestKeepSessionsMenuBeatsTheDialog(t *testing.T) {
	e := newSwitchEnv(t)
	claudeSettings(t, `{}`)
	if err := e.a.SetKeepSessions(false); err != nil {
		t.Fatal(err)
	}
	if err := e.a.setKeepSessions(true, true); err != nil || claudeSettings(t) != `{}` || e.keeps(t) {
		t.Fatalf("%v %s", err, claudeSettings(t))
	}
}

func TestKeepSessionsLeavesTheUsersChoice(t *testing.T) {
	for v, on := range map[string]bool{"0": false, "1": true, "true": true} {
		e := newSwitchEnv(t)
		own := `{"env":{"` + doctor.AccountDialogEnv + `":"` + v + `"}}`
		claudeSettings(t, own)
		if e.ask(t, !on, true) || claudeSettings(t) != own || e.keeps(t) != on || e.state(t).SessionsKept {
			t.Fatalf("%s: %s", v, claudeSettings(t))
		}
		if err := e.a.undoKeepSessions(true); err != nil || claudeSettings(t) != own {
			t.Fatalf("uninstall: %v %s", err, claudeSettings(t))
		}
	}
	e := newSwitchEnv(t)
	claudeSettings(t, `{"env":{"`+doctor.AccountDialogEnv+`":"0"}}`)
	// asked for in the menu, it wins
	if err := e.a.SetKeepSessions(true); err != nil || !strings.Contains(claudeSettings(t), dialogLine) {
		t.Fatalf("on: %v %s", err, claudeSettings(t))
	}
	if err := e.a.SetKeepSessions(false); err != nil || strings.Contains(claudeSettings(t), doctor.AccountDialogEnv) {
		t.Fatalf("off: %v %s", err, claudeSettings(t))
	}
	claudeSettings(t, `{broken`)
	if err := e.a.SetKeepSessions(true); err == nil || claudeSettings(t) != `{broken` {
		t.Fatalf("broken file: %v %s", err, claudeSettings(t))
	}
	if e.keeps(t) {
		t.Error("shown as on although it isn't")
	}
}

// Without Claude Code's folder there is nowhere to put it. The user has to hear that, and hasn't chosen yet.
func TestKeepSessionsWithoutClaudeCode(t *testing.T) {
	e := newSwitchEnv(t)
	os.RemoveAll(paths.ClaudeHome())
	if err := e.a.SetKeepSessions(true); err == nil || e.state(t).SessionsAsked || e.state(t).SessionsKept {
		t.Errorf("on: err %v, state %+v", err, e.state(t))
	}
	if err := e.a.SetKeepSessions(false); err != nil || !e.state(t).SessionsAsked {
		t.Errorf("off: err %v, state %+v", err, e.state(t))
	}
	if _, err := os.Stat(paths.ClaudeHome()); err == nil {
		t.Error("baton made the folder")
	}
}

func TestUninstallTakesTheSettingOut(t *testing.T) {
	e := newSwitchEnv(t)
	recordRuns(e.a, true)
	claudeSettings(t, `{"env":{"A":"1"}}`)
	e.ask(t, true, true)
	if err := e.a.Uninstall(false); err != nil || claudeSettings(t) != `{"env":{"A":"1"}}` || e.state(t).SessionsKept || e.keeps(t) {
		t.Fatalf("%v %s", err, claudeSettings(t))
	}
	if !e.ask(t, false, true) {
		t.Error("a new install doesn't ask")
	}
	// a mistake in baton's own settings is no reason to leave it there, or to touch them
	e.a.SetKeepSessions(true)
	own := filepath.Join(paths.Home(), "settings.json")
	os.WriteFile(own, []byte(`{"cooldown": "soon"}`), 0o600)
	if err := e.a.Uninstall(false); err != nil || claudeSettings(t) != `{"env":{"A":"1"}}` || e.state(t).SessionsKept || e.state(t).SessionsAsked || readFile(t, own) != `{"cooldown": "soon"}` {
		t.Fatalf("%v %s, state %+v", err, claudeSettings(t), e.state(t))
	}
}

// baton 0.2.2 and 0.3.0 had it in their settings.json too. What counts is what Claude Code goes by.
func TestKeepSessionsAfterAnUpgrade(t *testing.T) {
	e := newSwitchEnv(t)
	for _, old := range []string{"true", "false"} {
		os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"thresholdPct":80,"keepSessions":`+old+`}`), 0o600)
		if claudeSettings(t, `{}`); e.keeps(t) || e.config(t).ThresholdPct != 80 {
			t.Errorf("%s: on, although Claude Code asks: %+v", old, e.config(t))
		}
		if claudeSettings(t, `{"env":{`+dialogLine+`}}`); !e.keeps(t) {
			t.Errorf("%s: off, although Claude Code doesn't ask", old)
		}
	}
}
