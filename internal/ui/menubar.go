package ui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/systray"

	"github.com/DogukanK/baton/assets"
	"github.com/DogukanK/baton/internal/app"
	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/state"
)

// noIcon is not an image, so the status item drops its icon (systray has no call to clear it).
var noIcon = []byte{0}

// Menu is the menu bar. It is rebuilt from scratch after every tick and every click, but not while it is open. The
// Settings window gets its values with it.
type Menu struct {
	a     *app.App
	ctx   context.Context // Run's: ends when baton quits
	mu    sync.Mutex      // one rebuild at a time
	built bool            // a full menu is showing; guarded by mu
	ready atomic.Bool
	later atomic.Bool       // a rebuild waits for the menu to close
	tabs  []app.SettingsTab // the last ones the Settings window got; guarded by mu
	keys  string            // the shortcut that is set; guarded by mu
	picks chan pick         // what the user picks in the Settings window, saved one after the other
}

// pick is a new value for the setting called name.
type pick struct{ name, value string }

func NewMenu(a *app.App) *Menu { return &Menu{a: a, picks: make(chan pick, 100)} }

// Run owns the main thread until the user quits or ctx ends.
func (m *Menu) Run(ctx context.Context) {
	m.ctx = ctx
	systray.Run(func() {
		watchMenu()
		go m.savePicks()
		act, check := m.settingsAct, func(name, value string) string { return tr(m.a.CheckTyped(name, value)) }
		settingsAct.Store(&act)
		settingsCheck.Store(&check)
		best := func() { m.do("switch to best", m.switchToBestAndTell) }
		hotkey.Store(&best)
		openWithApp()
		if hasBundle() {
			buttons := m.noticeButton
			noticeButton.Store(&buttons)
			watchButtons(m.a.LaterButton())
		}
		systray.SetTooltip("baton")
		m.ready.Store(true)
		go func() {
			<-ctx.Done()
			systray.Quit()
		}()
		m.Refresh()
	}, nil)
}

