// Package doctor checks that the files, Keychain items and endpoints baton relies on look the way it expects.
// Details never carry secret values.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/sessions"
)

// Check is one line of the report. Warn marks a problem that breaks nothing: shown as "!", never a failure.
type Check struct {
	Name   string
	OK     bool
	Warn   bool
	Detail string
}

// Env is everything the checks read, so tests can point them at temp dirs and fakes.
type Env struct {
	DesktopDir, ClaudeHome string
	DesktopPlist           string // Claude Desktop's Info.plist
	KC                     keychain.Keychain
	Live                   func() (codeauth.Live, error) // Claude Code's login; nil means codeauth.ReadLive
	Client                 *oauth.Client
	Loaded                 func(label string) bool // launchd has this agent loaded
	Exe                    string                  // this baton's binary; "" skips checking the hooks point to it
	BinDirs                []string                // where the baton command is linked, for a bare `baton` off PATH
	AutoContinue           bool                    // auto-continue is on, so the `--resume` hook is expected
	SettingsErr            error                   // why baton can't read its settings.json
	UnknownSettings        []string                // the names in it that nothing reads
}

func (env Env) live() (codeauth.Live, error) {
	if env.Live != nil {
		return env.Live()
	}
	return codeauth.ReadLive(env.KC)
}

const othersWarning = "claude-swap is also switching accounts; run baton import, then turn it off"

// Run is every check, Desktop's first.
func Run(env Env) []Check {
	out := Desktop(env)
	if _, err := os.Stat(env.DesktopDir); !errors.Is(err, os.ErrNotExist) { // no Desktop, no cookie key: nothing to check
		out = append(out, cookieKey(env))
	}
	return append(out, codeLogin(env), plaintextLogin(env), sessionsDir(env), ClaudeHooks(env), accountDialog(env), usage(env), settings(env), loginItem(env), others(env))
}

func settings(env Env) Check {
	if env.SettingsErr != nil {
		return Check{Name: "Settings", Detail: env.SettingsErr.Error() + ". baton does nothing by itself until this is fixed"}
	}
	if len(env.UnknownSettings) > 0 {
		return Check{Name: "Settings", Warn: true, Detail: "nothing reads this in settings.json: " + strings.Join(env.UnknownSettings, ", ")}
	}
	return Check{Name: "Settings", OK: true}
}

// Desktop is the checks Desktop switching depends on: the daemon pauses Desktop switching while one fails.
// Only states where a switch could lose a login fail; a missing optional path or a signed-out Desktop is fine,
// and with no Desktop folder at all (Desktop not installed) there is nothing to pause.
func Desktop(env Env) []Check {
	_, err := os.ReadDir(env.DesktopDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return []Check{{Name: "Desktop folder", Warn: true, Detail: "Claude Desktop isn't installed, so baton only switches Claude Code"}}
	case err != nil:
		return []Check{{Name: "Desktop folder", Detail: "can't read " + env.DesktopDir}}
	}
	out := []Check{{Name: "Desktop folder", OK: true}, desktopVersion(env)}

	var missing []string
	for _, p := range desktop.LoginPaths() {
		if _, err := os.Lstat(filepath.Join(env.DesktopDir, p)); err != nil {
			missing = append(missing, p)
		}
	}
	c := Check{Name: "Desktop login files", OK: len(missing) == 0}
	if !c.OK {
		c.Warn, c.Detail = true, "missing "+strings.Join(missing, ", ")+" (normal if Desktop is signed out or hasn't created them yet)"
	}
	out = append(out, c)

	out = append(out, desktopConfig(env))

	c = Check{Name: "Desktop cookie format"}
	switch v, err := desktop.CookieVersion(env.DesktopDir); {
	case err != nil:
		c.Warn, c.Detail = true, "can't read the cookie database, so chat handoff may not work"
	case v != 24:
		c.Warn, c.Detail = true, fmt.Sprintf("version %d, baton knows 24; chat handoff may not work", v)
	default:
		c.OK, c.Detail = true, "version 24"
	}
	return append(out, c)
}

