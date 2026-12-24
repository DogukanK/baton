package app

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

func TestSemverAndNewer(t *testing.T) {
	cases := []struct {
		v, cur string
		want   bool
	}{
		{"v1.3.0", "v1.2.9", true},
		{"v1.10.0", "v1.9.0", true},
		{"v1.2.3", "v1.2.3", false},
		{"v1.2.0", "v1.2.3", false},
		{"v2.0.0", "dev", false},
		{"v2.0.0", "v1.2.3-4-gabcdef", false},
		{"v2.0.0", "v1.2.3-dirty", false},
		{"v+2.0.0", "v1.0.0", false},
		{"", "v1.0.0", false},
		{"2.0.0", "v1.0.0", true},
	}
	for _, c := range cases {
		if got := newer(c.v, c.cur); got != c.want {
			t.Errorf("newer(%q, %q) = %v", c.v, c.cur, got)
		}
	}
}

type updateEnv struct {
	*env
	notes    []string
	mu       sync.Mutex
	hosts    []string // Host of every request the fake GitHub saw
	tag      string
	body     string // release notes, already JSON-escaped
	redirect string // where github.com sends the download
	zip      []byte
	minOS    string // the release's LSMinimumSystemVersion; "" leaves it out
	macOS    string // sw_vers -productVersion
	team     string // TeamIdentifier codesign reports
	spctl    string // spctl's output
	launch   [][]string
	app      string // the installed app
	ctx      context.Context
	quit     func() // ends ctx, as launchd's SIGTERM or Quit baton does
	stays    bool   // launchctl kickstart leaves this process alone: launchd runs another copy
	during   func() // runs while the release file is being downloaded
}