func (m *Menu) Refresh() {
	if !m.ready.Load() {
		return
	}
	if menuOpen() {
		m.refreshOnceClosed()
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx := context.Background()
	rows, err := m.a.List()
	st, serr := m.a.Store.State()
	cfg, mistake := m.a.Config()
	if err != nil || serr != nil {
		if m.built {
			updateSettings(m.tabs) // a control there changes with the click, also when nothing could be saved
			return                 // keep the last good menu rather than show made-up defaults
		}
		systray.ResetMenu()
		systray.SetTitle("baton")
		systray.AddMenuItem(tr("Can't read baton's data. See baton.log."), "").Disable()
		m.addQuit()
		return
	}
	// with a mistake in the settings, cfg has the defaults: the language stays what it was
	if mistake == nil && SetLanguage(cfg.Language) && hasBundle() {
		watchButtons(m.a.LaterButton()) // their titles
	}
	m.tabs = m.a.SettingsTabs(rows, cfg, st, mistake)
	updateSettings(m.tabs) // first: rebuilding the menu can take half a second
	if cfg.Shortcut != m.keys {
		if m.keys = cfg.Shortcut; !setHotkey(m.keys) {
			x, _ := state.FindSetting("shortcut")
			m.a.Report("shortcut", errors.New("baton couldn't take the shortcut "+x.Shown(cfg)+". Another app may have it: pick other keys in baton's Settings."))
		}
	}
	src, hasSrc := m.a.HandoffSource()
	var convs []chats.Conversation
	var chatErr error
	var chatsState app.ChatsState
	if hasSrc {
		convs, chatsState, chatErr = m.a.MenuChats(src, m.Refresh)
	}

	systray.ResetMenu()
	now := time.Now()
	update := m.a.UpdateAvailable(st)
	if update != "" {
		m.on(systray.AddMenuItem(tr("Update baton to "+update), ""), "install update", func() error { return m.a.InstallUpdate(m.ctx) })
		systray.AddSeparator()
	}
	title, tooltip, icon := app.MenuBar(rows, cfg.MenuBar, update, now)
	if icon {
		systray.SetTemplateIcon(assets.IconTemplate, assets.IconTemplate)
	} else {
		systray.SetTemplateIcon(noIcon, noIcon)
	}
	systray.SetTitle(app.LocalTitle(title))
	systray.SetTooltip(tr(tooltip))
	addItem := func() {
		m.on(systray.AddMenuItem(tr("Add the account Claude Code is logged in to"), ""), "add", m.addAccount)
	}
	if len(rows) == 0 {
		addItem()
		if m.a.CanImport() {
			m.on(systray.AddMenuItem(tr("Import from claude-swap"), ""), "import", func() error { return m.a.ImportFromMenu(m.ctx) })
		}
	}

	srcName := ""
	for _, r := range rows {
		if r.Key == src {
			srcName = app.RowName(r)
		}
		row := systray.AddMenuItem(tr(app.RowLabel(r, now)), tr(app.RowTip(r, now)))
		switch {
		case r.Unhealthy:
			m.on(row, "sign in", func() error { return m.signIn(r.Key) })
		case !r.Active:
			m.on(row, "switch", func() error { return m.switchTo(ctx, r.Key) })
		}
	}
	if s := app.AllFullLabel(rows, cfg.Settings, now); s != "" {
		systray.AddMenuItem(tr(s), "").Disable()
	}

	if len(rows) == 1 { // from two on it is in the Settings window
		addItem()
	}
	if len(rows) > 1 {
		systray.AddSeparator()
		m.on(systray.AddMenuItem(tr("Switch to best"), ""), "switch to best", func() error {
			_, err := m.switchToBest()
			return err
		})
	}
	if st.PendingDesktop != nil && !st.DesktopDisabled {
		waiting := "Desktop switch waiting"
		if st.PendingReason != "" {
			waiting += ": " + st.PendingReason
		}
		w := systray.AddMenuItem(tr(waiting), "")
		m.on(w.AddSubMenuItem(tr("Switch Desktop now"), ""), "switch Desktop now", m.desktopNow)
		m.on(w.AddSubMenuItem(tr("Postpone "+state.Words(cfg.Postpone)), ""), "postpone", m.desktopLater)
	}
	if s := m.a.DesktopPaused(st); s != "" {
		systray.AddMenuItem(tr(s), "").Disable()
	}
	if hasSrc {
		ho := systray.AddMenuItem(tr("Continue a chat from "+srcName), "")
		switch {
		case chatsState == app.ChatsLoading:
			ho.AddSubMenuItem(tr("Loading chats…"), "").Disable()
		case chatsState == app.ChatsNone:
			m.on(ho.AddSubMenuItem(tr("Load recent chats"), ""), "load chats", func() error {
				m.a.WantChats()
				return nil
			})
		case chatErr != nil:
			m.on(ho.AddSubMenuItem(tr("Couldn't load chats. Click to retry."), ""), "load chats", func() error {
				m.a.WantChats()
				return nil
			})
		case len(convs) == 0:
			ho.AddSubMenuItem(tr("No chats yet"), "").Disable()
		}
		for _, c := range convs {
			m.on(ho.AddSubMenuItem(app.LocalChat(app.ChatLabel(c)), ""), "handoff", func() error {
				return m.a.Handoff(ctx, src, c.UUID)
			})
		}
	}

	systray.AddSeparator()
	label, tip, on, click := app.AutoSwitchItem(cfg, mistake)
	auto := systray.AddMenuItemCheckbox(tr(label), tr(tip), on)
	if click {
		m.on(auto, "autoswitch", func() error { return m.a.Configure("autoswitch", map[bool]string{true: "off", false: "on"}[on]) })
	} else {
		auto.Disable()
	}
	m.on(systray.AddMenuItem(tr("Settings…"), ""), "settings", func() error { showSettings(); return nil })
	systray.AddSeparator()
	m.addQuit()
	m.built = true
}

// settingsAct is what the user did in the Settings window: a button there, or a new value for the setting called name.
func (m *Menu) settingsAct(name, value string) {
	if act, k, ok := app.CutAccountAct(name); ok {
		f := func() error { return m.a.AccountAct(act, k, value) }
		if act == app.ActSignIn {
			f = func() error { return m.signIn(k) }
		}
		go m.do(act, f)
		return
	}
	var f func() error
	switch name {
	default:
		m.picks <- pick{name, value}
		return
	case app.ActAdd:
		f = m.addAccount
	case app.ActCheckUpdate:
		f = func() error { return m.a.CheckUpdate(m.ctx, true) }
	case app.ActDoctor:
		f = func() error {
			m.a.RunChecks(m.ctx, m.Refresh)
			return nil
		}
	case app.ActOpenLog:
		f = func() error { return exec.Command("/usr/bin/open", app.LogPath()).Run() }
	case app.ActOpenSettings:
		f = m.a.OpenSettingsFile
	case app.ActReset:
		f = m.a.ResetConfig
	}
	go m.do(name, f)
}

// savePicks saves the picks in the order they were made, so the last one counts. The window hears of it after the last.
func (m *Menu) savePicks() {
	for p := range m.picks {
		if err := m.a.Configure(p.name, p.value); err != nil && m.ctx.Err() == nil {
			m.a.Report(p.name, err)
		}
		if len(m.picks) == 0 {
			m.Refresh()
		}
	}
}

// noticeButton is what the user clicked in a notification; info is what the notification was about.
func (m *Menu) noticeButton(button, info string) {
	switch button {
	case nowButton:
		m.do("switch Desktop now", m.desktopNow)
	case laterButton:
		m.do("postpone", m.desktopLater)
	case signInButton:
		var k state.AccountKey
		if k.UnmarshalText([]byte(info)) == nil {
			m.do("sign in", func() error { return m.signIn(k) })
		}
	case backButton:
		var from, to state.AccountKey
		f, t, _ := strings.Cut(info, " ")
		if from.UnmarshalText([]byte(f)) == nil && to.UnmarshalText([]byte(t)) == nil {
			m.do("switch back", func() error { return m.switchBack(from, to) })
		}
	}
}

// signIn opens Terminal, where the user gets account k a new login.
func (m *Menu) signIn(k state.AccountKey) error {
	n, err := m.a.Slot(k)
	if err != nil {
		return err
	}
	return runInTerminal("login", strconv.Itoa(n))
}

// addAccount saves the account Claude Code is logged in to.
func (m *Menu) addAccount() error {
	var acct state.Account
	err := m.a.Work(func() (err error) { acct, err = m.a.Add(context.Background()); return err })
	if err == nil {
		Notify(m.a.AddedText(acct))
	}
	return err
}

// refreshOnceClosed rebuilds the menu when the user has closed it: a rebuild removes every item, so it would close the
// submenu they are in and move the rows under the pointer. It returns at once, so the poll loop goes on.
func (m *Menu) refreshOnceClosed() {
	if !m.later.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for menuOpen() {
			time.Sleep(100 * time.Millisecond)
		}
		m.later.Store(false)
		m.Refresh()
	}()
}

