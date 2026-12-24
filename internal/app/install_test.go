package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
)

func TestInstallWritesPlist(t *testing.T) {
	e := newEnv(t)
	calls := recordRuns(e.a, false)
	const exe = "/Applications/baton.app/Contents/MacOS/baton"
	if err := e.a.Install(exe); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.dir, "Library", "LaunchAgents", "dev.baton.plist")
	s := readFile(t, p)
	for _, want := range []string{
		"<string>dev.baton</string>",
		"<string>" + exe + "</string>\n\t\t<string>daemon</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>",
		"<key>ExitTimeOut</key>\n\t<integer>60</integer>",
		"<key>StandardOutPath</key>\n\t<string>" + filepath.Join(paths.Home(), "baton.log") + "</string>",
		"<key>StandardErrorPath</key>\n\t<string>" + filepath.Join(paths.Home(), "baton.log") + "</string>",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("plist lacks %q:\n%s", want, s)
		}
	}
	if out, err := exec.Command("/usr/bin/plutil", "-lint", p).CombinedOutput(); err != nil {
		t.Fatalf("plutil: %s", out)
	}
	if !slices.ContainsFunc(*calls, func(c []string) bool {
		return slices.Equal(c, []string{"bootstrap", "gui/" + strconv.Itoa(os.Getuid()), p})
	}) {
		t.Fatalf("not loaded: %v", *calls)
	}

	// a go run / temp build is refused and writes nothing
	os.Remove(p)
	if err := e.a.Install(filepath.Join(os.TempDir(), "go-build123", "b001", "exe", "baton")); err == nil {
		t.Fatal("temp binary accepted")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("plist written for a temp binary")
	}
}

func TestUninstallPurgeRemovesOnlyBatonData(t *testing.T) {
	e := newEnv(t)
	e.login(t, acctA, orgA, hour())
	e.desktopLogin(t, acctA)
	if _, err := e.a.Add(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := recordRuns(e.a, true)
	if err := e.a.Install("/usr/local/bin/baton"); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	if err := e.a.Uninstall(false); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.dir, "Library", "LaunchAgents", "dev.baton.plist")
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("plist left behind")
	}
	if !slices.ContainsFunc(*calls, func(c []string) bool { return c[0] == "bootout" }) {
		t.Fatalf("not booted out: %v", *calls)
	}
	if _, err := os.Stat(paths.Home()); err != nil {
		t.Fatal("plain uninstall must keep ~/.baton")
	}

	// purge refuses a folder that isn't baton's
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "keep"), nil, 0o600)
	t.Setenv("BATON_HOME", other)
	if err := e.a.Uninstall(true); err == nil {
		t.Fatal("purged a folder that isn't baton's")
	}
	if _, err := os.Stat(filepath.Join(other, "keep")); err != nil || len(e.kc.Keys()) < 2 {
		t.Fatal("refused purge still deleted something")
	}
	t.Setenv("BATON_HOME", filepath.Join(e.dir, ".baton"))

	desk := desktopFiles(t)
	if err := e.a.Uninstall(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.Home()); !os.IsNotExist(err) {
		t.Fatal("~/.baton left behind")
	}
	if ks := e.kc.Keys(); len(ks) != 1 || ks[0] != [2]string{"Claude Code-credentials", "tester"} {
		t.Fatalf("keychain after purge: %v", ks)
	}
	if desktopFiles(t) != desk {
		t.Fatal("purge touched Desktop's files")
	}
}

