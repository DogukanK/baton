package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/app"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

func TestPathHint(t *testing.T) {
	want := "Its folder is not on your PATH. To use the baton command, run this, then open a new Terminal window:\n" +
		"  echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.zprofile\n"
	if got := pathHint("/Users/me/.local/bin", "/Users/me"); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestShellPathDoesNotWaitForBackgroundJobs(t *testing.T) {
	sh := filepath.Join(t.TempDir(), "sh")
	// a shell whose startup file prints and leaves a job behind that holds on to stdout
	if err := os.WriteFile(sh, []byte("#!/bin/sh\nsleep 8 &\necho welcome\nPATH=/from/rc:/bin\neval \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", sh)
	start := time.Now()
	if got := shellPath(); got != "/from/rc:/bin" {
		t.Fatalf("PATH = %q", got)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
}

type closedDesktop struct{}

func (closedDesktop) Running() (bool, error)           { return false, nil }
func (closedDesktop) Inside() (bool, error)            { return false, nil }
func (closedDesktop) Quit(context.Context, bool) error { return nil }
func (closedDesktop) Commands() (int, error)           { return 0, nil }
func (closedDesktop) Launch() error                    { return nil }
func (closedDesktop) Activate() error                  { return nil }

// printed is what baton prints for args.
func printed(t *testing.T, jsonOut bool, args ...string) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	err = run(args, jsonOut)
	os.Stdout = old
	w.Close()
	if err != nil {
		t.Fatalf("baton %v: %v", args, err)
	}
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestConfigCommand(t *testing.T) {
	t.Setenv("BATON_HOME", filepath.Join(t.TempDir(), ".baton"))
	t.Setenv("BATON_CLAUDE_HOME", filepath.Join(t.TempDir(), ".claude"))
	for _, c := range []struct{ args, want string }{
		{"config cooldown 10 minutes", "cooldown is now 10m.\n"},
		{"config cooldown", "cooldown is 10m (default 5m).\nHow long auto-switch rests after a switch, 5m at most once the account is used up.\nIt takes a time from 10s to 1d, like 5m, or off.\n"},
		{"config", "cooldown      10m "},
		{"config cooldown default", "cooldown is now 5m.\n"},
		{"config autoupdate on", "autoupdate is now on.\n"},
		{"config reset", "Every setting is back to its default.\n"},
		{"config autoupdate", "autoupdate is off.\nInstall new versions of baton by itself.\nIt takes on or off.\n"},
	} {
		if got := printed(t, false, strings.Fields(c.args)...); got != c.want && (c.args != "config" || !strings.Contains(got, c.want)) {
			t.Errorf("baton %s printed\n%s\nwant\n%s", c.args, got, c.want)
		}
	}
	// what a reset leaves is said, and so is what baton can't do anything with
	os.MkdirAll(paths.ClaudeHome(), 0o700)
	os.WriteFile(filepath.Join(paths.ClaudeHome(), "settings.json"), []byte(`{"env":{"`+doctor.AccountDialogEnv+`":"1"}}`), 0o600)
	if got, want := printed(t, false, "config", "reset"), "Every setting is back to its default, except sessions: you turned that on in Claude Code's settings yourself.\n"; got != want {
		t.Errorf("reset printed %q, want %q", got, want)
	}
	os.Remove(filepath.Join(paths.ClaudeHome(), "settings.json"))
	const note = "\nNothing reads this in settings.json: dekstop, foo\n"
	if got := printed(t, false, "config"); strings.Contains(got, "Nothing reads") {
		t.Errorf("nothing is wrong, but it says\n%s", got)
	}
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"foo": 1, "dekstop": "off"}`), 0o600)
	if got := printed(t, false, "config"); !strings.HasSuffix(got, note) {
		t.Errorf("no %q in\n%s", note, got)
	}
	for _, args := range []string{"config", "config threshold", "config threshold 80"} { // for a script it is always all of them
		var got map[string]any
		if err := json.Unmarshal([]byte(printed(t, true, strings.Fields(args)...)), &got); err != nil || len(got) != len(state.AllSettings) {
			t.Errorf("baton %s --json: %v, err %v", args, got, err)
		} else if want := map[bool]float64{true: 80, false: 95}[args == "config threshold 80"]; got["threshold"] != want {
			t.Errorf("baton %s --json: threshold %v", args, got["threshold"])
		}
	}
	for args, want := range map[string]string{
		"config treshold 80":   `no setting called "treshold"`,
		"config treshold":      `no setting called "treshold"`,
		"config threshold ten": "Pick a number from 20 to 100.",
		"config reset all":     `no setting called "reset"`,
	} {
		if err := run(strings.Fields(args), false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("baton %s: %v", args, err)
		}
	}
}

// Who edits settings.json by hand gets told what is wrong with it, and how to get out of there.
func TestConfigWithAMistakeInTheFile(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".baton")
	t.Setenv("BATON_HOME", home)
	t.Setenv("BATON_CLAUDE_HOME", filepath.Join(t.TempDir(), ".claude"))
	os.MkdirAll(home, 0o700)
	os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"desktop": "of"}`), 0o600)
	for _, args := range []string{"config", "config desktop", "config desktop off"} {
		if err := run(strings.Fields(args), false); err == nil || err.Error() != "settings.json: desktop: \"of\" is not auto, ask or off.\nFix it in "+filepath.Join(home, "settings.json")+", or run `baton config reset`." {
			t.Errorf("baton %s: %v", args, err)
		}
	}
	if got := printed(t, false, "config", "reset"); got != "Every setting is back to its default.\n" {
		t.Errorf("reset: %s", got)
	}
}

