package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/systray"

	"github.com/DogukanK/baton/assets"
	"github.com/DogukanK/baton/internal/app"
	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/state"
)

// noIcon is not an image, so the status item drops its icon (systray has no call to clear it).
var noIcon = []byte{0}

// Menu is the menu bar. It is rebuilt from scratch after every tick and every click, but not while it is open.
type Menu struct {
	a     *app.App
	ctx   context.Context // Run's: ends when baton quits
	mu    sync.Mutex      // one rebuild at a time
	built bool            // a full menu is showing; guarded by mu
	ready atomic.Bool
	later atomic.Bool // a rebuild waits for the menu to close
}

func NewMenu(a *app.App) *Menu { return &Menu{a: a} }

// Run owns the main thread until the user quits or ctx ends.
func (m *Menu) Run(ctx context.Context) {
	m.ctx = ctx
	systray.Run(func() {
		watchMenu()
		if hasBundle() {
			buttons := func(now bool) {
				if now {
					m.do("switch Desktop now", m.desktopNow)
				} else {
					m.do("postpone", m.desktopLater)
				}
			}
			desktopButton.Store(&buttons)
			watchButtons()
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
	set, terr := m.a.Store.Settings()
	if err != nil || serr != nil || terr != nil {
		if m.built {
			return // keep the last good menu rather than show made-up defaults
		}
		systray.ResetMenu()
		systray.SetTitle("baton")
		systray.AddMenuItem("Can't read baton's data. See baton.log.", "").Disable()
		m.addQuit()
		return
	}
	src, hasSrc := m.a.HandoffSource()
	var convs []chats.Conversation
	var chatErr error
	var chatsState app.ChatsState
	if hasSrc {
		convs, chatsState, chatErr = m.a.MenuChats(src, m.Refresh)
	}

	systray.ResetMenu()
	update := m.a.UpdateAvailable(st)
	if update != "" {
		systray.SetTooltip("baton " + update + " is available")
		m.on(systray.AddMenuItem("Update baton to "+update, ""), "install update", func() error { return m.a.InstallUpdate(m.ctx) })
		systray.AddSeparator()
	} else {
		systray.SetTooltip("baton")
	}
	title := app.MenuTitle(rows)
	if title == "" {
		systray.SetTemplateIcon(assets.IconTemplate, assets.IconTemplate)
	} else {
		systray.SetTemplateIcon(noIcon, noIcon)
	}
	systray.SetTitle(app.UpdateTitle(title, update))
	addItems := func() {
		m.on(systray.AddMenuItem("Add the account Claude Code is logged in to", ""), "add", func() error {
			var acct state.Account
			err := m.a.Work(func() (err error) { acct, err = m.a.Add(ctx); return err })
			if err == nil {
				Notify(m.a.AddedText(acct))
			}
			return err
		})
	}
	if len(rows) == 0 {
		addItems()
		if m.a.CanImport() {
			m.on(systray.AddMenuItem("Import from claude-swap", ""), "import", func() error { return m.a.ImportFromMenu(m.ctx) })
		}
	}

	now := time.Now()
	srcName := ""
	for _, r := range rows {
		if r.Key == src {
			srcName = app.RowName(r)
		}
		row := systray.AddMenuItem(app.RowLabel(r), r.Email)
		sw := row.AddSubMenuItem("Switch to this account", "")
		if r.Active {
			sw.Disable()
		}
		m.on(sw, "switch", func() error { return m.switchTo(ctx, r.Key) })
		if s := app.ResetsLabel(r.Usage, now); s != "" {
			row.AddSubMenuItem(s, "").Disable()
		}
		toggle := "Disable from auto-switch"
		if r.Disabled {
			toggle = "Enable for auto-switch"
		}
		m.on(row.AddSubMenuItem(toggle, ""), "toggle account", func() error {
			return m.a.SetDisabledKey(r.Key, !r.Disabled)
		})
		m.on(row.AddSubMenuItem("Rename…", ""), "rename", func() error {
			name, ok := askText("Name for "+r.Email+" in the menu. Leave it empty to show the part of the email before the @.", r.Alias)
			if !ok {
				return nil
			}
			return m.a.SetAliasKey(r.Key, name)
		})
	}

	if len(rows) > 0 {
		addItems()
	}
	if len(rows) > 1 {
		systray.AddSeparator()
		m.on(systray.AddMenuItem("Switch to best", ""), "switch to best", func() error {
			k, err := m.a.BestTarget()
			if err != nil {
				return err
			}
			return m.switchTo(ctx, k)
		})
	}
	if st.PendingDesktop != nil && !st.DesktopDisabled {
		waiting := "Desktop switch waiting"
		if st.PendingReason != "" {
			waiting += ": " + st.PendingReason
		}
		systray.AddMenuItem(waiting, "").Disable()
		m.on(systray.AddMenuItem("Switch Desktop now", ""), "switch Desktop now", m.desktopNow)
		m.on(systray.AddMenuItem("Postpone Desktop switch 30 minutes", ""), "postpone", m.desktopLater)
	}
	if s := app.DesktopPausedLabel(st, m.a.DesktopUntested()); s != "" {
		systray.AddMenuItem(s, "").Disable()
	}
	if hasSrc {
		ho := systray.AddMenuItem("Continue a chat from "+srcName, "")
		switch {
		case chatsState == app.ChatsLoading:
			ho.AddSubMenuItem("Loading chats…", "").Disable()
		case chatsState == app.ChatsNone:
			m.on(ho.AddSubMenuItem("Load recent chats", ""), "load chats", func() error {
				m.a.WantChats()
				return nil
			})
		case chatErr != nil:
			m.on(ho.AddSubMenuItem("Couldn't load chats. Click to retry.", ""), "load chats", func() error {
				m.a.WantChats()
				return nil
			})
		case len(convs) == 0:
			ho.AddSubMenuItem("No chats yet", "").Disable()
		}
		for _, c := range convs {
			m.on(ho.AddSubMenuItem(app.ChatLabel(c), ""), "handoff", func() error {
				return m.a.Handoff(ctx, src, c.UUID)
			})
		}
	}

	systray.AddSeparator()
	m.on(systray.AddMenuItemCheckbox("Auto-switch", "", st.AutoSwitch), "auto-switch", func() error {
		return m.a.SetAutoSwitch(!st.AutoSwitch)
	})
	settings := systray.AddMenuItem("Settings", "")
	at := settings.AddSubMenuItem(fmt.Sprintf("Switch at %.0f%%", set.ThresholdPct), "")
	presets := []float64{80, 90, 95, 98}
	for _, pct := range presets {
		item := at.AddSubMenuItemCheckbox(fmt.Sprintf("%.0f%%", pct), "", set.ThresholdPct == pct)
		m.on(item, "threshold", func() error { return m.a.SetThreshold(pct) })
	}
	custom := "Custom…"
	if !slices.Contains(presets, set.ThresholdPct) {
		custom = fmt.Sprintf("Custom (%.0f%%)…", set.ThresholdPct)
	}
	m.on(at.AddSubMenuItemCheckbox(custom, "", !slices.Contains(presets, set.ThresholdPct)), "threshold", func() error {
		text, ok := askText("Switch to another account when usage reaches what percent? (20 to 100)", fmt.Sprintf("%.0f", set.ThresholdPct))
		if !ok {
			return nil
		}
		pct, err := app.ParseThreshold(text)
		if err != nil {
			return err
		}
		return m.a.SetThreshold(pct)
	})
	next := settings.AddSubMenuItem("Next account", "")
	for _, o := range []struct{ label, strategy string }{{"The one with the most room", engine.StrategyBest}, {"The next one in order", engine.StrategyOrder}} {
		on := set.Strategy == o.strategy || (o.strategy == engine.StrategyBest && set.Strategy != engine.StrategyOrder)
		m.on(next.AddSubMenuItemCheckbox(o.label, "", on), "strategy", func() error { return m.a.SetStrategy(o.strategy) })
	}
	settings.AddSeparator()
	m.on(settings.AddSubMenuItemCheckbox("Chat handoff (unofficial)", "", set.ChatHandoff), "chat handoff", func() error {
		return m.a.SetChatHandoff(!set.ChatHandoff)
	})
	m.on(settings.AddSubMenuItemCheckbox("Keep open sessions going", "", set.KeepSessions), "keep open sessions going", func() error {
		return m.a.SetKeepSessions(!set.KeepSessions)
	})
	m.on(settings.AddSubMenuItemCheckbox("Continue after a switch", "", set.AutoContinue), "auto-continue", func() error {
		return m.a.SetAutoContinue(!set.AutoContinue)
	})
	m.on(settings.AddSubMenuItemCheckbox("Install updates automatically", "", set.AutoUpdate), "auto-update", func() error {
		return m.a.SetAutoUpdate(!set.AutoUpdate)
	})
	settings.AddSeparator()
	m.on(settings.AddSubMenuItem("Open log", ""), "open log", func() error {
		return exec.Command("/usr/bin/open", app.LogPath()).Run()
	})
	m.on(settings.AddSubMenuItem("Run doctor", ""), "run doctor", runDoctor)
	m.on(settings.AddSubMenuItem("Check for updates", ""), "check for updates", func() error { return m.a.CheckUpdate(ctx, true) })
	systray.AddSeparator()
	m.addQuit()
	m.built = true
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
	quit := systray.AddMenuItem("Quit baton", "")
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

func (m *Menu) desktopLater() error { return m.a.PostponeDesktop(app.DesktopPostpone) }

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

// runDoctor opens Terminal on `<this binary> doctor`. The command reaches AppleScript as an argument.
func runDoctor() error {
	self, err := os.Executable()
	if err != nil {
		return errors.New("couldn't find the baton binary")
	}
	cmd := "'" + strings.ReplaceAll(self, "'", `'\''`) + "' doctor"
	return exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `tell application "Terminal"`,
		"-e", "activate", "-e", "do script (item 1 of argv)", "-e", "end tell", "-e", "end run", "--", cmd).Run()
}

// askText shows a small macOS dialog with a text field. ok is false when it is cancelled.
func askText(prompt, def string) (string, bool) {
	// Cancel makes display dialog fail, so osascript exits non-zero
	out, err := exec.Command("/usr/bin/osascript",
		"-e", "on run argv",
		"-e", `return text returned of (display dialog (item 1 of argv) default answer (item 2 of argv) with title "baton" buttons {"Cancel", "Save"} default button "Save")`,
		"-e", "end run", prompt, def).Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}
