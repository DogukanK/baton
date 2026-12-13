// Package doctor checks that the files, Keychain items and endpoints baton relies on look the way it expects.
// Details never carry secret values.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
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
	Client                 *oauth.Client
	Loaded                 func(label string) bool // launchd has this agent loaded
}

const othersWarning = "claude-swap is also switching accounts; run baton import, then turn it off"

// Run is every check, Desktop's first.
func Run(env Env) []Check {
	return append(Desktop(env), cookieKey(env), codeLogin(env), sessionsDir(env), usage(env), loginItem(env), others(env))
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

func cookieKey(env Env) Check {
	if _, err := env.KC.Get("Claude Safe Storage", "Claude"); err != nil {
		return Check{Name: "Desktop cookie key", Detail: "can't read Claude Safe Storage from the Keychain"}
	}
	return Check{Name: "Desktop cookie key", OK: true}
}

func codeLogin(env Env) Check {
	if err := codeauth.LoginReadable(env.KC); err != nil {
		return Check{Name: "Claude Code login", Detail: err.Error()}
	}
	if _, err := codeauth.ReadLive(env.KC); errors.Is(err, codeauth.ErrForeignLogin) {
		return Check{Name: "Claude Code login", Warn: true, Detail: "the Keychain login and ~/.claude.json name different accounts; " +
			"baton puts ~/.claude.json right when the login is a saved account, otherwise run claude, then /login"}
	}
	return Check{Name: "Claude Code login", OK: true}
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
	return c
}

// usage asks the usage endpoint with Claude Code's live token, only if it is unexpired: refreshing it here
// would rotate the refresh token Claude Code holds.
func usage(env Env) Check {
	c := Check{Name: "Usage endpoint"}
	live, err := codeauth.ReadLive(env.KC)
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

func others(env Env) Check {
	if env.Loaded("com.claude-swap.menubar") {
		return Check{Name: "Other switchers", Warn: true, Detail: othersWarning}
	}
	return Check{Name: "Other switchers", OK: true}
}