// newUpdateEnv: baton v1.2.0 installed in a temp dir; a fake GitHub (every host dials the same test server)
// whose latest release is v1.3.0 with a properly signed and notarized zip.
func newUpdateEnv(t *testing.T) *updateEnv {
	t.Helper()
	e := &updateEnv{env: newEnv(t), tag: "v1.3.0", minOS: "13.0", macOS: "15.5", redirect: "https://objects.githubusercontent.com/blob", team: updateTeam,
		spctl: "baton.app: accepted\nsource=Notarized Developer ID\norigin=Developer ID Application: X (" + updateTeam + ")\n"}
	e.ctx, e.quit = context.WithCancel(context.Background())
	t.Cleanup(e.quit)
	e.a.version = "v1.2.0"
	e.a.Notify = func(s string) { e.notes = append(e.notes, s) }

	e.app = filepath.Join(e.dir, "Applications", "baton.app")
	writeAll(t, map[string]string{filepath.Join(e.app, "Contents", "marker"): "old"})
	e.a.appPath = e.app
	e.pack(t, "1.3.0")

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.hosts = append(e.hosts, r.Host)
		e.mu.Unlock()
		switch r.Host + r.URL.Path {
		case "api.github.com/repos/DogukanK/baton/releases/latest":
			v := strings.TrimPrefix(e.tag, "v")
			w.Write([]byte(`{"tag_name":"` + e.tag + `","name":"baton ` + v + `","body":"` + e.body + `","assets":[{"name":"baton-` + v + `.zip","browser_download_url":"https://github.com/DogukanK/baton/releases/download/` + e.tag + `/baton-` + v + `.zip"}]}`))
		case "github.com/DogukanK/baton/releases/download/" + e.tag + "/baton-" + strings.TrimPrefix(e.tag, "v") + ".zip":
			http.Redirect(w, r, e.redirect, http.StatusFound)
		case "objects.githubusercontent.com/blob", "evil.example.com/blob":
			if e.during != nil {
				e.during()
			}
			w.Write(e.zip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	tr := srv.Client().Transport.(*http.Transport).Clone()
	// the URLs keep GitHub's names; the test cert is verified as the example.com it was issued for
	tr.TLSClientConfig.ServerName = "example.com"
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	e.a.updateTransport = tr
	e.a.run = func(name string, args ...string) ([]byte, error) {
		switch name {
		case "/usr/bin/codesign":
			// the real codesign fails the requirement unless the app was signed by the team it names
			if e.team != updateTeam || !slices.Contains(args, "-R="+updateRequirement) {
				return []byte("test-requirement: code failed to satisfy specified code requirement(s)"), errors.New("exit status 3")
			}
			return nil, nil
		case "/usr/sbin/spctl":
			return []byte(e.spctl), nil
		case launchctl:
			if args[0] != "kickstart" { // the doctor's checks
				return nil, nil
			}
			e.launch = append(e.launch, args)
			if !e.stays {
				e.quit()
			}
			return nil, nil
		case "/usr/bin/plutil":
			return plutil(args...)
		case "/usr/bin/sw_vers":
			return []byte(e.macOS + "\n"), nil
		}
		return nil, errors.New("unexpected command " + name)
	}
	return e
}

// pack builds the release zip like scripts/release.sh, with an app whose Info.plist says version.
func (e *updateEnv) pack(t *testing.T, version string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "baton.app")
	minOS := ""
	if e.minOS != "" {
		minOS = "<key>LSMinimumSystemVersion</key><string>" + e.minOS + "</string>"
	}
	writeAll(t, map[string]string{
		filepath.Join(src, "Contents", "marker"): "new",
		filepath.Join(src, "Contents", "Info.plist"): `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>` + version + `</string>` + minOS + `</dict></plist>
`,
	})
	os.Chmod(filepath.Join(src, "Contents", "marker"), 0o755)
	zip := filepath.Join(t.TempDir(), "baton.zip")
	if _, err := os.Stat("/usr/bin/ditto"); err != nil { // not macOS
		e.zip = zipDir(t, filepath.Dir(src))
		return
	}
	if out, err := exec.Command("/usr/bin/ditto", "-c", "-k", "--keepParent", src, zip).CombinedOutput(); err != nil {
		t.Fatalf("ditto: %v %s", err, out)
	}
	e.zip, _ = os.ReadFile(zip)
}

func zipDir(t *testing.T, dir string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if err := errors.Join(w.AddFS(os.DirFS(dir)), w.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// plutil is /usr/bin/plutil -extract <key> raw -o - <file>, also where there is no plutil.
func plutil(args ...string) ([]byte, error) {
	if _, err := os.Stat("/usr/bin/plutil"); err == nil {
		return exec.Command("/usr/bin/plutil", args...).CombinedOutput()
	}
	b, err := os.ReadFile(args[len(args)-1])
	if err != nil {
		return nil, err
	}
	_, v, ok := strings.Cut(string(b), "<key>"+args[1]+"</key><string>")
	if !ok {
		return []byte("No value at that key path"), errors.New("exit status 1")
	}
	v, _, _ = strings.Cut(v, "</string>")
	return []byte(v + "\n"), nil
}

func (e *updateEnv) installed(t *testing.T) string {
	t.Helper()
	return readFile(t, filepath.Join(e.app, "Contents", "marker"))
}

func TestCheckUpdate(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		version, tag, want string
	}{
		{"v1.2.0", "v1.3.0", "1.3.0"}, // newer
		{"v1.2.0", "v1.2.0", ""},      // equal
		{"v1.2.0", "v1.1.9", ""},      // older
	} {
		e := newUpdateEnv(t)
		e.a.version, e.tag = c.version, c.tag
		if err := e.a.CheckUpdate(ctx, false); err != nil {
			t.Fatal(err)
		}
		st, _ := e.a.Store.State()
		if got := e.a.UpdateAvailable(st); got != c.want {
			t.Errorf("%s vs %s: available %q, want %q", c.tag, c.version, got, c.want)
		}
		if c.want != "" && (len(e.notes) != 1 || e.notes[0] != "baton 1.3.0 is available.") {
			t.Errorf("notes = %q", e.notes)
		}
		if c.want == "" && len(e.notes) != 0 {
			t.Errorf("automatic check said %q", e.notes)
		}
		if st.UpdateCheckedAt.IsZero() {
			t.Error("check not remembered")
		}
	}

	// the next day's check doesn't announce the same version again; a manual check does
	e := newUpdateEnv(t)
	for range 2 {
		e.a.notified = nil // past the 10-minute dedup
		if err := e.a.CheckUpdate(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.notes) != 1 {
		t.Fatalf("daily checks said %q", e.notes)
	}
	e.a.notified = nil
	if e.a.CheckUpdate(ctx, true); len(e.notes) != 2 {
		t.Fatalf("manual check said %q", e.notes)
	}

	e = newUpdateEnv(t)
	e.tag = "v1.2.0"
	if err := e.a.CheckUpdate(ctx, true); err != nil || len(e.notes) != 1 || e.notes[0] != "baton is up to date." {
		t.Fatalf("manual check: %v %q", err, e.notes)
	}

	// a dev build never asks GitHub
	e = newUpdateEnv(t)
	e.a.version = "dev"
	if err := e.a.CheckUpdate(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := e.a.CheckUpdate(ctx, true); err == nil {
		t.Fatal("manual check on a dev build should say it doesn't update")
	}
	if len(e.hosts) != 0 {
		t.Fatalf("dev build asked %v", e.hosts)
	}
	if e.a.UpdateAvailable(e.state(t)) != "" {
		t.Fatal("dev build offered an update")
	}
}

// A release that was found and then withdrawn is no longer offered; the notes of the running version stay.
func TestCheckUpdateForgetsAWithdrawnRelease(t *testing.T) {
	ctx := context.Background()
	e := newUpdateEnv(t)
	e.body = "* fix: something"
	if err := e.a.CheckUpdate(ctx, false); err != nil || e.a.UpdateAvailable(e.state(t)) != "1.3.0" {
		t.Fatalf("not found: %v", err)
	}
	e.tag = "v1.2.0"
	if err := e.a.CheckUpdate(ctx, true); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); st.UpdateVersion != "" || st.UpdateNotes != "" {
		t.Fatalf("still offers %q (%q)", st.UpdateVersion, st.UpdateNotes)
	}

	e.a.updateState(func(s *state.State) { s.UpdateVersion, s.UpdateNotes = "1.2.0", "This version" })
	e.a.CheckUpdate(ctx, false)
	if e.state(t).UpdateNotes != "This version" {
		t.Fatal("dropped the running version's notes")
	}
}

func TestAutoCheckUpdateOncePerDay(t *testing.T) {
	e := newUpdateEnv(t)
	now := time.Now()
	e.a.now = func() time.Time { return now }
	e.a.autoCheckUpdate(context.Background())
	e.a.autoCheckUpdate(context.Background())
	if len(e.hosts) != 1 {
		t.Fatalf("checked %d times in a row", len(e.hosts))
	}
	now = now.Add(25 * time.Hour)
	e.a.autoCheckUpdate(context.Background())
	if len(e.hosts) != 2 {
		t.Fatalf("no check after a day: %d", len(e.hosts))
	}
	now = now.Add(-72 * time.Hour) // the clock was wrong until now
	e.a.autoCheckUpdate(context.Background())
	if len(e.hosts) != 3 {
		t.Fatalf("no check after the clock moved back: %d", len(e.hosts))
	}
}

// How often baton looks for a new version by itself is the user's choice. Off, only they do.
func TestUpdateCheckFollowsItsSetting(t *testing.T) {
	e := newUpdateEnv(t)
	now := time.Now()
	e.a.now = func() time.Time { return now }
	after := func(d time.Duration, want int) {
		t.Helper()
		now = now.Add(d)
		if e.a.autoCheckUpdate(e.ctx); len(e.hosts) != want {
			t.Fatalf("%d checks, want %d", len(e.hosts), want)
		}
	}
	after(0, 1)
	e.set(t, "updatecheck", "6h")
	after(5*time.Hour, 1)
	after(time.Hour, 2)
	e.set(t, "updatecheck", "off")
	after(40*24*time.Hour, 2)
	if err := e.a.CheckUpdate(e.ctx, true); err != nil || len(e.hosts) != 3 {
		t.Fatalf("asked: %d checks, err %v", len(e.hosts), err)
	}
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte("{"), 0o600)
	after(40*24*time.Hour, 3) // it may say off
}

// The Mac often has no network yet when it wakes. That isn't worth a day, or a week, without checks.
func TestFailedUpdateCheckIsTriedAgainSoon(t *testing.T) {
	e := newUpdateEnv(t)
	now := time.Now()
	e.a.now = func() time.Time { return now }
	e.set(t, "updatecheck", "7d")
	works, tries := e.a.updateTransport, 0
	e.a.updateTransport = roundTrip(func(*http.Request) (*http.Response, error) { tries++; return nil, errors.New("offline") })
	after := func(d time.Duration, want int) {
		t.Helper()
		now = now.Add(d)
		if e.a.autoCheckUpdate(e.ctx); tries != want {
			t.Fatalf("%d tries, want %d", tries, want)
		}
	}
	after(0, 1)
	after(59*time.Minute, 1)
	after(time.Minute, 2)
	if got := lastCheck(e.state(t), now); got != "Last check: "+now.Format("15:04")+", failed" {
		t.Errorf("%q", got)
	}
	e.a.updateTransport = works
	after(time.Hour, 2)
	if len(e.hosts) != 1 || lastCheck(e.state(t), now) != "Last check: "+now.Format("15:04") {
		t.Fatalf("%d checks, %q", len(e.hosts), lastCheck(e.state(t), now))
	}
	after(6*24*time.Hour, 2)
	if len(e.hosts) != 1 {
		t.Fatalf("%d checks", len(e.hosts))
	}
}

// What the user wants to know about updates is in one place: whether baton looks, when it last did, and how to look now.
func TestUpdatesMenu(t *testing.T) {
	e := newUpdateEnv(t)
	now := time.Date(2026, 12, 25, 12, 22, 0, 0, time.Local)
	e.a.now = func() time.Time { return now }
	menu := func() map[string]MenuItem { return leaves(e.a.SettingsMenu(e.config(t), e.state(t), nil), "") }
	if it, ok := menu()["Updates > Not checked yet"]; !ok || it.Click != nil {
		t.Fatalf("%v", slices.Sorted(maps.Keys(menu())))
	}
	if err := menu()["Updates > Check now"].Click(""); err != nil || !slices.Equal(e.notes, []string{"baton 1.3.0 is available."}) {
		t.Fatalf("notes %q, err %v", e.notes, err)
	}
	if it, ok := menu()["Updates > Last check: 12:22"]; !ok || it.Click != nil {
		t.Fatalf("%v", slices.Sorted(maps.Keys(menu())))
	}
	now = now.Add(24 * time.Hour)
	if _, ok := menu()["Updates > Last check: Dec 25 12:22"]; !ok {
		t.Fatalf("%v", slices.Sorted(maps.Keys(menu())))
	}
}

func TestInstallUpdate(t *testing.T) {
	e := newUpdateEnv(t)
	if err := e.a.InstallUpdate(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.installed(t); got != "new" {
		t.Fatalf("installed app = %q", got)
	}
	if fi, err := os.Stat(filepath.Join(e.app, "Contents", "marker")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("file mode not kept: %v %v", fi.Mode(), err)
	}
	for _, p := range []string{e.app + ".tmp", e.app + ".old", filepath.Join(paths.Home(), "update")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s left behind", p)
		}
	}
	if len(e.launch) != 1 || strings.Join(e.launch[0][:2], " ") != "kickstart -k" || !strings.HasSuffix(e.launch[0][2], "/dev.baton") {
		t.Fatalf("launchctl calls = %q", e.launch)
	}
}

func TestInstallUpdateRefuses(t *testing.T) {
	for name, spoil := range map[string]func(e *updateEnv){
		"wrong team":       func(e *updateEnv) { e.team = "ABCDE12345" },
		"not notarized":    func(e *updateEnv) { e.spctl = "baton.app: accepted\nsource=Developer ID\n" },
		"rejected":         func(e *updateEnv) { e.spctl = "baton.app: rejected\nsource=Unnotarized Developer ID\n" },
		"foreign redirect": func(e *updateEnv) { e.redirect = "https://evil.example.com/blob" },
		"not newer":        func(e *updateEnv) { e.tag = "v1.2.0" },
		"old app, new tag": func(e *updateEnv) { e.pack(t, "1.1.0") },
		"app isn't tag":    func(e *updateEnv) { e.pack(t, "1.4.0") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newUpdateEnv(t)
			spoil(e)
			if err := e.a.InstallUpdate(context.Background()); err != errUpdateFailed {
				t.Fatalf("err = %v", err)
			}
			if got := e.installed(t); got != "old" {
				t.Fatalf("installed app = %q", got)
			}
			if _, err := os.Stat(filepath.Join(paths.Home(), "update")); err == nil {
				t.Error("download left behind")
			}
			if len(e.launch) != 0 {
				t.Errorf("restarted: %q", e.launch)
			}
			for _, h := range e.hosts {
				if h == "evil.example.com" {
					t.Fatal("followed a redirect off GitHub")
				}
			}
		})
	}
}

func TestInstallUpdateNeedsNewerMacOS(t *testing.T) {
	for _, c := range []struct {
		min, macOS string
		ok         bool
	}{
		{"14.0", "13.6.1", false},
		{"14.1", "14", false},
		{"14.0", "14.0", true},
		{"14", "14.0.1", true},
		{"13.0", "26.1", true},
		{"", "13.0", true},   // not said
		{"14.0", "", true},   // unknown
		{"soon", "13", true}, // unreadable
	} {
		e := autoUpdateEnv(t)
		e.minOS, e.macOS = c.min, c.macOS
		e.pack(t, "1.3.0")
		e.a.autoInstallUpdate(e.ctx)
		if got := e.installed(t); (got == "new") != c.ok {
			t.Errorf("needs %q on %q: installed %q", c.min, c.macOS, got)
		}
		want := "The new version of baton needs macOS " + c.min + " or later, so baton stays on 1.2.0."
		if !c.ok && (len(e.notes) != 1 || e.notes[0] != want) {
			t.Errorf("notes = %q, want %q", e.notes, want)
		}
	}
}

func TestExtractUpdateZip(t *testing.T) {
	type entry struct {
		name string
		mode os.FileMode
	}
	write := func(t *testing.T, entries ...entry) string {
		p := filepath.Join(t.TempDir(), "u.zip")
		f, _ := os.Create(p)
		w := zip.NewWriter(f)
		for _, e := range entries {
			h := &zip.FileHeader{Name: e.name}
			h.SetMode(e.mode)
			fw, _ := w.CreateHeader(h)
			if !e.mode.IsDir() {
				fw.Write([]byte("x"))
			}
		}
		w.Close()
		f.Close()
		return p
	}
	dir := t.TempDir()
	good := write(t, entry{"baton.app/", os.ModeDir | 0o755}, entry{"baton.app/Contents/MacOS/baton", 0o755},
		entry{"baton.app/Contents/Info.plist", 0o644})
	if err := extractUpdateZip(good, dir); err != nil {
		t.Fatalf("good archive refused: %v", err)
	}
	for name, perm := range map[string]os.FileMode{"baton.app": 0o755, "baton.app/Contents/MacOS/baton": 0o755, "baton.app/Contents/Info.plist": 0o644} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err != nil || fi.Mode().Perm() != perm {
			t.Errorf("%s: %v %v", name, fi.Mode(), err)
		}
	}

	for name, entries := range map[string][]entry{
		"dot dot":     {{"baton.app/x", 0o644}, {"baton.app/../../evil", 0o644}},
		"absolute":    {{"baton.app/x", 0o644}, {"/tmp/evil", 0o644}},
		"outside app": {{"baton.app/x", 0o644}, {"other.app/x", 0o644}},
		"symlink":     {{"baton.app/x", 0o644}, {"baton.app/Contents/link", os.ModeSymlink | 0o777}},
		"prefix only": {{"baton.app/x", 0o644}, {"baton.appx/y", 0o644}},
		"repeated":    {{"baton.app/x", 0o644}, {"baton.app/x", 0o644}},
	} {
		dir := t.TempDir()
		if err := extractUpdateZip(write(t, entries...), dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if name == "repeated" {
			continue // refused while writing, inside dir
		}
		if left, _ := os.ReadDir(dir); len(left) != 0 {
			t.Errorf("%s: wrote %v before refusing", name, left)
		}
	}
}

func TestInstallUpdateRefusesUnwritableFolder(t *testing.T) {
	e := autoUpdateEnv(t)
	os.Chmod(filepath.Dir(e.app), 0o555) // e.g. /Applications for a standard user
	t.Cleanup(func() { os.Chmod(filepath.Dir(e.app), 0o755) })
	asked := len(e.hosts)
	if err := e.a.InstallUpdate(e.ctx); err != errUpdateFolder {
		t.Fatalf("err = %v", err)
	}
	e.a.autoInstallUpdate(e.ctx)
	e.a.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	e.a.autoInstallUpdate(e.ctx) // told once
	if got := e.installed(t); got != "old" || len(e.launch) != 0 || len(e.hosts) != asked {
		t.Fatalf("installed %q, launches %q, hosts %d -> %d", got, e.launch, asked, len(e.hosts))
	}
	if len(e.notes) != 1 || e.notes[0] != errUpdateFolder.Error() {
		t.Fatalf("notes = %q", e.notes)
	}
}

func TestReleaseLine(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"baton 0.1.2", "## What's Changed\n* fix(daemon): put a lagging ~/.claude.json back in step by @DogukanK in https://github.com/DogukanK/baton/pull/5\n\n**Full Changelog**: x", "Put a lagging ~/.claude.json back in step"},
		{"Faster switching", "* feat: other", "Faster switching"},
		{"v1.3.0", "", ""},
		{"", "**Full Changelog**: x", ""},
		{"", "- feat(update)!: " + strings.Repeat("x", 200), "X" + strings.Repeat("x", 98) + "…"},
	} {
		got := releaseLine(ghRelease{Tag: "v1.3.0", Name: strings.ReplaceAll(c.name, "0.1.2", "1.3.0"), Body: c.body})
		if got != c.want {
			t.Errorf("%q / %q: got %q", c.name, c.body, got)
		}
	}
}