// DesktopVersionCheck names the check desktopVersion makes.
const DesktopVersionCheck = "Desktop version"

// desktopVersion warns about a Desktop newer than baton was tested with: baton then switches it automatically only
// while every other Desktop check passes outright.
func desktopVersion(env Env) Check {
	c := Check{Name: DesktopVersionCheck}
	switch v, err := desktop.Version(env.DesktopPlist); {
	case err != nil:
		c.Warn, c.Detail = true, "can't read Claude Desktop's version"
	case desktop.Untested(v):
		c.Warn, c.Detail = true, v+" isn't tested yet, so baton switches Desktop automatically only while the other Desktop checks all pass"
	default:
		c.OK, c.Detail = true, v
	}
	return c
}

// desktopConfig fails only when baton couldn't tell who Desktop is signed in to: a login (token cache) with no
// lastKnownAccountUuid means Desktop changed its format, and a switch would overwrite that login unsaved.
func desktopConfig(env Env) Check {
	c := Check{Name: "Desktop config"}
	uuid, signedIn, err := desktop.LoginState(env.DesktopDir)
	switch {
	case err != nil:
		c.Detail = "can't read or parse config.json"
	case uuid != "":
		c.OK = true
	case signedIn:
		c.Detail = "Desktop is signed in but config.json has no lastKnownAccountUuid; its format may have changed"
	default:
		c.OK, c.Detail = true, "signed out"
	}
	return c
}

// cookieKey only warns: nothing but chat handoff decrypts Desktop's cookies.
func cookieKey(env Env) Check {
	if _, err := env.KC.Get("Claude Safe Storage", "Claude"); err != nil {
		return Check{Name: "Desktop cookie key", Warn: true, Detail: "can't read Claude Safe Storage from the Keychain, so chat handoff won't work"}
	}
	return Check{Name: "Desktop cookie key", OK: true}
}

func codeLogin(env Env) Check {
	if err := codeauth.LoginReadable(env.KC); err != nil {
		return Check{Name: "Claude Code login", Detail: err.Error()}
	}
	if _, err := env.live(); errors.Is(err, codeauth.ErrForeignLogin) {
		return Check{Name: "Claude Code login", Warn: true, Detail: "the Keychain login and ~/.claude.json name different accounts; " +
			"baton puts ~/.claude.json right when the login is a saved account, otherwise run claude, then /login"}
	}
	return Check{Name: "Claude Code login", OK: true}
}

