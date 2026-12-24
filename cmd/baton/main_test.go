package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/app"
	"github.com/DogukanK/baton/internal/desktop"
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

// A bare --now finishes the waiting Desktop switch even when Claude Code is on a login baton hasn't saved, and leaves
// that login alone.
func TestBareNowOnlyMovesDesktop(t *testing.T) {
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
	a := state.AccountKey{AccountUUID: "aaaaaaaa-0000-0000-0000-000000000001", OrgUUID: "org-a"}
	b := state.AccountKey{AccountUUID: "bbbbbbbb-0000-0000-0000-000000000002", OrgUUID: "org-b"}
	signIn(b.AccountUUID)
	if err := desktop.Save(b.AccountUUID); err != nil {
		t.Fatal(err)
	}
	signIn(a.AccountUUID)
	st.SaveAccounts([]state.Account{{Slot: 1, Key: a, HasCode: true, HasDesktop: true}, {Slot: 2, Key: b, HasCode: true, HasDesktop: true}})
	st.SaveState(state.State{ActiveCode: &b, ActiveDesktop: &a, PendingDesktop: &b, PendingSince: time.Now()})
	kc := keychain.NewFake()
	login := `{"claudeAiOauth":{"accessToken":"at-c","refreshToken":"rt-c","expiresAt":4102444800000}}`
	kc.Set("Claude Code-credentials", "tester", []byte(login))
	os.WriteFile(paths.ClaudeJSON(), []byte(`{"oauthAccount":{"accountUuid":"cccccccc-0000-0000-0000-000000000003","organizationUuid":"org-c"}}`), 0o600)

	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	x := app.NewForTest(st, kc, &oauth.Client{HTTP: srv.Client(), APIBase: srv.URL, TokenURL: srv.URL})
	x.Desktop = closedDesktop{}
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