func TestUpdateTitle(t *testing.T) {
	for _, c := range []struct{ title, v, want string }{{"work 42%", "", "work 42%"}, {"work 42%", "1.3.0", "work 42% ↑"}, {"", "1.3.0", "↑"}} {
		if got := UpdateTitle(c.title, c.v); got != c.want {
			t.Errorf("UpdateTitle(%q, %q) = %q", c.title, c.v, got)
		}
	}
}

// autoUpdateEnv has found v1.3.0, with auto-update on.
func autoUpdateEnv(t *testing.T) *updateEnv {
	t.Helper()
	e := newUpdateEnv(t)
	e.body = `* feat(update): install updates by themselves by @DogukanK in https://github.com/DogukanK/baton/pull/8`
	if err := e.a.Configure("autoupdate", "on"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.CheckUpdate(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if len(e.notes) != 0 {
		t.Fatalf("with auto-update on, the check said %q", e.notes)
	}
	if st := e.state(t); st.UpdateVersion != "1.3.0" || st.UpdateNotes != "Install updates by themselves" {
		t.Fatalf("found %q %q", st.UpdateVersion, st.UpdateNotes)
	}
	return e
}

func TestAutoInstallUpdate(t *testing.T) {
	e := autoUpdateEnv(t)
	e.a.Configure("autoupdate", "off")
	e.a.autoInstallUpdate(e.ctx)
	if e.installed(t) != "old" || len(e.launch) != 0 {
		t.Fatal("installed with auto-update off")
	}

	e = autoUpdateEnv(t)
	e.a.updateState(func(s *state.State) { s.RelaunchDesktop = true })
	e.a.autoInstallUpdate(e.ctx)
	if e.installed(t) != "old" {
		t.Fatal("installed while Desktop was owed a relaunch")
	}
	// a pending Desktop switch can wait for days, or forever while Desktop switching is paused
	key := state.AccountKey{AccountUUID: "a", OrgUUID: "o"}
	e.a.updateState(func(s *state.State) { s.RelaunchDesktop, s.PendingDesktop, s.DesktopDisabled = false, &key, true })
	e.a.autoInstallUpdate(e.ctx)
	if e.installed(t) != "new" || len(e.launch) != 1 || len(e.notes) != 0 {
		t.Fatalf("installed %q, launches %q, notes %q", e.installed(t), e.launch, e.notes)
	}
	if st := e.state(t); st.PendingDesktop == nil || *st.PendingDesktop != key || st.UpdateFailedVersion != "" {
		t.Fatalf("after the update: %+v", st)
	}
}

// The app is never replaced under a running switch: a Desktop switch makes the update wait for a later tick, a Code
// switch is waited for, and none can start until baton has restarted.
func TestInstallUpdateNeverCutsASwitch(t *testing.T) {
	e := autoUpdateEnv(t)
	unlock := func() {}
	e.during = func() { unlock, _, _ = e.a.Store.TryLock("desktop.lock") } // Switch Desktop now, during the download
	e.a.autoInstallUpdate(e.ctx)
	if e.installed(t) != "old" || len(e.launch) != 0 || len(e.notes) != 0 || e.state(t).UpdateFailedVersion != "" {
		t.Fatalf("installed %q, launches %q, notes %q", e.installed(t), e.launch, e.notes)
	}
	e.during = nil
	if err := e.a.InstallUpdate(e.ctx); err != errUpdateBusy {
		t.Fatalf("from the menu: %v", err)
	}
	if !e.a.ticking.TryLock() {
		t.Fatal("the poll loop stays paused")
	}
	e.a.ticking.Unlock()
	unlock()

	store, err := e.a.Store.Lock() // a Code switch
	if err != nil {
		t.Fatal(err)
	}
	run := e.a.run
	e.a.run = func(name string, args ...string) ([]byte, error) {
		if name == launchctl {
			for _, l := range []string{"state.lock", "desktop.lock"} {
				if unlock, ok, _ := e.a.Store.TryLock(l); ok {
					unlock()
					t.Errorf("%s is free during the restart", l)
				}
			}
			if e.a.ticking.TryLock() {
				e.a.ticking.Unlock()
				t.Error("a tick could run during the restart")
			}
		}
		return run(name, args...)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.a.autoInstallUpdate(e.ctx)
	}()
	select {
	case <-done:
		t.Error("didn't wait for the Code switch")
	case <-time.After(300 * time.Millisecond):
	}
	if e.installed(t) != "old" {
		t.Error("replaced the app during a Code switch")
	}
	store()
	<-done
	if e.installed(t) != "new" || len(e.launch) != 1 {
		t.Fatalf("installed %q, launches %q", e.installed(t), e.launch)
	}
}

// Polling goes on during a download, a second update doesn't start meanwhile, and quitting stops the download.
func TestLoopPollsDuringAnUpdate(t *testing.T) {
	e := autoUpdateEnv(t)
	downloading, release := make(chan struct{}), make(chan struct{})
	e.during = func() {
		close(downloading)
		<-release
	}
	defer close(release)
	refreshed, stopped := make(chan struct{}, 10), make(chan struct{})
	go func() {
		defer close(stopped)
		e.a.loop(e.ctx, func() { refreshed <- struct{}{} })
	}()
	for _, c := range []chan struct{}{downloading, refreshed} {
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal("the loop waits for the download")
		}
	}
	if !e.a.ticking.TryLock() {
		t.Fatal("polling is paused during the download")
	}
	e.a.ticking.Unlock()
	if err := e.a.InstallUpdate(e.ctx); err != errUpdateRunning {
		t.Fatalf("a second update: %v", err)
	}
	e.quit()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("quitting waits for the download")
	}
	if e.installed(t) != "old" || len(e.launch) != 0 || e.state(t).UpdateFailedVersion != "" {
		t.Fatalf("after quitting: installed %q, launches %q", e.installed(t), e.launch)
	}
}

