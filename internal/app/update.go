package app

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

const (
	updateTeam = "HTT6RU8WU4" // baton's Developer ID team: an update signed by anyone else is refused
	// updateRequirement: baton's bundle id, signed with a Developer ID Application certificate of updateTeam
	updateRequirement = `identifier "dev.baton.app" and anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "` + updateTeam + `"`
	updateRetry       = 24 * time.Hour // a version that couldn't be installed
	checkRetry        = time.Hour      // a check that got no answer
	latestRelease     = "https://api.github.com/repos/DogukanK/baton/releases/latest"
	maxUpdateSize     = 200 << 20
	updateCheckLimit  = 2 * time.Minute  // for each of codesign, spctl and plutil
	restartGrace      = 10 * time.Second // from launchctl's answer until this process should be gone
)

// updateHosts are the only hosts the updater talks to. GitHub serves release files from github.com through a
// redirect to one of its githubusercontent.com hosts.
var updateHosts = []string{"api.github.com", "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}

// updateErr is a failed update's reason in words for the user; any other reason only reaches baton.log.
type updateErr string

func (e updateErr) Error() string { return string(e) }

const (
	errUpdateFailed  = updateErr("Update failed. See baton.log.")
	errUpdateUnsaved = updateErr("baton couldn't save an account's latest login to the Keychain, so it can't restart to update yet. Try again in a minute.")
	errUpdateRestart = updateErr("baton was updated. Quit it and open it again to finish.")
	errUpdateRunning = updateErr("baton is already installing an update.")
	errUpdateBusy    = updateErr("Claude Desktop is switching accounts right now. Update baton again in a minute.")
	errUpdateBundle  = updateErr("baton isn't running from baton.app, so it can't update itself.")
	errUpdateFolder  = updateErr("baton can't update itself, because you can't change the folder baton.app is in. Move baton.app to the Applications folder in your home folder and open it there, or ask an admin to install the new version.")
)

// updateGuard sees every request the updater makes, redirects included: GET over https to updateHosts only.
type updateGuard struct{ next http.RoundTripper }

func (g updateGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || r.URL.Scheme != "https" || !slices.Contains(updateHosts, r.URL.Host) {
		return nil, fmt.Errorf("update: refused %s to %s", r.Method, r.URL.Host)
	}
	return g.next.RoundTrip(r)
}

func (a *App) updateClient() *http.Client {
	next := a.updateTransport
	if next == nil {
		next = http.DefaultTransport
	}
	return &http.Client{Timeout: 5 * time.Minute, Transport: updateGuard{next}}
}

// semver parses "v1.2.3" or "1.2.3". Anything else, like "dev" or a build past a tag ("v1.2.3-4-gabc"), is not
// a release and never updates.
func semver(s string) ([]int, bool) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return nil, false
	}
	v := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || strings.Trim(p, "0123456789") != "" { // Atoi takes a sign
			return nil, false
		}
		v[i] = n
	}
	return v, true
}

// newer reports whether version v is a release newer than cur; false when either isn't a release.
func newer(v, cur string) bool {
	a, ok1 := semver(v)
	b, ok2 := semver(cur)
	return ok1 && ok2 && slices.Compare(a, b) > 0
}

type ghRelease struct {
	Tag    string    `json:"tag_name"`
	Name   string    `json:"name"`
	Body   string    `json:"body"`
	Assets []ghAsset `json:"assets"`
}

var (
	noteCredit = regexp.MustCompile(`\s+by @\S+ in \S+$`)        // GitHub's generated notes: "* fix: x by @me in https://..."
	noteType   = regexp.MustCompile(`^[a-z]+(\([^)]*\))?!?:\s+`) // a Conventional Commit's "fix(daemon): "
)

// releaseLine is one short line on what a release brings: its name when that says more than the version, else
// its notes' first entry, without markdown, commit type or credit. "" when there is nothing to say.
func releaseLine(rel ghRelease) string {
	v := strings.TrimPrefix(rel.Tag, "v")
	line := strings.TrimSpace(rel.Name)
	if rest := strings.TrimSpace(strings.NewReplacer("baton", "", rel.Tag, "", v, "").Replace(line)); rest == "" {
		line = ""
		for _, l := range strings.Split(rel.Body, "\n") {
			l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#*- "))
			if l != "" && !strings.EqualFold(l, "What's Changed") && !strings.HasPrefix(l, "Full Changelog") {
				line = noteType.ReplaceAllString(noteCredit.ReplaceAllString(l, ""), "")
				break
			}
		}
	}
	if r := []rune(line); len(r) > 0 {
		r[0] = []rune(strings.ToUpper(string(r[0])))[0]
		if len(r) > 100 {
			r = append(r[:99], '…')
		}
		line = string(r)
	}
	return line
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

func (a *App) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.updateClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

func (a *App) latest(ctx context.Context) (ghRelease, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var rel ghRelease
	resp, err := a.get(ctx, latestRelease)
	if err != nil {
		return rel, err
	}
	defer resp.Body.Close()
	return rel, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel)
}