func (m *Menu) addQuit() {
	quit := systray.AddMenuItem(tr("Quit baton"), "")
	go func() {
		if _, ok := <-quit.ClickedCh; ok {
			systray.Quit()
		}
	}()
}

// on runs f in its own goroutine for each click, reports a failure (App.Work logs one that comes after Quit), then
// rebuilds the menu. Quit doesn't wait for f, so an f that must not be cut off (a switch) goes through App.Work; one
// that waits for the user must not.
// The listener ends when the next rebuild removes the item (systray closes ClickedCh).
func (m *Menu) on(item *systray.MenuItem, action string, f func() error) {
	go func() {
		for range item.ClickedCh {
			go m.do(action, f)
		}
	}()
}

// do is one click: see on.
func (m *Menu) do(action string, f func() error) {
	if err := f(); err != nil && m.ctx.Err() == nil {
		m.a.Report(action, err)
	}
	m.Refresh()
}

// desktopNow makes the Desktop switch that waits, without waiting for anything.
func (m *Menu) desktopNow() error {
	return m.a.Work(func() error {
		_, _, err := m.a.TryDesktop(m.ctx, true) // m.ctx: Desktop gets less time to quit once baton has to
		return err
	})
}

func (m *Menu) desktopLater() error { return m.a.PostponeDesktop() }

// switchToBest is switchTo the account with the most room.
func (m *Menu) switchToBest() (state.AccountKey, error) {
	k, err := m.a.BestTarget()
	if err != nil {
		return k, err
	}
	return k, m.switchTo(context.Background(), k)
}

// switchToBestAndTell is for the shortcut: nobody sees the menu then.
func (m *Menu) switchToBestAndTell() error {
	k, err := m.switchToBest()
	if err == nil {
		Notify("Claude Code is on " + m.a.AccountName(k) + " now.")
	}
	return err
}

// switchBack undoes the automatic switch from one account to the other.
func (m *Menu) switchBack(from, to state.AccountKey) error {
	return m.a.Work(func() error {
		if err := m.a.SwitchBack(context.Background(), from, to); err != nil {
			return err
		}
		Notify("Claude Code is back on " + m.a.AccountName(from) + ". baton leaves it again once it's used up.")
		if m.ctx.Err() != nil { // like switchTo
			return nil
		}
		_, _, err := m.a.TryDesktop(m.ctx, false)
		return err
	})
}

// switchTo moves Code now and Desktop when the restart rule allows, like `baton switch`.
func (m *Menu) switchTo(ctx context.Context, k state.AccountKey) error {
	return m.a.Work(func() error {
		if err := m.a.SwitchCode(ctx, k); err != nil {
			return err
		}
		if m.ctx.Err() != nil { // baton quit meanwhile; the Desktop switch stays pending for the next start
			return nil
		}
		_, _, err := m.a.TryDesktop(m.ctx, false)
		return err
	})
}

// runInTerminal opens Terminal on `<this binary> <args>`. The command reaches AppleScript as an argument.
func runInTerminal(args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return errors.New("couldn't find the baton binary")
	}
	cmd := "'" + strings.ReplaceAll(self, "'", `'\''`) + "' " + strings.Join(args, " ") // the words are baton's own
	return exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `tell application "Terminal"`,
		"-e", "activate", "-e", "do script (item 1 of argv)", "-e", "end tell", "-e", "end run", "--", cmd).Run()
}