// Polls go on during the download, so one can refresh a login the Keychain then refuses: the restart must wait for it.
func TestUpdateWaitsForALoginRefreshedDuringTheDownload(t *testing.T) {
	e := autoUpdateEnv(t)
	e.a.Store.SaveAccounts([]state.Account{{Slot: 1, Key: keyB, HasCode: true}})
	kc := &flakyKC{Fake: e.kc}
	e.a.KC = kc
	e.during = func() {
		e.a.mu.Lock()
		e.a.unsaved = map[state.AccountKey]oauth.Creds{keyB: {AccessToken: "at-B2", RefreshToken: "rt-B2", ExpiresAt: hour().UnixMilli()}}
		e.a.mu.Unlock()
		kc.fails.Store(1)
	}
	if err := e.a.InstallUpdate(e.ctx); err != errUpdateUnsaved || e.installed(t) != "old" || len(e.launch) != 0 {
		t.Fatalf("err %v, installed %q, launches %q", err, e.installed(t), e.launch)
	}
}

// launchctl can report success and leave this process alone, when it wasn't launchd that started it.
func TestInstallUpdateOnceWhenTheProcessLivesOn(t *testing.T) {
	e := autoUpdateEnv(t)
	e.stays = true
	e.a.autoInstallUpdate(e.ctx)
	asked := len(e.hosts)
	e.a.autoInstallUpdate(e.ctx)
	if e.installed(t) != "new" || len(e.hosts) != asked || len(e.launch) != 1 {
		t.Fatalf("hosts %d -> %d, launches %q", asked, len(e.hosts), e.launch)
	}
	if len(e.notes) != 1 || e.notes[0] != errUpdateRestart.Error() {
		t.Fatalf("notes = %q", e.notes)
	}
	// Update in the menu only tries the restart again
	if err := e.a.InstallUpdate(e.ctx); err != errUpdateRestart || len(e.hosts) != asked || len(e.launch) != 2 {
		t.Fatalf("again: %v, hosts %d -> %d, launches %q", err, asked, len(e.hosts), e.launch)
	}
}