// CheckUpdate asks GitHub for the latest release and remembers a newer one, which the menu offers to install.
// manual is the Settings window's Check Now: it also says when there is nothing new.
func (a *App) CheckUpdate(ctx context.Context, manual bool) error {
	if _, ok := semver(a.version); !ok {
		if manual {
			return errors.New("This build of baton doesn't update itself.")
		}
		return nil
	}
	rel, err := a.latest(ctx)
	serr := a.updateState(func(s *state.State) {
		s.UpdateCheckedAt, s.UpdateCheckFailed = a.clock(), err != nil
		if err == nil && !newer(rel.Tag, a.version) && newer(s.UpdateVersion, a.version) {
			s.UpdateVersion, s.UpdateNotes = "", "" // the release an earlier check found was withdrawn
		}
	})
	if err != nil || serr != nil {
		return errors.Join(err, serr)
	}
	if !newer(rel.Tag, a.version) {
		if manual {
			a.tell("baton is up to date.") // the user asked: always answer
		}
		return nil
	}
	v := strings.TrimPrefix(rel.Tag, "v")
	found := false
	err = a.updateState(func(s *state.State) {
		found = s.UpdateVersion != v
		s.UpdateVersion, s.UpdateNotes = v, releaseLine(rel)
	})
	// the daemon's check announces a version once; the menu bar's arrow keeps showing it.
	// With auto-update on, the next notice is "baton updated to v".
	switch text := "baton " + v + " is available."; {
	case manual:
		a.notify(text)
	case found && !a.autoUpdateOn():
		a.news(text)
	}
	return err
}

func (a *App) autoUpdateOn() bool {
	set, err := a.Store.Settings()
	return err == nil && set.AutoUpdate
}

// autoInstallUpdate installs a found update by itself when auto-update is on. The daemon calls it after each tick,
// in the background, and it waits while Desktop is owed a relaunch. A pending Desktop switch doesn't hold it up: it
// can wait for days, and state.json carries it over the restart. A version that failed is tried again once a day,
// so a network blip doesn't stop it for good, and the user hears about its failure only once.
func (a *App) autoInstallUpdate(ctx context.Context) {
	st, err := a.Store.State()
	v := a.UpdateAvailable(st)
	if err != nil || v == "" || a.updated.Load() || st.RelaunchDesktop || !a.autoUpdateOn() ||
		(v == st.UpdateFailedVersion && a.clock().Sub(st.UpdateFailedAt).Abs() < updateRetry) {
		return
	}
	if a.saveAllUnsaved() != nil { // a restart would lose that login: wait for a later tick
		return
	}
	switch err = a.InstallUpdate(ctx); { // on success baton restarts
	case err == nil, ctx.Err() != nil, err == errUpdateRunning, err == errUpdateBusy, err == errUpdateUnsaved: // the next tick tries again
		return
	case err == errUpdateRestart: // installed: not a failure
		a.notify(err.Error())
		return
	}
	if serr := a.updateState(func(s *state.State) { s.UpdateFailedVersion, s.UpdateFailedAt = v, a.clock() }); serr != nil {
		a.logf("auto-update: %v", serr)
	}
	if v == st.UpdateFailedVersion {
		return // already told
	}
	if err == errUpdateFailed {
		err = errors.New("baton couldn't install " + v + " by itself and is still on " + strings.TrimPrefix(a.version, "v") + ". It will try again tomorrow, or pick Update in the menu now.")
	}
	a.notify(err.Error())
}

// noteUpdated runs at daemon start: the first start of a newer version than last time says so once, with a line
// on what's new when the update check saved one.
func (a *App) noteUpdated() {
	st, err := a.Store.State()
	if _, release := semver(a.version); err != nil || !release || st.RanVersion == a.version {
		return // a dev build neither says it nor counts as the version that ran
	}
	v := strings.TrimPrefix(a.version, "v")
	// no RanVersion: the last baton predates it, and a check it made found this version, so this start is the update
	if newer(a.version, st.RanVersion) || (st.RanVersion == "" && st.UpdateVersion == v) {
		text := "baton updated to " + v + "."
		if st.UpdateVersion == v && st.UpdateNotes != "" {
			text += " " + st.UpdateNotes
		}
		a.news(text)
	}
	if err := a.updateState(func(s *state.State) { s.RanVersion = a.version }); err != nil {
		a.logf("remember version: %v", err)
	}
}

