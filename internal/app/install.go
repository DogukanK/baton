package app

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/packaging"
)

const (
	agentLabel = "dev.baton"
	launchctl  = "/bin/launchctl"

	// exitTimeout is how long launchd waits after SIGTERM before it kills baton. Its own default is 5 s, but quitting
	// waits for a switch that is under way: Desktop alone gets 30 s more to quit, before its login files are copied. Killed
	// there, Desktop would stay closed on half a login until baton runs again. install.sh and scripts/install.sh wait
	// a little longer than this for the old baton to end. macOS allows no more than a minute.
	exitTimeout = time.Minute
)

// runCmd runs an external command and returns its stdout. The child gets its own process group, so a Ctrl-C
// meant for baton never lands in the middle of, say, a cswap switch.
func (a *App) runCmd(name string, args ...string) ([]byte, error) {
	if a.run != nil {
		return a.run(name, args...)
	}
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Output()
}

func (a *App) home() string {
	if a.userHome != "" {
		return a.userHome
	}
	h, _ := os.UserHomeDir()
	return h
}

func (a *App) agentsDir() string { return filepath.Join(a.home(), "Library", "LaunchAgents") }

func guiDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// agentLoaded: launchd has label loaded in the user's GUI session.
func (a *App) agentLoaded(label string) bool {
	_, err := a.runCmd(launchctl, "print", guiDomain()+"/"+label)
	return err == nil
}

// bootoutRunning is launchctl bootout's exit code (macOS's EINPROGRESS) when the agent was told to stop but takes a
// while to end.
const bootoutRunning = 36

// bootout stops a loaded LaunchAgent, falling back to the old unload; one that isn't loaded is already stopped.
// The process may still be finishing what it is doing when this returns.
func (a *App) bootout(label, plist string) error {
	if !a.agentLoaded(label) {
		return nil
	}
	_, err := a.runCmd(launchctl, "bootout", guiDomain()+"/"+label)
	var ee interface{ ExitCode() int }
	if err == nil || (errors.As(err, &ee) && ee.ExitCode() == bootoutRunning) {
		return nil
	}
	if _, err := a.runCmd(launchctl, "unload", plist); err != nil {
		return fmt.Errorf("couldn't stop %s: %w", label, err)
	}
	return nil
}

// DoctorEnv points the doctor at the real machine.
func (a *App) DoctorEnv() doctor.Env {
	exe, _ := os.Executable()
	set, err := a.Store.Settings()
	return doctor.Env{SettingsErr: err, UnknownSettings: a.Store.UnknownSettings(), AutoContinue: set.AutoContinue, DesktopDir: paths.DesktopDir(), DesktopPlist: paths.DesktopInfoPlist(), ClaudeHome: paths.ClaudeHome(), KC: a.KC, Live: a.readLive, Client: a.Client, Loaded: a.agentLoaded, Exe: exe, BinDirs: a.cliDirs()}
}

// unstableBinary: exe sits in a temp or `go run` build dir that will vanish, so a LaunchAgent can't point at it.
func unstableBinary(exe string) bool {
	if strings.Contains(exe, "/go-build") {
		return true
	}
	for _, d := range []string{os.TempDir(), "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		if strings.HasPrefix(exe, filepath.Clean(d)+"/") {
			return true
		}
	}
	return false
}

// agentPlist is baton's LaunchAgent for exe.
func agentPlist(exe string) ([]byte, error) {
	t, err := template.New("plist").Parse(packaging.PlistTemplate)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, struct {
		Label, Exe, Log string
		ExitTimeOut     int
	}{agentLabel, exe, LogPath(), int(exitTimeout.Seconds())})
	return buf.Bytes(), err
}

var exitTimeOutKey = regexp.MustCompile(`\t<key>ExitTimeOut</key>\n\t<integer>\d+</integer>\n`)

// refreshAgent gives a LaunchAgent that an older baton wrote, without an exit timeout, the current one. An update
// replaces only the app, so nothing else would. launchd reads the file at the next login. A file that isn't exactly
// what baton wrote for exe is left alone.
func (a *App) refreshAgent(exe string) error {
	p := filepath.Join(a.agentsDir(), agentLabel+".plist")
	have, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	want, err := agentPlist(exe)
	if err != nil || !bytes.Equal(have, exitTimeOutKey.ReplaceAll(want, nil)) {
		return err
	}
	return fsx.WriteFileAtomic(p, want, 0o644)
}