// twoAccounts has accounts a (1) and b (2) saved for both apps. Desktop is closed, and on a.
func twoAccounts(t *testing.T) (x *app.App, kc *keychain.Fake, a, b state.AccountKey) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BATON_HOME", filepath.Join(dir, ".baton"))
	t.Setenv("BATON_CLAUDE_HOME", filepath.Join(dir, ".claude"))
	t.Setenv("BATON_CLAUDE_JSON", filepath.Join(dir, ".claude.json"))
	t.Setenv("BATON_DESKTOP_DIR", filepath.Join(dir, "Claude"))
	t.Setenv("BATON_DESKTOP_LOG", filepath.Join(dir, "main.log"))
	t.Setenv("BATON_DESKTOP_PLIST", filepath.Join(dir, "Info.plist"))
	t.Setenv("USER", "tester")
	os.MkdirAll(paths.DesktopDir(), 0o700)
	os.MkdirAll(paths.ClaudeHome(), 0o700)
	signIn := func(uuid string) {
		os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(`{"lastKnownAccountUuid":"`+uuid+`","oauth:tokenCache":"enc"}`), 0o600)
		os.WriteFile(filepath.Join(paths.DesktopDir(), "Cookies"), []byte(uuid), 0o600)
	}
	st, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}
	a = state.AccountKey{AccountUUID: "aaaaaaaa-0000-0000-0000-000000000001", OrgUUID: "org-a"}
	b = state.AccountKey{AccountUUID: "bbbbbbbb-0000-0000-0000-000000000002", OrgUUID: "org-b"}
	signIn(b.AccountUUID)
	if err := desktop.Save(b.AccountUUID); err != nil {
		t.Fatal(err)
	}
	signIn(a.AccountUUID)
	oauthAccount := func(k state.AccountKey) map[string]any {
		return map[string]any{"accountUuid": k.AccountUUID, "organizationUuid": k.OrgUUID}
	}
	st.SaveAccounts([]state.Account{{Slot: 1, Key: a, HasCode: true, HasDesktop: true, OAuthAccount: oauthAccount(a)}, {Slot: 2, Key: b, HasCode: true, HasDesktop: true, OAuthAccount: oauthAccount(b)}})
	kc = keychain.NewFake()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	x = app.NewForTest(st, kc, &oauth.Client{HTTP: srv.Client(), APIBase: srv.URL, TokenURL: srv.URL})
	x.Desktop = closedDesktop{}
	return x, kc, a, b
}