// Quitting between the replacement and the restart must not bring baton back.
func TestRestartNotAfterQuit(t *testing.T) {
	e := newUpdateEnv(t)
	e.quit()
	if err := e.a.restart(e.ctx); err != nil || len(e.launch) != 0 {
		t.Fatalf("%v, launches %q", err, e.launch)
	}
}

// lateCtx never wins a select: it stands for a ctx that ended just as launchctl answered or the grace ran out.
type lateCtx struct{ context.Context }

func (lateCtx) Done() <-chan struct{} { return nil }

// launchd ending this process is a restart that worked, also when something else is ready at the same moment.
func TestRestartEndedMeanwhile(t *testing.T) {
	for _, kickstart := range []error{nil, errors.New("killed")} {
		e := newUpdateEnv(t)
		e.a.run = func(string, ...string) ([]byte, error) {
			e.quit()
			return nil, kickstart
		}
		if err := e.a.restart(lateCtx{e.ctx}); err != nil {
			t.Errorf("launchctl says %v: %v", kickstart, err)
		}
	}
}

func TestRunAllStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := newEnv(t).a.runAll(ctx, "/bin/sleep", "30"); err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}
}

func TestAutoInstallUpdateFailsOnce(t *testing.T) {
	e := autoUpdateEnv(t)
	ctx := e.ctx
	now := time.Now()
	e.a.now = func() time.Time { return now }
	e.spctl = "baton.app: rejected\n"
	e.a.autoInstallUpdate(ctx)
	asked := len(e.hosts)
	e.a.autoInstallUpdate(ctx)
	if e.installed(t) != "old" || len(e.launch) != 0 {
		t.Fatal("a rejected update was installed")
	}
	if len(e.hosts) != asked {
		t.Fatal("tried a failed version again right away")
	}
	if len(e.notes) != 1 || !strings.Contains(e.notes[0], "couldn't install 1.3.0") {
		t.Fatalf("notes = %q", e.notes)
	}
	if e.state(t).UpdateFailedVersion != "1.3.0" || e.a.UpdateAvailable(e.state(t)) != "1.3.0" {
		t.Fatal("the menu should still offer the update")
	}
	e.set(t, "updatecheck", "1h") // looking more often is no reason to download it more often
	now = now.Add(23 * time.Hour)
	e.a.autoInstallUpdate(ctx)
	if len(e.hosts) != asked {
		t.Fatal("tried a failed version again within a day")
	}
	now = now.Add(2 * time.Hour) // a day later it tries again, without telling again
	e.a.autoInstallUpdate(ctx)
	if len(e.hosts) == asked || len(e.notes) != 1 {
		t.Fatalf("daily retry: hosts %d -> %d, notes %q", asked, len(e.hosts), e.notes)
	}
	// the menu's Update still tries
	e.spctl = "baton.app: accepted\nsource=Notarized Developer ID\n"
	if err := e.a.InstallUpdate(ctx); err != nil || e.installed(t) != "new" {
		t.Fatalf("manual install after a failure: %v", err)
	}
}