// plaintextLogin looks for a second Claude Code login, in the file Claude Code falls back to when it can't use the
// Keychain. baton only switches the Keychain's, so a session reading the file would stay on that account.
func plaintextLogin(env Env) Check {
	c := Check{Name: "Claude Code login file", OK: true}
	var f struct {
		OAuth struct {
			Access string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	b, err := os.ReadFile(filepath.Join(env.ClaudeHome, ".credentials.json"))
	if err != nil || json.Unmarshal(b, &f) != nil || f.OAuth.Access == "" { // it can also hold only other logins
		return c
	}
	return Check{Name: c.Name, Warn: true, Detail: "~/.claude/.credentials.json holds a login too, which baton doesn't switch; " +
		"if Claude Code stays on one account after a switch, move that file away"}
}

func sessionsDir(env Env) Check {
	c := Check{Name: "Claude Code sessions"}
	switch _, err := os.ReadDir(filepath.Join(env.ClaudeHome, "sessions")); {
	case errors.Is(err, os.ErrNotExist):
		c.Warn, c.Detail = true, "no sessions folder yet; baton can't see if a session is busy"
	case err != nil:
		c.Detail = "can't read the sessions folder"
	default:
		c.OK = true
	}
	if live, err := sessions.Live(env.ClaudeHome, sessions.PidAlive); err == nil {
		if status := sessions.CodeTabOf(live).Unknown; status != "" {
			c.OK, c.Warn = false, true
			c.Detail = fmt.Sprintf("a chat in Desktop has the status %q, which this baton doesn't know, so it counts as busy and Desktop isn't restarted", status)
		}
	}
	return c
}

// usage asks the usage endpoint with Claude Code's live token, only if it is unexpired: refreshing it here
// would rotate the refresh token Claude Code holds.
func usage(env Env) Check {
	c := Check{Name: "Usage endpoint"}
	live, err := env.live()
	switch {
	case errors.Is(err, codeauth.ErrForeignLogin):
		c.Warn, c.Detail = true, "not tested: see Claude Code login"
		return c
	case err != nil:
		c.Warn, c.Detail = true, "no Claude Code login to test with"
		return c
	case live.Creds.ExpiresAt <= time.Now().UnixMilli():
		c.Warn, c.Detail = true, "Claude Code's login has expired; open Claude Code so it refreshes, then try again"
		return c
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := env.Client.Usage(ctx, live.Creds.AccessToken); err != nil {
		_, limited := errors.AsType[oauth.RateLimitedError](err)
		c.Warn, c.Detail = limited, err.Error()
		if limited {
			c.Detail = "rate limited, retrying later"
		}
		return c
	}
	c.OK = true
	return c
}

func loginItem(env Env) Check {
	if env.Loaded("dev.baton") {
		return Check{Name: "Login item", OK: true}
	}
	return Check{Name: "Login item", Warn: true, Detail: "baton won't start at login. Run baton install."}
}

// OtherAgents are the LaunchAgents of the tools baton replaces: claude-swap's own, and the id of its app.
var OtherAgents = []string{"com.cswap.menubar", "com.claude-swap.menubar"}

func others(env Env) Check {
	if slices.ContainsFunc(OtherAgents, env.Loaded) {
		return Check{Name: "Other switchers", Warn: true, Detail: othersWarning}
	}
	return Check{Name: "Other switchers", OK: true}
}

// AccountDialogEnv set to 1 turns off the question accountDialog looks for.
const AccountDialogEnv = "CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"

// accountDialog checks whether Claude Code's "This session belongs to another account" question is turned off. Claude
// Code 2.1.339 and later stops an open session with it after every switch. Warn only: whether an account may see
// the conversation the other one started is the user's choice.
func accountDialog(env Env) Check {
	const name = AccountDialogEnv
	c := Check{Name: "Claude Code account question", Warn: true}
	var set struct {
		Env map[string]any `json:"env"`
	}
	b, err := os.ReadFile(filepath.Join(env.ClaudeHome, "settings.json"))
	if err == nil {
		err = json.Unmarshal(b, &set)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		c.Detail = "can't read ~/.claude/settings.json"
		return c
	}
	v := os.Getenv(name)
	if x, ok := set.Env[name]; ok {
		v = fmt.Sprint(x)
	}
	if v == "1" || v == "true" {
		return Check{Name: c.Name, OK: true}
	}
	c.Detail = "after a switch Claude Code stops open sessions to ask about the other account; baton config sessions on turns that off"
	return c
}

// ClaudeHooksCheck names the check ClaudeHooks makes.
const ClaudeHooksCheck = "Claude Code hooks"

// ClaudeHooks checks ~/.claude/settings.json for baton's two StopFailure hooks: `baton hook`, and
// `baton hook --resume` with asyncRewake (expected only with auto-continue on), both running this baton. Warn only:
// baton works without them.
func ClaudeHooks(env Env) Check {
	c := Check{Name: ClaudeHooksCheck, Warn: true}
	var hook, resume string
	rewake := false
	var set struct {
		Hooks struct {
			StopFailure []struct {
				Hooks []struct {
					Command     string `json:"command"`
					AsyncRewake bool   `json:"asyncRewake"`
				} `json:"hooks"`
			} `json:"StopFailure"`
		} `json:"hooks"`
		DisableAll bool `json:"disableAllHooks"`
	}
	// settings.local.json too: Claude Code merges the hooks of both
	for _, name := range []string{"settings.json", "settings.local.json"} {
		b, err := os.ReadFile(filepath.Join(env.ClaudeHome, name))
		if err == nil {
			err = json.Unmarshal(b, &set)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			c.Detail = "can't read ~/.claude/" + name
			return c
		}
		for _, m := range set.Hooks.StopFailure {
			for _, h := range m.Hooks {
				words := shellWords(h.Command)
				if len(words) == 0 || filepath.Base(words[0]) != "baton" {
					continue
				}
				switch args := words[1:]; {
				case slices.Equal(args, []string{"hook"}):
					hook = words[0]
				case slices.Equal(args, []string{"hook", "--resume"}):
					resume, rewake = words[0], h.AsyncRewake
				}
			}
		}
		set.Hooks.StopFailure = nil
	}
	switch {
	case set.DisableAll:
		c.Detail = "disableAllHooks in Claude Code's settings turns baton's hooks off too, so it learns of a limit only from the usage numbers"
	case hook == "":
		c.Detail = "no `baton hook` StopFailure hook, so baton learns of a limit only from the usage numbers; see the README"
	case resume == "" && env.AutoContinue:
		c.Detail = "auto-continue is on but there's no `baton hook --resume` StopFailure hook, so a session stopped by a limit waits for a message after a switch; see the README"
	case resume != "" && !rewake:
		c.Detail = "`baton hook --resume` needs \"asyncRewake\": true, or it can't wake the session"
	default:
		for _, p := range []string{hook, resume} {
			if p == "" {
				continue
			}
			if d := otherBaton(p, env.Exe, env.BinDirs); d != "" {
				c.Detail = d
				return c
			}
		}
		c.OK, c.Warn = true, false
	}
	return c
}

var homeVar = regexp.MustCompile(`^\$(HOME\b|\{HOME\})`)

// shellWords splits a hook's command into words the way the shell that runs it does, with ~ and $HOME filled in. It returns
// nil for one that does anything beyond starting one program.
func shellWords(cmd string) (words []string) {
	home, _ := os.UserHomeDir()
	var word []byte
	var quote byte // the one that is open
	started := false
	add := func(s string) { word, started = append(word, s...), true }
	cmd = strings.Trim(cmd, "\n")
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		next := cmd[i+1:]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == '\'':
			add(cmd[i : i+1])
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
			add("")
		case quote == 0 && (c == ' ' || c == '\t'):
			if started {
				words = append(words, string(word))
			}
			word, started = nil, false
		case c == '\\' && next != "" && (quote == 0 || strings.ContainsAny(next[:1], "$`\"\\")):
			add(next[:1])
			i++
		case c == '$':
			v := homeVar.FindString(cmd[i:])
			if v == "" || quote == 0 && strings.ContainsAny(home, " \t\n") { // it would be split there
				return nil
			}
			add(home)
			i += len(v) - 1
		case c == '~' && !started && strings.HasPrefix(next, "/"):
			add(home)
		case c == '`' || quote == 0 && strings.IndexByte(";&|<>()*?[#\n", c) >= 0:
			return nil
		default:
			add(cmd[i : i+1])
		}
	}
	if quote != 0 {
		return nil
	}
	if started {
		words = append(words, string(word))
	}
	return words
}

// otherBaton says why the hook command prog doesn't run exe, or "" when it does (or exe is unknown). A bare
// "baton" is looked up on PATH, then in binDirs: the daemon runs with launchd's PATH, which has none of them.
func otherBaton(prog, exe string, binDirs []string) string {
	if exe == "" {
		return ""
	}
	p, err := exec.LookPath(prog)
	for _, d := range binDirs {
		if err == nil || strings.Contains(prog, "/") {
			break
		}
		p, err = exec.LookPath(filepath.Join(d, prog))
	}
	if err != nil {
		return prog + " isn't found; use the full path from `which baton` in the hooks"
	}
	p, _ = filepath.EvalSymlinks(p)
	if e, _ := filepath.EvalSymlinks(exe); p != e {
		return "the hooks run " + p + ", not this baton (" + e + ")"
	}
	return ""
}