// autoCheckUpdate is the daemon's CheckUpdate, as often as the updatecheck setting says; failures only reach the log. It
// doesn't wait that long after one: a Mac that just woke often has no network yet.
func (a *App) autoCheckUpdate(ctx context.Context) {
	set, err := a.Store.Settings()
	if err != nil || set.UpdateCheck == 0 { // unreadable: it may say never
		return
	}
	st, err := a.Store.State()
	every := set.UpdateCheck
	if st.UpdateCheckFailed {
		every = min(every, checkRetry)
	}
	if err != nil || a.clock().Sub(st.UpdateCheckedAt).Abs() < every { // Abs: a check dated far ahead (the clock was wrong) is no reason to wait
		return
	}
	if err := a.CheckUpdate(ctx, false); err != nil {
		a.logf("update check: %v", err)
	}
}

// lastCheck tells in the Settings window when baton last looked for a new version.
func lastCheck(st state.State, now time.Time) string {
	if st.UpdateCheckedAt.IsZero() {
		return "Not checked yet"
	}
	s := "Last check: " + clockLabel(st.UpdateCheckedAt, now)
	if st.UpdateCheckFailed {
		s += ", failed"
	}
	return s
}

// UpdateAvailable is the newer version the last check found, or "".
func (a *App) UpdateAvailable(st state.State) string {
	if !newer(st.UpdateVersion, a.version) {
		return ""
	}
	return st.UpdateVersion
}

// InstallUpdate installs the latest release over the app, only after codesign and Gatekeeper accept it as
// baton's notarized Developer ID build, then restarts baton. Any failure leaves the current app as it was.
// Polling and switching go on during the download and the checks, and stop only while the app is replaced and
// baton restarts. With an update already in place it only restarts.
func (a *App) InstallUpdate(ctx context.Context) error {
	if !a.updating.TryLock() {
		return errUpdateRunning
	}
	defer a.updating.Unlock()
	if err := a.saveBeforeRestart(); err != nil { // before the download, which would be for nothing
		return err
	}
	dir := filepath.Join(paths.Home(), "update")
	app, dst := "", ""
	var err error
	if !a.updated.Load() {
		if dst, err = a.updateTarget(); err == nil { // first: without a place to put it there is nothing to download
			a.logf("update: downloading")
			app, err = a.fetchUpdate(ctx, dir)
		}
	}
	if err == nil {
		a.ticking.Lock() // no tick until this process ends, or lives on without a restart
		defer a.ticking.Unlock()
		// Work: quitting, which launchd's SIGTERM starts too, waits until the app is in place, and for a switch from the
		// menu that waited for these locks meanwhile. A switch clicked later is refused.
		err = a.Work(func() error {
			if err := a.saveBeforeRestart(); err != nil { // again: polls went on during the download
				return err
			}
			unlock, err := a.replaceApp(ctx, app, dst)
			if err != nil {
				return err
			}
			defer unlock()
			os.RemoveAll(dir) // before the restart, which ends this process
			return a.restart(ctx)
		})
	}
	os.RemoveAll(dir)
	switch ue, ok := errors.AsType[updateErr](err); {
	case err == nil, err == errQuitting:
		return nil
	case ue == errUpdateRestart, ue == errUpdateUnsaved: // logged with the reason
		return ue
	default:
		a.logf("update: %v", err)
		if ok {
			return ue
		}
		return errUpdateFailed
	}
}

// saveBeforeRestart saves the refreshed logins only this process holds: a restart would lose them.
func (a *App) saveBeforeRestart() error {
	if err := a.saveAllUnsaved(); err != nil {
		a.logf("update: %v", err)
		return errUpdateUnsaved
	}
	return nil
}

// replaceApp puts app in place of the installed one ("" when that is done already; if anything fails the old app
// stays) and returns with the store lock and desktop.lock held, so neither the replacement nor the restart can cut
// off a switch that is already running. One that starts meanwhile waits for unlock, and quitting then waits for it.
// Until unlock, a.Store.Lock (so updateState too) would wait for itself.
// It fails with errUpdateBusy while a Desktop switch runs, which can take a minute.
//
// The lock order is ticking, busy (Work), the store lock, desktop.lock; the caller holds the first two. Nothing that
// holds the store lock waits for one of them: a switch from the menu waits for the store lock inside Work, so with a
// quit pending, taking busy after the store lock would deadlock. A Desktop switch takes the last two the other way
// round, which can't deadlock because desktop.lock is only ever tried, never waited for.
func (a *App) replaceApp(ctx context.Context, app, dst string) (unlock func(), err error) {
	unlockStore, err := a.Store.Lock()
	if err != nil {
		return nil, err
	}
	unlockDesktop, ok, err := a.Store.TryLock("desktop.lock")
	if err == nil && !ok {
		err = errUpdateBusy
	}
	if err != nil {
		unlockStore()
		return nil, err
	}
	unlock = func() {
		unlockDesktop()
		unlockStore()
	}
	if err = ctx.Err(); err == nil && app != "" {
		err = fsx.ReplaceDir(dst, func(tmp string) error { return fsx.CopyTree(app, tmp) })
	}
	if err != nil {
		unlock()
		return nil, err
	}
	a.updated.Store(true)
	return unlock, nil
}