func TestNoteUpdated(t *testing.T) {
	e := autoUpdateEnv(t)
	e.a.noteUpdated() // first start ever: nothing to say
	if len(e.notes) != 0 || e.state(t).RanVersion != "v1.2.0" {
		t.Fatalf("first start: %q %q", e.notes, e.state(t).RanVersion)
	}
	e.a.noteUpdated()
	e.a.version = "v1.3.0" // restarted as the update
	e.a.noteUpdated()
	e.a.noteUpdated()
	if len(e.notes) != 1 || e.notes[0] != "baton updated to 1.3.0. Install updates by themselves" {
		t.Fatalf("notes = %q", e.notes)
	}
	e.a.version = "v1.4.0" // updated some other way, nothing saved about it
	e.a.noteUpdated()
	if len(e.notes) != 2 || e.notes[1] != "baton updated to 1.4.0." {
		t.Fatalf("notes = %q", e.notes)
	}
}

func TestNoteUpdatedFromOldBaton(t *testing.T) {
	e := autoUpdateEnv(t) // a baton before RanVersion found 1.3.0 and saved no RanVersion
	e.a.version = "v1.3.0"
	e.a.noteUpdated()
	if len(e.notes) != 1 || !strings.HasPrefix(e.notes[0], "baton updated to 1.3.0.") {
		t.Fatalf("notes = %q", e.notes)
	}
	f := newUpdateEnv(t) // a fresh install of a release says nothing
	f.a.noteUpdated()
	if len(f.notes) != 0 {
		t.Fatalf("fresh install: %q", f.notes)
	}
	g := newUpdateEnv(t) // a dev build in between doesn't hide the next release's notice
	g.a.noteUpdated()
	g.a.version = "dev"
	g.a.noteUpdated()
	g.a.version = "v1.4.0"
	g.a.noteUpdated()
	if len(g.notes) != 1 || g.notes[0] != "baton updated to 1.4.0." || g.state(t).RanVersion != "v1.4.0" {
		t.Fatalf("after a dev build: %q", g.notes)
	}
}

