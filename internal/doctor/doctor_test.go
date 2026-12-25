package doctor

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
)

// healthyDesktop builds a Desktop dir with every login path, a signed-in config and a v24 cookie DB.
func healthyDesktop(t *testing.T, cookieVersion string) Env {
	t.Helper()
	d := filepath.Join(t.TempDir(), "Claude")
	for _, p := range []string{"Local Storage", "Session Storage", "IndexedDB", "WebStorage"} {
		os.MkdirAll(filepath.Join(d, p), 0o700)
	}
	os.WriteFile(filepath.Join(d, "config.json"), []byte(`{"lastKnownAccountUuid":"acct-1"}`), 0o600)
	db, err := sql.Open("sqlite", filepath.Join(d, "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{`create table meta(key text primary key, value text)`, `insert into meta values('version','` + cookieVersion + `')`} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	os.WriteFile(filepath.Join(d, "Cookies-journal"), nil, 0o600) // after Close: sqlite removes its own journal
	return Env{DesktopDir: d, ClaudeHome: t.TempDir(), KC: keychain.NewFake(), Loaded: func(string) bool { return false }}
}

func find(t *testing.T, cs []Check, name string) Check {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %q check in %+v", name, cs)
	return Check{}
}

func failed(cs []Check) []string {
	var out []string
	for _, c := range cs {
		if !c.OK && !c.Warn {
			out = append(out, c.Name)
		}
	}
	return out
}

func TestDoctorFlagsMissingLoginFile(t *testing.T) {
	env := healthyDesktop(t, "24")
	if f := failed(Desktop(env)); len(f) != 0 {
		t.Fatalf("healthy Desktop failed: %v", f)
	}
	// a missing optional path is a warning, not a failure
	os.Remove(filepath.Join(env.DesktopDir, "Cookies-journal"))
	c := find(t, Desktop(env), "Desktop login files")
	if c.OK || !c.Warn || !strings.Contains(c.Detail, "Cookies-journal") {
		t.Fatalf("missing login file: %+v", c)
	}
	if f := failed(Desktop(env)); len(f) != 0 {
		t.Fatalf("missing optional path failed: %v", f)
	}
	// signed in (token cache) but no account uuid: Desktop changed format, fail
	cfg := filepath.Join(env.DesktopDir, "config.json")
	os.WriteFile(cfg, []byte(`{"oauth:tokenCacheV2":"enc"}`), 0o600)
	if c := find(t, Desktop(env), "Desktop config"); c.OK || c.Warn {
		t.Fatalf("token cache without lastKnownAccountUuid: %+v", c)
	}
	// a null token cache is no login, like Save sees it
	os.WriteFile(cfg, []byte(`{"oauth:tokenCache":null}`), 0o600)
	if c := find(t, Desktop(env), "Desktop config"); !c.OK || c.Detail != "signed out" {
		t.Fatalf("null token cache: %+v", c)
	}
	os.WriteFile(cfg, []byte(`{"oauth:tok`), 0o600)
	if c := find(t, Desktop(env), "Desktop config"); c.OK || c.Warn {
		t.Fatalf("unparseable config: %+v", c)
	}
}

func TestDoctorSignedOutOrMissingDesktopDoesNotFail(t *testing.T) {
	// what baton's own fresh Restore leaves: other config keys only, no login paths
	env := healthyDesktop(t, "24")
	for _, p := range []string{"Cookies", "Cookies-journal", "Local Storage", "Session Storage", "IndexedDB", "WebStorage"} {
		os.RemoveAll(filepath.Join(env.DesktopDir, p))
	}
	os.WriteFile(filepath.Join(env.DesktopDir, "config.json"), []byte(`{"darkMode":"dark"}`), 0o600)
	if f := failed(Desktop(env)); len(f) != 0 {
		t.Fatalf("signed-out Desktop failed: %v", f)
	}
	if c := find(t, Desktop(env), "Desktop config"); !c.OK || c.Detail != "signed out" {
		t.Fatalf("config: %+v", c)
	}
	os.Remove(filepath.Join(env.DesktopDir, "config.json"))
	if f := failed(Desktop(env)); len(f) != 0 {
		t.Fatalf("no config.json failed: %v", f)
	}
	// not installed: a warning, nothing to pause
	env.DesktopDir = filepath.Join(t.TempDir(), "nope")
	if cs := Desktop(env); len(cs) != 1 || !cs[0].Warn {
		t.Fatalf("no Desktop folder: %+v", cs)
	}
	// unreadable folder fails
	env = healthyDesktop(t, "24")
	os.Chmod(env.DesktopDir, 0)
	t.Cleanup(func() { os.Chmod(env.DesktopDir, 0o700) })
	if f := failed(Desktop(env)); len(f) != 1 || f[0] != "Desktop folder" {
		t.Fatalf("unreadable folder: %v", f)
	}
}

// Without Claude Desktop there is no cookie key either: that must not fail a healthy Claude Code setup.
func TestDoctorCookieKeyNeverFails(t *testing.T) {
	env := healthyDesktop(t, "24")
	if c := find(t, Run(env), "Desktop cookie key"); c.OK || !c.Warn || !strings.Contains(c.Detail, "chat handoff") {
		t.Fatalf("no key: %+v", c)
	}
	env.KC.Set("Claude Safe Storage", "Claude", []byte("x"))
	if c := find(t, Run(env), "Desktop cookie key"); !c.OK {
		t.Fatalf("key: %+v", c)
	}
	env.DesktopDir = filepath.Join(t.TempDir(), "nope")
	for _, c := range Run(env) {
		if strings.HasPrefix(c.Name, "Desktop") && !c.OK && !c.Warn || c.Name == "Desktop cookie key" {
			t.Fatalf("no Desktop: %+v", c)
		}
	}
}

func TestDoctorFlagsUnknownCookieVersion(t *testing.T) {
	c := find(t, Desktop(healthyDesktop(t, "24")), "Desktop cookie format")
	if !c.OK {
		t.Fatalf("v24: %+v", c)
	}
	env := healthyDesktop(t, "23")
	c = find(t, Desktop(env), "Desktop cookie format")
	if c.OK || !c.Warn || !strings.Contains(c.Detail, "23") {
		t.Fatalf("v23 should warn: %+v", c)
	}
	if f := failed(Desktop(env)); len(f) != 0 {
		t.Fatalf("a warning must not fail: %v", f)
	}
}

func TestDoctorWarnsAboutOtherSwitchersAndHidesSecrets(t *testing.T) {
	env := healthyDesktop(t, "24")
	env.Loaded = func(l string) bool { return l == "com.claude-swap.menubar" }
	env.KC.Set("Claude Safe Storage", "Claude", []byte("safe-storage-secret"))
	env.KC.Set("Claude Code-credentials", os.Getenv("USER"), []byte(`{"claudeAiOauth":{"accessToken":"at-secret","refreshToken":"rt-secret"}}`))
	t.Setenv("BATON_CLAUDE_JSON", filepath.Join(t.TempDir(), "missing.json"))
	cs := Run(env)
	c := find(t, cs, "Other switchers")
	if c.OK || !c.Warn || c.Detail != "claude-swap is also switching accounts; run baton import, then turn it off" {
		t.Fatalf("other switchers: %+v", c)
	}
	if c := find(t, cs, "Desktop cookie key"); !c.OK {
		t.Fatalf("cookie key: %+v", c)
	}
	if c := find(t, cs, "Claude Code login"); !c.OK {
		t.Fatalf("code login: %+v", c)
	}
	if c := find(t, cs, "Login item"); c.OK || !c.Warn {
		t.Fatalf("login item: %+v", c)
	}
	for _, c := range cs {
		if strings.Contains(c.Detail, "secret") {
			t.Fatalf("detail leaks a secret: %+v", c)
		}
	}
}

// claude-swap's own agent is com.cswap.menubar; com.claude-swap.menubar is the id of its app, used for hand-made ones.
func TestDoctorKnowsClaudeSwapsAgents(t *testing.T) {
	env := healthyDesktop(t, "24")
	for l, warn := range map[string]bool{"com.cswap.menubar": true, "com.claude-swap.menubar": true, "com.example.other": false} {
		env.Loaded = func(x string) bool { return x == l }
		if c := find(t, Run(env), "Other switchers"); c.Warn != warn {
			t.Errorf("%s: %+v", l, c)
		}
	}
}

func TestDoctorUsageRateLimitedIsWarning(t *testing.T) {
	env := healthyDesktop(t, "24")
	cj := filepath.Join(t.TempDir(), ".claude.json")
	os.WriteFile(cj, []byte(`{"oauthAccount":{"accountUuid":"a","organizationUuid":"o"}}`), 0o600)
	t.Setenv("BATON_CLAUDE_JSON", cj)
	t.Setenv("BATON_HOME", t.TempDir()) // ReadLive looks up saved accounts there
	exp := strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)
	env.KC.Set("Claude Code-credentials", os.Getenv("USER"), []byte(`{"claudeAiOauth":{"accessToken":"at","refreshToken":"rt","expiresAt":`+exp+`}}`))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
	defer s.Close()
	env.Client = &oauth.Client{HTTP: s.Client(), APIBase: s.URL}
	if c := usage(env); c.OK || !c.Warn || c.Detail != "rate limited, retrying later" {
		t.Fatalf("usage check: %+v", c)
	}
}

func TestDoctorDesktopVersion(t *testing.T) {
	env := healthyDesktop(t, "24")
	env.DesktopPlist = filepath.Join(t.TempDir(), "Info.plist")
	plist := func(v string) {
		os.WriteFile(env.DesktopPlist, []byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>`+
			`<key>CFBundleShortVersionString</key><string>`+v+`</string></dict></plist>`), 0o600)
	}
	plist(fmt.Sprintf("%d.35363.1", desktop.TestedMajor))
	if c := find(t, Desktop(env), "Desktop version"); !c.OK || c.Warn {
		t.Fatalf("tested version: %+v", c)
	}
	plist("999.0.0")
	c := find(t, Desktop(env), "Desktop version")
	if c.OK || !c.Warn || !strings.Contains(c.Detail, "999.0.0 isn't tested yet") {
		t.Fatalf("newer version: %+v", c)
	}
	if f := failed(Desktop(env)); len(f) != 0 {
		t.Fatalf("a newer Desktop must only warn: %v", f)
	}
}

// A Keychain login and ~/.claude.json that name different accounts is named as such, not as "no login".
func TestDoctorNamesALoginMismatch(t *testing.T) {
	env := healthyDesktop(t, "24")
	cj := filepath.Join(t.TempDir(), ".claude.json")
	os.WriteFile(cj, []byte(`{"oauthAccount":{"accountUuid":"a","organizationUuid":"o"}}`), 0o600)
	t.Setenv("BATON_CLAUDE_JSON", cj)
	t.Setenv("BATON_HOME", t.TempDir()) // ReadLive looks up saved accounts there
	env.KC.Set("Claude Code-credentials", os.Getenv("USER"), []byte(`{"claudeAiOauth":{"accessToken":"at","refreshToken":"rt","expiresAt":1,"accountUuid":"b"}}`))
	if c := codeLogin(env); c.OK || !c.Warn || !strings.Contains(c.Detail, "different accounts") {
		t.Fatalf("login check: %+v", c)
	}
	if c := usage(env); c.OK || c.Detail != "not tested: see Claude Code login" {
		t.Fatalf("usage check: %+v", c)
	}
}

func TestAccountDialog(t *testing.T) {
	const name = "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"
	for _, c := range []struct {
		settings, env string
		ok            bool
	}{
		{"", "", false},
		{"", "1", true},
		{`{"env":{"` + name + `":"1"}}`, "", true},
		{`{"env":{"` + name + `":"0"}}`, "1", false},
		{`{"env":{"OTHER":"1"}}`, "", false},
		{`{not json`, "1", false},
	} {
		env := Env{ClaudeHome: t.TempDir()}
		t.Setenv(name, c.env)
		if c.settings != "" {
			os.WriteFile(filepath.Join(env.ClaudeHome, "settings.json"), []byte(c.settings), 0o600)
		}
		if got := accountDialog(env); got.OK != c.ok || got.Warn == c.ok {
			t.Errorf("%q, env %q: %+v", c.settings, c.env, got)
		}
	}
}

func TestClaudeHooks(t *testing.T) {
	env := Env{ClaudeHome: t.TempDir()}
	write := func(hooks string) {
		os.WriteFile(filepath.Join(env.ClaudeHome, "settings.json"), []byte(`{"hooks":{"StopFailure":[{"matcher":"rate_limit","hooks":[`+hooks+`]}]}}`), 0o600)
	}
	const hook = `{"type":"command","command":"baton hook"}`
	// auto-continue is opt-in: off, the `--resume` hook isn't needed
	write(hook)
	if c := ClaudeHooks(env); !c.OK {
		t.Fatalf("auto-continue off, no --resume hook: %+v", c)
	}
	env.AutoContinue = true
	for _, tc := range []struct{ hooks, detail string }{
		{"", "no `baton hook`"},
		{hook, "auto-continue is on but there's no `baton hook --resume`"},
		{hook + `,{"type":"command","command":"baton hook --resume"}`, "asyncRewake"},
		{hook + `,{"type":"command","command":"/opt/x/baton hook --resume","asyncRewake":true,"timeout":300}`, ""},
	} {
		write(tc.hooks)
		c := ClaudeHooks(env)
		if tc.detail == "" {
			if !c.OK || c.Warn {
				t.Fatalf("%s: %+v", tc.hooks, c)
			}
		} else if !c.Warn || !strings.Contains(c.Detail, tc.detail) {
			t.Fatalf("%s: %+v, want a warning about %s", tc.hooks, c, tc.detail)
		}
	}
	// a hook that runs another baton binary
	other := filepath.Join(t.TempDir(), "baton")
	os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755)
	write(`{"type":"command","command":"` + other + ` hook"},{"type":"command","command":"` + other + ` hook --resume","asyncRewake":true}`)
	env.Exe = os.Args[0]
	if c := ClaudeHooks(env); !c.Warn || !strings.Contains(c.Detail, "not this baton") {
		t.Fatalf("%+v", c)
	}
	env.Exe = other
	if c := ClaudeHooks(env); !c.OK {
		t.Fatalf("%+v", c)
	}
	// a bare `baton` off PATH is found in the link dirs, as the daemon under launchd needs
	t.Setenv("PATH", "/usr/bin:/bin")
	write(`{"type":"command","command":"baton hook"},{"type":"command","command":"baton hook --resume","asyncRewake":true}`)
	env.BinDirs = []string{filepath.Dir(other)}
	if c := ClaudeHooks(env); !c.OK {
		t.Fatalf("bare baton in a link dir: %+v", c)
	}
	// quoted paths with spaces, kept in settings.local.json
	spaced := filepath.Join(t.TempDir(), "My Tools")
	os.MkdirAll(spaced, 0o755)
	os.Symlink(other, filepath.Join(spaced, "baton"))
	os.Remove(filepath.Join(env.ClaudeHome, "settings.json"))
	q := `\"` + filepath.Join(spaced, "baton") + `\"`
	os.WriteFile(filepath.Join(env.ClaudeHome, "settings.local.json"), []byte(`{"hooks":{"StopFailure":[{"hooks":[{"type":"command","command":"`+q+` hook"},{"type":"command","command":"`+q+` hook --resume","asyncRewake":true}]}]}}`), 0o600)
	if c := ClaudeHooks(env); !c.OK {
		t.Fatalf("quoted path in settings.local.json: %+v", c)
	}
	// the shell that runs the hooks knows where home is
	t.Setenv("HOME", filepath.Dir(other))
	for _, prog := range []string{"~/baton", "$HOME/baton", `\"$HOME/baton\"`, "${HOME}/baton"} {
		write(`{"type":"command","command":"` + prog + ` hook"},{"type":"command","command":"` + prog + ` hook --resume","asyncRewake":true}`)
		os.Remove(filepath.Join(env.ClaudeHome, "settings.local.json"))
		if c := ClaudeHooks(env); !c.OK {
			t.Errorf("%s: %+v", prog, c)
		}
	}
	// Claude Code runs none of them then. What stands in settings.local.json counts for more
	for local, ok := range map[string]bool{`{}`: false, `{"disableAllHooks":false}`: true} {
		b, _ := os.ReadFile(filepath.Join(env.ClaudeHome, "settings.json"))
		os.WriteFile(filepath.Join(env.ClaudeHome, "settings.json"), []byte(strings.Replace(string(b), `{`, `{"disableAllHooks":true,`, 1)), 0o600)
		os.WriteFile(filepath.Join(env.ClaudeHome, "settings.local.json"), []byte(local), 0o600)
		if c := ClaudeHooks(env); c.OK != ok || c.Warn == ok || !ok && !strings.Contains(c.Detail, "disableAllHooks") {
			t.Errorf("local %s: %+v", local, c)
		}
		os.WriteFile(filepath.Join(env.ClaudeHome, "settings.json"), b, 0o600)
	}
}

func TestPlaintextLogin(t *testing.T) {
	for body, ok := range map[string]bool{"": true, `{"mcpOAuth":{}}`: true, `{"claudeAiOauth":{"accessToken":"secret"}}`: false} {
		env := Env{ClaudeHome: t.TempDir()}
		if body != "" {
			os.WriteFile(filepath.Join(env.ClaudeHome, ".credentials.json"), []byte(body), 0o600)
		}
		if c := plaintextLogin(env); c.OK != ok || c.Warn == ok || strings.Contains(c.Detail, "secret") {
			t.Errorf("%q: %+v", body, c)
		}
	}
}

// Desktop waits while a chat has a status baton doesn't know, and nothing else would say why it never switches.
func TestDoctorNamesAnUnknownSessionStatus(t *testing.T) {
	env := healthyDesktop(t, "24")
	dir := filepath.Join(env.ClaudeHome, "sessions")
	os.MkdirAll(dir, 0o700)
	chat := func(app, status string) {
		body := fmt.Sprintf(`{"pid":%d,"entrypoint":%q,"status":%q}`, os.Getpid(), app, status)
		if err := os.WriteFile(filepath.Join(dir, "1.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range [][2]string{{"claude-desktop", "idle"}, {"claude-desktop", "waiting"}, {"cli", "compacting"}} {
		chat(c[0], c[1])
		if got := sessionsDir(env); !got.OK || got.Warn {
			t.Errorf("%v: %+v", c, got)
		}
	}
	chat("claude-desktop", "compacting")
	if got := sessionsDir(env); got.OK || !got.Warn || got.Detail != `a chat in Desktop has the status "compacting", which this baton doesn't know, so it counts as busy and Desktop isn't restarted` {
		t.Fatalf("%+v", got)
	}
}

// The doctor calls a hook fine when the shell would run it, and only then.
func TestClaudeHooksReadLikeTheShell(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	exe := filepath.Join(home, "baton")
	os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755)
	for _, dir := range []string{"my bin", "söz"} {
		os.MkdirAll(filepath.Join(home, dir), 0o700)
		os.Symlink(exe, filepath.Join(home, dir, "baton"))
	}
	env := Env{ClaudeHome: t.TempDir(), Exe: exe}
	for prog, runs := range map[string]bool{
		`"$HOME"/baton`: true, `"${HOME}/baton"`: true, `$HOME/"my bin"/baton`: true, `$HOME/'my bin/baton'`: true, `$HOME/my\ bin/baton`: true,
		`"$HOME/my bin"/baton`: true, ` $HOME/baton `: true, `$HOME/'söz'/baton`: true, `$HOME/söz/baton`: true,
		`'$HOME/baton'`: false, `"~/baton"`: false, `$HOME/my bin/baton`: false, `"$HOME/my\ bin/baton"`: false, `"$HOME/baton`: false,
		`$HOMES/baton`: false, `$OTHER/baton`: false,
	} {
		b, _ := json.Marshal(prog + " hook")
		os.WriteFile(filepath.Join(env.ClaudeHome, "settings.json"), []byte(`{"hooks":{"StopFailure":[{"hooks":[{"type":"command","command":`+string(b)+`}]}]}}`), 0o600)
		if c := ClaudeHooks(env); c.OK != runs {
			t.Errorf("%s: %+v", prog, c)
		}
		if out, _ := exec.Command("/bin/sh", "-c", "command -v "+prog).Output(); strings.HasPrefix(string(out), home+"/") != runs {
			t.Errorf("%s: the shell finds %q", prog, out)
		}
	}
	for cmd, want := range map[string][]string{"baton hook\n": {"baton", "hook"}, "baton hook\r\n": {"baton", "hook\r"}} {
		if w := shellWords(cmd); !slices.Equal(w, want) {
			t.Errorf("%q: %q, want %q", cmd, w, want)
		}
	}
	for cmd, runs := range map[string]bool{`"$HOME/baton" hook --resume`: true, `"$HOME/baton" 'hook --resume'`: false} { // one argument, which baton doesn't know
		b, _ := json.Marshal(cmd)
		os.WriteFile(filepath.Join(env.ClaudeHome, "settings.json"), []byte(`{"hooks":{"StopFailure":[{"hooks":[{"command":"\"$HOME/baton\" hook"},{"command":`+string(b)+`,"asyncRewake":true}]}]}}`), 0o600)
		env.AutoContinue = true
		if c := ClaudeHooks(env); c.OK != runs {
			t.Errorf("%s: %+v", cmd, c)
		}
	}
	// the shell splits what it fills in without quotes
	t.Setenv("HOME", filepath.Join(home, "my bin"))
	for cmd, want := range map[string][]string{`$HOME/baton hook`: nil, `"$HOME/baton" hook`: {home + "/my bin/baton", "hook"}, `~/baton hook`: {home + "/my bin/baton", "hook"}} {
		if w := shellWords(cmd); !slices.Equal(w, want) {
			t.Errorf("%q: %q, want %q", cmd, w, want)
		}
	}
	// more than one program, or a mistake: baton doesn't guess what comes of it
	for _, cmd := range []string{`true; $HOME/baton hook`, `$(which baton) hook`, "`which baton` hook", `$HOME/baton hook &`, `$HOME/baton hook | cat`, `$HOME/baton "hook`} {
		if w := shellWords(cmd); w != nil {
			t.Errorf("%s: %q", cmd, w)
		}
	}
}