// restart has launchd start the new version in place of this process. It returns nil when baton is quitting, and
// errUpdateRestart when this process lives on: launchctl failed, or launchd runs another copy than this one.
func (a *App) restart(ctx context.Context) error {
	if ctx.Err() != nil { // the user quit meanwhile: the next start is the new version
		a.logf("update installed")
		return nil
	}
	a.logf("update installed, restarting")
	done := make(chan error, 1)
	go func() { // launchctl may wait for this process to end, so quitting must not wait for launchctl
		_, err := a.runCmd(launchctl, "kickstart", "-k", guiDomain()+"/"+agentLabel)
		done <- err
	}()
	var err error
	select {
	case <-ctx.Done():
		return nil
	case err = <-done:
	case <-time.After(exitTimeout + a.restartGrace): // it waits for the old process to end
		err = errors.New("launchctl didn't answer")
	}
	if err == nil {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(a.restartGrace):
			err = errors.New("launchd didn't end this process")
		}
	}
	if ctx.Err() != nil {
		return nil // it ended just then: select picks any ready case
	}
	a.logf("update: restart: %v", err)
	return errUpdateRestart
}

// fetchUpdate downloads the latest release into dir and returns its app once every check passed.
func (a *App) fetchUpdate(ctx context.Context, dir string) (string, error) {
	rel, err := a.latest(ctx)
	if err != nil {
		return "", err
	}
	if !newer(rel.Tag, a.version) {
		return "", fmt.Errorf("latest release %q is not newer than %s", rel.Tag, a.version)
	}
	name := "baton-" + strings.TrimPrefix(rel.Tag, "v") + ".zip"
	i := slices.IndexFunc(rel.Assets, func(x ghAsset) bool { return x.Name == name })
	if i < 0 {
		return "", fmt.Errorf("release %s has no %s", rel.Tag, name)
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	zip := filepath.Join(dir, name)
	if err := a.download(ctx, rel.Assets[i].URL, zip); err != nil {
		return "", err
	}
	if err := extractUpdateZip(zip, dir); err != nil {
		return "", err
	}
	app := filepath.Join(dir, "baton.app")
	if err := a.verifyUpdate(ctx, app); err != nil {
		return "", err
	}
	if err := a.checkBundleVersion(ctx, app, rel.Tag); err != nil {
		return "", err
	}
	if err := a.checkMacOS(ctx, app); err != nil {
		return "", err
	}
	return app, nil
}

// checkBundleVersion refuses a signed app whose own version isn't the release tag or isn't newer than this baton,
// so an old genuine build can't be republished under a new tag to downgrade.
func (a *App) checkBundleVersion(ctx context.Context, app, tag string) error {
	out, err := a.runAll(ctx, "/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-",
		filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		return fmt.Errorf("read app version: %v: %s", err, strings.TrimSpace(string(out)))
	}
	v := strings.TrimSpace(string(out))
	if v != strings.TrimPrefix(tag, "v") || !newer(v, a.version) {
		return fmt.Errorf("app version %q doesn't match release %s newer than %s", v, tag, a.version)
	}
	return nil
}

// checkMacOS refuses an app that asks for a newer macOS than this Mac runs: it could leave the user without a
// baton that starts. When either version can't be read there is nothing to hold against the update.
func (a *App) checkMacOS(ctx context.Context, app string) error {
	out, err := a.runAll(ctx, "/usr/bin/plutil", "-extract", "LSMinimumSystemVersion", "raw", "-o", "-",
		filepath.Join(app, "Contents", "Info.plist"))
	need, ok := macOSVersion(out)
	if err != nil || !ok {
		return nil
	}
	out, err = a.runAll(ctx, "/usr/bin/sw_vers", "-productVersion")
	if have, ok := macOSVersion(out); err != nil || !ok || slices.Compare(have, need) >= 0 {
		return nil
	}
	return updateErr(fmt.Sprintf("The new version of baton needs macOS %d.%d or later, so baton stays on %s.", need[0], need[1], strings.TrimPrefix(a.version, "v")))
}

// macOSVersion parses "14", "14.1" or "14.1.2", a missing part being 0.
func macOSVersion(out []byte) ([]int, bool) {
	s := strings.TrimSpace(string(out))
	return semver(s + strings.Repeat(".0", max(0, 2-strings.Count(s, "."))))
}

func (a *App) download(ctx context.Context, url, dst string) error {
	resp, err := a.get(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxUpdateSize+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxUpdateSize {
		err = errors.New("download is too large")
	}
	return err
}

// verifyUpdate accepts app only if its signature is intact, it is signed by baton's team, and Gatekeeper accepts it
// as a notarized Developer ID app.
func (a *App) verifyUpdate(ctx context.Context, app string) error {
	// codesign checks the signature and the requirement itself, so nothing depends on parsing its output
	if out, err := a.runAll(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", "-R="+updateRequirement, app); err != nil {
		return fmt.Errorf("not baton signed by team %s: %v: %s", updateTeam, err, strings.TrimSpace(string(out)))
	}
	out, err := a.runAll(ctx, "/usr/sbin/spctl", "-a", "-t", "exec", "-vv", app)
	if err != nil || !strings.Contains(string(out), ": accepted") || !hasLine(out, "source=Notarized Developer ID") {
		return fmt.Errorf("Gatekeeper didn't accept it as notarized (%v): %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func hasLine(out []byte, line string) bool {
	return slices.Contains(strings.Split(strings.ReplaceAll(string(out), "\r", ""), "\n"), line)
}

// installedBundle is the baton.app this process runs from, so an app in ~/Applications or anywhere else is the one
// updated, not a second copy in /Applications.
func (a *App) installedBundle() (string, error) {
	if a.appPath != "" {
		return a.appPath, nil
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "", err
	}
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(exe))) // baton.app/Contents/MacOS/baton
	if filepath.Ext(bundle) != ".app" {
		return "", errUpdateBundle
	}
	return bundle, nil
}

// updateTarget is the installed app, once it is clear that baton can replace it there.
func (a *App) updateTarget() (string, error) {
	dst, err := a.installedBundle()
	if err == nil && syscall.Access(filepath.Dir(dst), 2) != nil { // W_OK
		err = errUpdateFolder
	}
	return dst, err
}

// runAll is runCmd with stderr in the output, for codesign and spctl, which report there. It gives up when ctx ends
// or after updateCheckLimit.
func (a *App) runAll(ctx context.Context, name string, args ...string) ([]byte, error) {
	if a.run != nil {
		return a.run(name, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, updateCheckLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second // a child holding the output pipe can't keep baton waiting
	return cmd.CombinedOutput()
}

// extractUpdateZip unpacks the archive into dir itself, so what is written is exactly what was checked. It refuses,
// before writing anything, an archive that could write outside baton.app or blow up: only plain files and folders
// under baton.app/, no symlinks, no absolute or ".." paths, bounded count and size.
func extractUpdateZip(path, dir string) error {
	r, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer r.Close()
	if len(r.File) > 1000 {
		return errors.New("update archive has too many files")
	}
	var total uint64
	for _, f := range r.File {
		name := strings.TrimSuffix(f.Name, "/")
		mode := f.Mode()
		if !strings.HasPrefix(name+"/", "baton.app/") || filepath.IsAbs(name) || filepath.Clean(name) != name ||
			slices.Contains(strings.Split(name, "/"), "..") || !(mode.IsRegular() || mode.IsDir()) {
			return fmt.Errorf("update archive has an unexpected entry %q", f.Name)
		}
		total += f.UncompressedSize64
	}
	if total > 4*maxUpdateSize {
		return errors.New("update archive is too large unpacked")
	}
	dirs := map[string]fs.FileMode{}
	for _, f := range r.File {
		p := filepath.Join(dir, strings.TrimSuffix(f.Name, "/"))
		if f.Mode().IsDir() {
			dirs[p] = f.Mode().Perm()
			if err := os.MkdirAll(p, 0o700); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := extractFile(f, p); err != nil {
			return err
		}
	}
	for p, perm := range dirs { // last, so a read-only folder doesn't block its own files
		if err := os.Chmod(p, perm); err != nil {
			return err
		}
	}
	return nil
}

func extractFile(f *zip.File, dst string) error {
	in, err := f.Open() // archive/zip fails the read if the data is longer than the header says
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // EXCL: a repeated name is refused
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(dst, f.Mode().Perm())
	}
	return err
}