func TestAutoInstallUpdateStopsAfterRestartFails(t *testing.T) {
	e := autoUpdateEnv(t)
	ctx := e.ctx
	run := e.a.run
	e.a.run = func(name string, args ...string) ([]byte, error) {
		if name == launchctl {
			e.launch = append(e.launch, args)
			return nil, errors.New("kickstart failed")
		}
		return run(name, args...)
	}
	e.a.updateState(func(s *state.State) { s.UpdateFailedVersion = "1.3.0" }) // yesterday's failure was told already
	e.a.autoInstallUpdate(ctx)
	asked := len(e.hosts)
	e.a.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	e.a.autoInstallUpdate(ctx)
	if e.installed(t) != "new" || len(e.hosts) != asked || len(e.notes) != 1 || !strings.Contains(e.notes[0], "Quit it") {
		t.Fatalf("hosts %d -> %d, notes %q", asked, len(e.hosts), e.notes)
	}
}

// stopFrontend is a menu bar that ends with ctx, as it does on launchd's SIGTERM.
type stopFrontend struct{}

func (stopFrontend) Run(ctx context.Context) { <-ctx.Done() }
func (stopFrontend) Refresh()                {}

// A switch clicked while an update restarts baton waits for the update's locks. It is finished before the process
// ends, and one clicked after that is refused.
func TestSwitchClickedDuringTheRestartIsFinished(t *testing.T) {
	e := autoUpdateEnv(t)
	oa := func(k state.AccountKey) map[string]any {
		return map[string]any{"accountUuid": k.AccountUUID, "organizationUuid": k.OrgUUID}
	}
	e.a.Store.SaveAccounts([]state.Account{
		{Slot: 1, Key: keyA, Email: "a@x.com", HasCode: true, OAuthAccount: oa(keyA)},
		{Slot: 2, Key: keyB, Email: "b@x.com", HasCode: true, OAuthAccount: oa(keyB)},
	})
	e.login(t, acctA, orgA, hour())
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", hour())))
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.UpdateCheckedAt = &keyA, time.Now() })
	started := make(chan struct{}, 1)
	click := func() error {
		return e.a.Work(func() error { started <- struct{}{}; return e.a.SwitchCode(context.Background(), keyB) })
	}
	switched := make(chan error, 1)
	run := e.a.run
	e.a.run = func(name string, args ...string) ([]byte, error) {
		if name == launchctl && args[0] == "kickstart" {
			if e.a.busy.TryLock() {
				e.a.busy.Unlock()
				t.Error("quitting would not wait for the update")
			}
			go func() { switched <- click() }()
			<-started
			time.Sleep(100 * time.Millisecond) // time to switch, if the update's locks didn't hold it back
			if *e.state(t).ActiveCode != keyA {
				t.Error("switched during the restart")
			}
		}
		return run(name, args...) // ends e.ctx, as launchd's SIGTERM does
	}
	ret := make(chan error, 1)
	go func() { ret <- e.a.RunDaemon(e.ctx, stopFrontend{}) }()
	select {
	case err := <-ret:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the restart hangs on the waiting switch")
	}
	acct, _ := liveKey(e.env)
	if st := e.state(t); *st.ActiveCode != keyB || st.Switching != nil || acct != acctB || e.installed(t) != "new" {
		t.Fatalf("the process ended with state %+v, Claude Code on %s, app %q", st, acct, e.installed(t))
	}
	if err := <-switched; err != nil {
		t.Fatal(err)
	}
	if err := click(); err != errQuitting {
		t.Fatalf("a click after that: %v", err)
	}
}
