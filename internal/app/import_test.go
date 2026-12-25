package app

import (
	"bytes"
	"context"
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
	"github.com/DogukanK/baton/internal/state"
)

// recordRuns records launchctl calls (never running them) and runs anything else for real (the fake cswap).
func recordRuns(a *App, loaded bool) *[][]string {
	var calls [][]string
	a.run = func(name string, args ...string) ([]byte, error) {
		if strings.HasSuffix(name, "launchctl") {
			calls = append(calls, args)
			if args[0] == "print" && !loaded {
				return nil, &exec.ExitError{}
			}
			return nil, nil
		}
		return exec.Command(name, args...).Output()
	}
	return &calls
}

func writeAll(t *testing.T, files map[string]string) {
	t.Helper()
	for p, s := range files {
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportFindsDesktopAndStopsClaudeSwapAgent(t *testing.T) {
	for _, label := range []string{"com.cswap.menubar", "com.claude-swap.menubar"} {
		t.Run(label, func(t *testing.T) { importStopsAgent(t, label) })
	}
}

func importStopsAgent(t *testing.T, label string) {
	e := newEnv(t)
	t.Setenv("PATH", "/bin:/usr/bin") // no cswap
	calls := recordRuns(e.a, true)
	e.a.Store.SaveAccounts([]state.Account{
		{Slot: 1, Key: keyA, Email: "a@x.com", HasCode: true},
		{Slot: 2, Key: keyB, Email: "b@x.com", HasCode: true},
	})
	e.desktopLogin(t, acctA) // Desktop is on A right now
	snapB, _ := desktop.SnapshotDir(acctB)
	writeAll(t, map[string]string{
		filepath.Join(snapB, "Cookies"):                                 "cookies-b",
		filepath.Join(snapB, "account-uuid"):                            acctB,
		filepath.Join(e.dir, "Library", "LaunchAgents", label+".plist"): "<plist/>",
	})
	var out bytes.Buffer
	if err := e.a.Import(context.Background(), &out, false); err != nil {
		t.Fatal(err)
	}
	accts, _ := e.a.Store.Accounts()
	if accts[0].HasDesktop || accts[1].HasDesktop { // B's saved login may be the one Desktop came up at its login page with
		t.Fatalf("a saved Desktop login counts as working: %+v", accts)
	}
	if st, _ := e.a.Store.State(); st.ActiveDesktop == nil || *st.ActiveDesktop != keyA {
		t.Fatalf("ActiveDesktop = %+v, want Desktop's current account", st.ActiveDesktop)
	}
	plist := filepath.Join(e.dir, "Library", "LaunchAgents", label+".plist")
	if !strings.Contains(out.String(), "launchctl unload -w "+plist) {
		t.Fatalf("stop commands: %s", out.String())
	}
	if len(*calls) != 0 {
		t.Fatalf("launchctl ran without --disable-others: %v", *calls)
	}

	// --disable-others turns the agent off for good (disable survives login), then stops it
	out.Reset()
	if err := e.a.Import(context.Background(), &out, true); err != nil {
		t.Fatal(err)
	}
	uid := strconv.Itoa(os.Getuid())
	l := "gui/" + uid + "/" + label
	want := [][]string{{"disable", l}, {"print", l}, {"bootout", l}}
	if !slices.EqualFunc(*calls, want, slices.Equal) {
		t.Fatalf("launchctl calls = %v", *calls)
	}
	if _, err := os.Stat(plist); err != nil {
		t.Fatal("their plist must never be deleted")
	}
}

// fileKC serves Claude Code's live credential from a file the fake cswap rewrites; everything else is in memory.
type fileKC struct {
	*keychain.Fake
	blob string
}

func (k fileKC) Get(service, account string) ([]byte, error) {
	if service == "Claude Code-credentials" {
		return os.ReadFile(k.blob)
	}
	return k.Fake.Get(service, account)
}

const fakeCswap = `#!/bin/sh
d="$(dirname "$0")"
case "$1" in
list) cat "$d/list.json" ;;
switch) echo "$2" >> "$d/switches"; cp "$d/blob$2.json" "$d/blob.json"; cp "$d/cj$2.json" "$BATON_CLAUDE_JSON" ;;
*) exit 2 ;;
esac
`

// fakeCswapEnv installs the fake cswap in ~/.local/bin with accounts 1 (A), 2 (B) and 3 (C, expired), Claude
// Code live on account 2, and list as its `cswap list --json` output.
func fakeCswapEnv(t *testing.T, e *env, list string) (bin string) {
	t.Helper()
	t.Setenv("PATH", "/bin:/usr/bin")
	recordRuns(e.a, false)
	bin = filepath.Join(e.dir, ".local", "bin")
	e.a.KC = fileKC{e.kc, filepath.Join(bin, "blob.json")}
	files := map[string]string{filepath.Join(bin, "list.json"): list}
	accts := map[int]struct {
		uuid, org string
		exp       time.Time
	}{1: {acctA, orgA, hour()}, 2: {acctB, orgB, hour()}, 3: {"cccccccc-0000-0000-0000-000000000003", "org-c", time.Now().Add(-time.Hour)}}
	for n, x := range accts {
		s := strconv.Itoa(n)
		files[filepath.Join(bin, "blob"+s+".json")] = `{"claudeAiOauth":{"accessToken":"at-` + s + `","refreshToken":"rt-` + s +
			`","expiresAt":` + strconv.FormatInt(x.exp.UnixMilli(), 10) + `}}`
		files[filepath.Join(bin, "cj"+s+".json")] = `{"oauthAccount":{"accountUuid":"` + x.uuid + `","organizationUuid":"` + x.org + `"}}`
	}
	files[filepath.Join(bin, "blob.json")] = files[filepath.Join(bin, "blob2.json")]
	files[filepath.Join(e.dir, ".claude.json")] = files[filepath.Join(bin, "cj2.json")]
	writeAll(t, files)
	os.WriteFile(filepath.Join(bin, "cswap"), []byte(fakeCswap), 0o700)
	return bin
}

const cswapList3 = `{"schemaVersion":1,"activeAccountNumber":2,"accounts":[` +
	`{"number":1,"email":"a@x.com","alias":"work"},{"number":2,"email":"bob@x.com","alias":"home"},{"number":3,"email":"carol@x.com","alias":""}]}`

func TestImportViaCswapRestoresActiveAccount(t *testing.T) {
	e := newEnv(t)
	bin := fakeCswapEnv(t, e, cswapList3)
	// A is already in baton with a fresher login than claude-swap's copy: it must survive the import
	e.a.Store.SaveAccounts([]state.Account{{Slot: 1, Key: keyA, Email: "a@x.com", HasCode: true}})
	fresher := `{"accessToken":"at-baton","refreshToken":"rt-baton","expiresAt":` + strconv.FormatInt(time.Now().Add(3*time.Hour).UnixMilli(), 10) + `}`
	e.kc.Set("baton", acctA+":"+orgA+":code", []byte(fresher))

	var out bytes.Buffer
	if err := e.a.Import(context.Background(), &out, false); err != nil {
		t.Fatal(err)
	}
	if s := readFile(t, filepath.Join(bin, "switches")); s != "1\n2\n3\n2\n" {
		t.Fatalf("cswap switches = %q (must end back on 2)", s)
	}
	if b, _ := e.kc.Get("baton", acctA+":"+orgA+":code"); string(b) != fresher {
		t.Fatalf("baton's fresher login was overwritten: %s", b)
	}
	got, _ := e.a.Store.Accounts()
	if len(got) != 2 || got[0].Key != keyA || got[1].Key != keyB {
		t.Fatalf("accounts = %+v", got)
	}
	if got[0].Alias != "work" || got[1].Alias != "home" {
		t.Fatalf("aliases not carried over: %q %q", got[0].Alias, got[1].Alias)
	}
	if st, _ := e.a.Store.State(); st.ActiveCode == nil || *st.ActiveCode != keyB {
		t.Fatalf("ActiveCode = %+v, want the restored account", st.ActiveCode)
	}
	o := out.String()
	for _, want := range []string{"1  work  already in baton", "2  home  ok", "-  carol  skipped", "open Claude Code once on that account, then run baton add"} {
		if !strings.Contains(o, want) {
			t.Errorf("output lacks %q:\n%s", want, o)
		}
	}
	if strings.Contains(o, "at-") || strings.Contains(o, "rt-") {
		t.Fatalf("output leaks tokens:\n%s", o)
	}

	// interrupted before the first account: nothing imported, claude-swap still put back
	os.Remove(filepath.Join(bin, "switches"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.a.Import(ctx, &out, false)
	if s := readFile(t, filepath.Join(bin, "switches")); s != "2\n" {
		t.Fatalf("after interrupt, switches = %q", s)
	}
}

func TestImportRefusesWithoutActiveAccountOrWhileDaemonRuns(t *testing.T) {
	e := newEnv(t)
	bin := fakeCswapEnv(t, e, `{"schemaVersion":1,"accounts":[{"number":1,"email":"a@x.com"}]}`)
	err := e.a.Import(context.Background(), &bytes.Buffer{}, false)
	if err == nil || !strings.Contains(err.Error(), "doesn't report an active account") {
		t.Fatalf("missing activeAccountNumber: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "switches")); !os.IsNotExist(err) {
		t.Fatal("switched without a known active account")
	}

	os.WriteFile(filepath.Join(bin, "list.json"), []byte(cswapList3), 0o600)
	unlock, _, _ := e.a.Store.TryLock("daemon.lock")
	defer unlock()
	err = e.a.Import(context.Background(), &bytes.Buffer{}, false)
	if err == nil || err.Error() != "Quit baton from the menu bar first, then run baton import." {
		t.Fatalf("daemon running: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bin, "switches")); !os.IsNotExist(err) {
		t.Fatal("switched while the daemon runs")
	}
}

func TestImportedText(t *testing.T) {
	if got := importedText(2, 2, true); got != "Imported 2 of 2 accounts from claude-swap and turned off its menu bar app." {
		t.Fatal(got)
	}
}

func TestImportFromMenuRunsWhileDaemonHoldsLock(t *testing.T) {
	e := newEnv(t)
	t.Setenv("PATH", "/bin:/usr/bin")
	if e.a.CanImport() {
		t.Fatal("CanImport without cswap")
	}
	bin := fakeCswapEnv(t, e, cswapList3)
	if !e.a.CanImport() {
		t.Fatal("CanImport with cswap in ~/.local/bin")
	}
	var notes []string
	e.a.Notify = func(s string) { wantTurkish(t, s); notes = append(notes, s) }
	unlock, _, _ := e.a.Store.TryLock("daemon.lock") // the daemon
	defer unlock()
	if err := e.a.ImportFromMenu(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := readFile(t, filepath.Join(bin, "switches")); s != "1\n2\n3\n2\n" {
		t.Fatalf("cswap switches = %q", s)
	}
	if got, _ := e.a.Store.Accounts(); len(got) != 2 {
		t.Fatalf("accounts = %+v", got)
	}
	if len(notes) != 1 || notes[0] != "Imported 2 of 3 accounts from claude-swap. To see what was skipped, quit baton and run baton import." {
		t.Fatalf("notes = %q", notes)
	}
}