const loginOf = `{"claudeAiOauth":{"accessToken":"at-%[1]s","refreshToken":"rt-%[1]s","expiresAt":4102444800000}}`

// With --now the user wants Desktop moved too, also when baton leaves it alone otherwise. That is known from the switch on:
// a tick of the menu bar app comes in between when the post-switch hook takes its time.
func TestSwitchNowIsNotedWithTheSwitch(t *testing.T) {
	for _, now := range []bool{true, false} {
		x, kc, a, b := twoAccounts(t)
		x.Store.SaveState(state.State{ActiveCode: &a, ActiveDesktop: &a})
		kc.Set("Claude Code-credentials", "tester", []byte(fmt.Sprintf(loginOf, "a")))
		kc.Set("baton", b.AccountUUID+":"+b.OrgUUID+":code", []byte(`{"accessToken":"at-b","refreshToken":"rt-b","expiresAt":4102444800000}`))
		os.WriteFile(paths.ClaudeJSON(), []byte(`{"oauthAccount":{"accountUuid":"`+a.AccountUUID+`","organizationUuid":"org-a"}}`), 0o600)
		if err := x.Configure("desktop", "off"); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(paths.Home(), "hooks"), 0o700)
		os.WriteFile(filepath.Join(paths.Home(), "hooks", "post-switch"), []byte("#!/bin/sh\ncp \"$BATON_HOME/state.json\" \"$BATON_HOME/then.json\"\n"), 0o700)
		args, want := []string{"2"}, a
		if now {
			args, want = append(args, "--now"), b
		}
		if err := switchCmd(x, args, false); err != nil {
			t.Fatal(err)
		}
		var then state.State
		if f, err := os.ReadFile(filepath.Join(paths.Home(), "then.json")); err != nil || json.Unmarshal(f, &then) != nil {
			t.Fatalf("the hook didn't run: %v", err)
		}
		if then.PendingDesktop == nil || *then.PendingDesktop != b || then.PendingAsked != now {
			t.Errorf("now %v: while the hook ran: %+v", now, then)
		}
		if cur, _ := desktop.CurrentAccountUUID(); cur != want.AccountUUID {
			t.Errorf("now %v: Desktop is on %q", now, cur)
		}
	}
}

// A bare --now finishes the waiting Desktop switch even when Claude Code is on a login baton hasn't saved, and leaves
// that login alone.
func TestBareNowOnlyMovesDesktop(t *testing.T) {
	x, kc, a, b := twoAccounts(t)
	x.Store.SaveState(state.State{ActiveCode: &b, ActiveDesktop: &a, PendingDesktop: &b, PendingSince: time.Now()})
	login := fmt.Sprintf(loginOf, "c")
	kc.Set("Claude Code-credentials", "tester", []byte(login))
	os.WriteFile(paths.ClaudeJSON(), []byte(`{"oauthAccount":{"accountUuid":"cccccccc-0000-0000-0000-000000000003","organizationUuid":"org-c"}}`), 0o600)
	if err := switchCmd(x, []string{"--now"}, false); err != nil {
		t.Fatal(err)
	}
	if cur, _ := desktop.CurrentAccountUUID(); cur != b.AccountUUID {
		t.Fatalf("Desktop is on %q", cur)
	}
	if got, _ := kc.Get("Claude Code-credentials", "tester"); string(got) != login {
		t.Fatal("Claude Code's login changed")
	}

	// logged out, Claude Code is not "already on" the account baton's state names
	kc.Delete("Claude Code-credentials", "tester")
	if err := switchCmd(x, []string{"2"}, false); err == nil || !strings.Contains(err.Error(), "isn't logged in") {
		t.Fatalf("switch while logged out: %v", err)
	}
}
