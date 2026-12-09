package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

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