// Install writes baton's LaunchAgent for exe (the resolved path of the running binary) and loads it.
func (a *App) Install(exe string) error {
	if strings.HasPrefix(exe, "/Volumes/") {
		return errors.New("baton is running from the disk image. Drag baton to Applications, then open it from there.")
	}
	if unstableBinary(exe) {
		return errors.New("this baton binary is in a temporary folder and will disappear. Install from the app bundle or a stable path (like /usr/local/bin), then run baton install again.")
	}
	plist, err := agentPlist(exe)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.agentsDir(), 0o755); err != nil {
		return err
	}
	p := filepath.Join(a.agentsDir(), agentLabel+".plist")
	if err := fsx.WriteFileAtomic(p, plist, 0o644); err != nil {
		return err
	}
	if a.agentLoaded(agentLabel) { // a reinstall replaces the loaded copy
		if err := a.bootout(agentLabel, p); err != nil {
			return err
		}
		a.waitDaemonGone()
	}
	// launchd may still be tearing down a copy just booted out: retry for about 5 s
	for range 12 {
		if _, err = a.runCmd(launchctl, "bootstrap", guiDomain(), p); err == nil {
			return nil
		}
		time.Sleep(400 * time.Millisecond)
	}
	// the old load can exit 0 without loading anything, so check
	if _, err2 := a.runCmd(launchctl, "load", "-w", p); err2 != nil || !a.agentLoaded(agentLabel) {
		return fmt.Errorf("launchctl couldn't load %s: %w", p, err)
	}
	return nil
}

// purgeWait is how long a purge or a reinstall waits for a stopped daemon to finish what it is doing: until after
// launchd has killed it.
var purgeWait = exitTimeout + 5*time.Second

// waitDaemonGone waits until no daemon runs. A new one started before that would find daemon.lock taken and end. One
// that outlasts purgeWait wasn't launchd's.
func (a *App) waitDaemonGone() {
	for deadline := time.Now().Add(purgeWait); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if unlock, ok, err := a.Store.TryLock("daemon.lock"); err != nil {
			return
		} else if ok {
			unlock()
			return
		}
	}
}

// lockForPurge waits until no daemon runs and nothing else is changing accounts, and keeps it that way until unlock:
// a poll or switch still under way would save a login in the Keychain after the purge.
func (a *App) lockForPurge() (unlock func(), err error) {
	for deadline := time.Now().Add(purgeWait); ; time.Sleep(200 * time.Millisecond) {
		daemon, ok, err := a.Store.TryLock("daemon.lock")
		if err != nil {
			return nil, err
		}
		if ok {
			store, err := a.Store.Lock()
			if err != nil {
				daemon()
				return nil, err
			}
			return func() { store(); daemon() }, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("baton is still running, so nothing was deleted. Quit baton from the menu bar, then run this again.")
		}
	}
}

// Uninstall stops and removes the LaunchAgent. purge also deletes ~/.baton and baton's own Keychain items;
// Claude Code's and Desktop's data stay, except for the setting SetKeepSessions added. ErrSettingStays: that one is still
// there, and all the rest is done.
func (a *App) Uninstall(purge bool) error {
	p := filepath.Join(a.agentsDir(), agentLabel+".plist")
	if err := a.bootout(agentLabel, p); err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err := a.undoKeepSessions(true)
	if err != nil { // no reason to stop here: the setting works without baton too
		a.logf("uninstall: keep open sessions going: %v", err)
	}
	var stays error
	b, rerr := os.ReadFile(filepath.Join(paths.ClaudeHome(), "settings.json"))
	there := bytes.Contains(b, []byte(doctor.AccountDialogEnv))
	st, serr := a.Store.State()
	if serr == nil { // State makes up for a file that is gone
		_, serr = os.Stat(filepath.Join(paths.Home(), "state.json"))
	}
	switch {
	case there && serr != nil:
		stays = fmt.Errorf("%w: baton can't tell whether it put that there (%w).", ErrSettingStays, serr)
	case err != nil && st.SessionsKept && (there || rerr != nil):
		stays = fmt.Errorf("%w: %w.", ErrSettingStays, err)
	}
	if !purge {
		return stays
	}
	home := paths.Home()
	if _, err := os.Stat(filepath.Join(home, "state.json")); filepath.Base(home) != ".baton" && err != nil {
		return fmt.Errorf("%s doesn't look like baton's folder, so it wasn't deleted", home)
	}
	unlock, err := a.lockForPurge()
	if err != nil {
		return err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	a.dropSignIns(0)
	for _, x := range accts {
		if err := codeauth.Forget(a.KC, x.Key); err != nil {
			return err
		}
	}
	// the first add's Keychain backup is named after its backups/<ts> folder
	ents, err := os.ReadDir(filepath.Join(home, "backups"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, e := range ents {
		if err := codeauth.ForgetItem(a.KC, "backup:"+e.Name()); err != nil {
			return err
		}
	}
	if err := fsx.RemoveAny(home); err != nil {
		return err
	}
	return stays
}