func TestPurgeWaitsForTheDaemon(t *testing.T) {
	e := newSwitchEnv(t)
	recordRuns(e.a, true)
	defer func(d time.Duration) { purgeWait = d }(purgeWait)
	purgeWait = 0
	keys := len(e.kc.Keys())
	unlock, ok, err := e.a.Store.TryLock("daemon.lock") // a daemon in the middle of something
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err := e.a.Uninstall(true); err == nil {
		t.Fatal("purged under a running daemon")
	}
	if _, err := os.Stat(paths.Home()); err != nil || len(e.kc.Keys()) != keys {
		t.Fatal("refused purge still deleted something")
	}

	// it finishes: the login it saves last is purged too
	purgeWait = 10 * time.Second
	go func() {
		time.Sleep(300 * time.Millisecond)
		codeauth.SaveTo(e.kc, keyB, oauth.Creds{AccessToken: "n", RefreshToken: "n", ExpiresAt: 1})
		unlock()
	}()
	if err := e.a.Uninstall(true); err != nil {
		t.Fatal(err)
	}
	if ks := e.kc.Keys(); slices.ContainsFunc(ks, func(k [2]string) bool { return k[0] == "baton" }) {
		t.Fatalf("keychain after purge: %v", ks)
	}
}

// Everything that waits for launchd to end baton must wait longer than launchd does, and launchd longer than a switch.
func TestWaitsOutlastTheExitTimeout(t *testing.T) {
	if purgeWait <= exitTimeout || exitTimeout < 2*desktop.QuitGrace {
		t.Fatalf("purge waits %v, launchd %v, Desktop's quit %v", purgeWait, exitTimeout, desktop.QuitGrace)
	}
	for _, p := range []string{"../../install.sh", "../../scripts/install.sh"} {
		m := regexp.MustCompile(`for _ in \{1\.\.(\d+)\}; do\n\t+launchctl print "\$domain/dev\.baton" [^\n]*\n\t+sleep 0\.2\n`).FindStringSubmatch(readFile(t, p))
		if m == nil {
			t.Fatalf("%s: no wait for the old baton", p)
		}
		if n, _ := strconv.Atoi(m[1]); time.Duration(n)*200*time.Millisecond <= exitTimeout {
			t.Errorf("%s waits %s times 0.2 s, less than launchd", p, m[1])
		}
	}
}

// A new daemon started while the old one is still finishing a switch would end at once and stay gone.
func TestReinstallWaitsForTheOldDaemon(t *testing.T) {
	e := newEnv(t)
	unlock, ok, err := e.a.Store.TryLock("daemon.lock")
	if err != nil || !ok {
		t.Fatal(err)
	}
	var gone atomic.Bool
	early := false
	e.a.run = func(_ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "bootout":
			go func() { time.Sleep(300 * time.Millisecond); gone.Store(true); unlock() }()
			return nil, exitCode(bootoutRunning) // told to stop, still running
		case "unload":
			t.Error("fell back to unload for an agent that is stopping")
		case "bootstrap":
			early = !gone.Load()
		}
		return nil, nil
	}
	if err := e.a.Install("/usr/local/bin/baton"); err != nil || early {
		t.Fatalf("err %v, started early %v", err, early)
	}
}

type exitCode int

func (c exitCode) Error() string { return "exit status " + strconv.Itoa(int(c)) }
func (c exitCode) ExitCode() int { return int(c) }

// An update replaces only the app, so the daemon brings an old LaunchAgent file up to date, but only its own.
func TestRefreshAgent(t *testing.T) {
	e := newEnv(t)
	const exe = "/Applications/baton.app/Contents/MacOS/baton"
	p := filepath.Join(e.dir, "Library", "LaunchAgents", "dev.baton.plist")
	if err := e.a.refreshAgent(exe); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("wrote a LaunchAgent that wasn't installed")
	}
	want, err := agentPlist(exe)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(string(want), "\t<key>ExitTimeOut</key>\n\t<integer>60</integer>\n", "", 1)
	if old == string(want) {
		t.Fatal("no ExitTimeOut to leave out")
	}
	for name, c := range map[string]struct{ have, want string }{
		"old":         {old, string(want)},
		"current":     {string(want), string(want)},
		"edited":      {strings.Replace(old, "daemon", "daemon --x", 1), strings.Replace(old, "daemon", "daemon --x", 1)},
		"another exe": {strings.Replace(old, exe, "/opt/baton", 1), strings.Replace(old, exe, "/opt/baton", 1)},
	} {
		writeAll(t, map[string]string{p: c.have})
		if err := e.a.refreshAgent(exe); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, p); got != c.want {
			t.Errorf("%s: now\n%s", name, got)
		}
	}
}
