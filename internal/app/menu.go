package app

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/l10n"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

const (
	chatLabelMax = 50
	menuChatShow = 10 * time.Minute
)

// ChatsState says what MenuChats has to show.
type ChatsState int

const (
	ChatsNone    ChatsState = iota // not asked for, or too old: the menu offers "Load recent chats"
	ChatsLoading                   // a fetch is running
	ChatsLoaded                    // a list or an error
)

// MenuChats lists from's chats for the menu without polling claude.ai: it fetches only when asked (WantChats, or a
// handoff offered after a Desktop switch), then shows that list for menuChatShow. It never waits: the fetch reads
// the Keychain, which macOS can hold on a prompt until somebody answers, and the poll loop must go on meanwhile.
// done is called when the fetch ends. One fetch runs at a time, so an open prompt isn't joined by a second one.
func (a *App) MenuChats(from state.AccountKey, done func()) ([]chats.Conversation, ChatsState, error) {
	a.mu.Lock()
	if a.wantChats && !a.chatsLoading {
		a.wantChats, a.chatsLoading = false, true
		go func() {
			a.loadChats(from)
			done()
		}()
	}
	loading := a.chatsLoading
	a.mu.Unlock()
	if loading {
		return nil, ChatsLoading, nil
	}
	if e, cached := a.cachedChats(from); cached && time.Since(e.at) < menuChatShow {
		return e.convs, ChatsLoaded, e.err
	}
	return nil, ChatsNone, nil
}

// loadChats fetches from's chats into the cache, where MenuChats finds them.
func (a *App) loadChats(from state.AccountKey) {
	_, err := a.RecentChats(context.Background(), from)
	a.mu.Lock()
	defer a.mu.Unlock()
	if errors.Is(err, context.DeadlineExceeded) { // not cached by RecentChats: show it, but let a click retry at once
		if a.chatCache == nil {
			a.chatCache = map[state.AccountKey]chatCacheEntry{}
		}
		a.chatCache[from] = chatCacheEntry{at: time.Now().Add(-chatCacheTTL), err: err}
	}
	a.chatsLoading = false
}

// WantChats makes the next menu build fetch the recent chats.
func (a *App) WantChats() {
	a.mu.Lock()
	a.wantChats = true
	a.mu.Unlock()
}

// shortName is the alias, else the local part of the email.
func shortName(alias, email string) string {
	if alias != "" {
		return alias
	}
	name, _, _ := strings.Cut(email, "@")
	return name
}

// names is what baton calls each account: shortName, or the full email when another account is called the same, with
// the account's number added when that is shared too (one login in two organizations). An alias stays as it is.
func names(accts []state.Account) map[state.AccountKey]string {
	short, emails := map[string]int{}, map[string]int{}
	for _, x := range accts {
		short[strings.ToLower(shortName(x.Alias, x.Email))]++
		emails[strings.ToLower(x.Email)]++
	}
	out := make(map[state.AccountKey]string, len(accts))
	for _, x := range accts {
		name := shortName(x.Alias, x.Email)
		if x.Alias == "" && short[strings.ToLower(name)] > 1 {
			name = x.Email
			if emails[strings.ToLower(x.Email)] > 1 {
				name += " #" + strconv.Itoa(x.Slot)
			}
		}
		out[x.Key] = name
	}
	return out
}

// RowName is the row's name in the menu; rows from List carry one that no other account has.
func RowName(r Row) string {
	if r.Name != "" {
		return r.Name
	}
	return shortName(r.Alias, r.Email)
}

// AccountName is RowName for a saved account.
func (a *App) AccountName(k state.AccountKey) string { return a.displayName(k) }

// DesktopElsewhere reports whether Claude Desktop is signed in to another account than x.
func DesktopElsewhere(x state.Account) bool {
	uuid, signedIn, err := desktop.LoginState(paths.DesktopDir())
	return err == nil && signedIn && uuid != "" && uuid != x.Key.AccountUUID
}

// AddedText is the notification after the menu adds an account.
func (a *App) AddedText(x state.Account) string {
	name := a.displayName(x.Key)
	switch {
	case x.HasDesktop:
	case DesktopElsewhere(x):
		return "Added " + name + " for Claude Code. Claude Desktop is on another account, so its login wasn't saved: sign Desktop in to this account and pick Add in baton's Settings."
	default:
		return "Added " + name + " for Claude Code. To add another, log in to Claude Code with it, then pick Add in baton's Settings."
	}
	return "Added " + name + ". To add another, log in to Claude Code with it, then pick Add in baton's Settings."
}

// MenuBar is the menu bar item: its text by the menubar setting, whether the icon stands before it, and what pointing at
// it tells. update is the version that waits to be installed, or "".
func MenuBar(rows []Row, show, update string, now time.Time) (title, tooltip string, icon bool) {
	title, tooltip = MenuTitle(rows, show), "baton"
	icon = title == "" || show == state.BarUsage // a bare number says too little
	if i := slices.IndexFunc(rows, func(r Row) bool { return r.Active }); i >= 0 {
		tooltip += ": " + strings.TrimSpace(strings.TrimPrefix(RowLabel(Row{Active: true, Name: RowName(rows[i]), Usage: rows[i].Usage}, now), "✓"))
	}
	if update != "" {
		if tooltip == "baton" {
			tooltip = ""
		} else {
			tooltip += "\n"
		}
		tooltip += "baton " + update + " is available"
	}
	return UpdateTitle(title, update), tooltip, icon
}

// MenuTitle is the menu bar's text by the menubar setting: the active account and its 5h usage (see mainWindow), or only
// one of them, "baton" when none is active, and "" when the icon says it all or there are no accounts.
func MenuTitle(rows []Row, show string) string {
	if len(rows) == 0 || show == state.BarIcon {
		return ""
	}
	for _, r := range rows {
		if !r.Active {
			continue
		}
		used := ""
		if name, w := mainWindow(r.Usage); w != nil {
			if used = pctLabel(w.Pct); name != "5h" {
				used = name + " " + used
			} else if show == state.BarBoth && r.Usage.SevenDay != nil {
				used += " · 7d " + pctLabel(r.Usage.SevenDay.Pct)
			}
		}
		if show == state.BarUsage {
			return used
		}
		return strings.TrimSpace(RowName(r) + " " + used)
	}
	if show == state.BarUsage {
		return ""
	}
	return "baton"
}

// UpdateTitle marks the menu bar title while update v waits to be installed, so it's seen without opening the menu.
func UpdateTitle(title, v string) string {
	if v == "" {
		return title
	}
	if title == "" {
		return "↑"
	}
	return title + " ↑"
}

// StatusLine is `baton statusline`'s text: `baton: personal 5h 42%` for the active Code account, or "" when
// none is active.
func StatusLine(rows []Row) string {
	for _, r := range rows {
		if !r.Active {
			continue
		}
		if name, w := mainWindow(r.Usage); w != nil {
			return "baton: " + RowName(r) + " " + name + " " + pctLabel(w.Pct)
		}
		return "baton: " + RowName(r)
	}
	return ""
}

// nearlyOut is the usage from which on a row says when the limit resets. It is about the label only.
const nearlyOut = 80

// RowLabel renders an account row: `✓ work  5h 92% (resets 14:30) · 7d 2%`. Inactive rows get an em space for the mark.
func RowLabel(r Row, now time.Time) string {
	mark := " "
	if r.Active {
		mark = "✓"
	}
	line := mark + " " + RowName(r)
	if ws := windowLabels(r.Usage, func(name string, w *state.Window) string {
		s := name + " " + pctLabel(w.Pct)
		if w.Pct >= nearlyOut && w.ResetsAt.After(now) {
			s += " (resets " + clockLabel(w.ResetsAt, now) + ")"
		}
		return s
	}); ws != "" {
		line += "  " + ws
	}
	if fs := flags(r); len(fs) > 0 {
		line += "  " + strings.Join(fs, " · ")
	}
	return line
}

// RowTip is what pointing at an account row tells: whose it is, when its limits reset, and what a click does.
func RowTip(r Row, now time.Time) string {
	tip := r.Email
	if s := ResetsLabel(r.Usage, now); s != "" {
		tip += "\n" + s
	}
	switch {
	case r.Unhealthy:
		tip += "\nClick to sign in again"
	case r.Active:
		tip += "\nClaude Code is on this account"
	default:
		tip += "\nClick to switch to it"
	}
	return tip
}

// AllFullLabel is the menu's line for when no account is under the switch point, else "": which one resets first, and when.
func AllFullLabel(rows []Row, set state.Settings, now time.Time) string {
	accts, us := []state.Account{}, map[state.AccountKey]state.Usage{}
	for _, r := range rows {
		if r.Unhealthy || r.Disabled && !r.Active { // baton doesn't go there
			continue
		}
		if r.Usage == nil || !engine.Exhausted(*r.Usage, set, now) {
			return ""
		}
		accts, us[r.Key] = append(accts, state.Account{Key: r.Key}), *r.Usage
	}
	if len(accts) < 2 {
		return "" // the row says it
	}
	k, at := earliestReset(accts, us, engine.SwitchPoint(set), now)
	if at.IsZero() {
		return "All accounts are nearly full"
	}
	i := slices.IndexFunc(rows, func(r Row) bool { return r.Key == k })
	return "All accounts are nearly full. First reset: " + RowName(rows[i]) + " at " + clockLabel(at, now)
}

// ResetsLabel renders `Resets: 5h in 4h 45m · 7d in 6d 18h`, or "" when no reset time is known.
func ResetsLabel(u *state.Usage, now time.Time) string {
	ws := windowLabels(u, func(name string, w *state.Window) string {
		if !w.ResetsAt.After(now) { // unknown, or already passed
			return ""
		}
		return name + " in " + countdown(w.ResetsAt.Sub(now))
	})
	if ws == "" {
		return ""
	}
	return "Resets: " + ws
}

// DesktopPaused is DesktopPausedLabel, or "" when baton is to leave Desktop alone anyway.
func (a *App) DesktopPaused(st state.State) string {
	if a.leavesDesktop() {
		return ""
	}
	return DesktopPausedLabel(st, a.DesktopUntested())
}

// DesktopPausedLabel is the menu note shown while a failed doctor check pauses Desktop switching, or while an
// untested Desktop version (untested, from DesktopUntested) pauses automatic Desktop switching; else "".
func DesktopPausedLabel(st state.State, untested string) string {
	switch {
	case st.DesktopDisabled:
		return "Desktop switching paused: the " + st.DesktopDisabledReason + " check failed. Run doctor."
	case untested != "":
		return "Automatic Desktop switching paused: " + untested
	}
	return ""
}

// ChatLabel renders a handoff chat as `Name · Dec 4`, shortening long names.
func ChatLabel(c chats.Conversation) string {
	name := strings.TrimSpace(c.Name)
	if name == "" {
		name = l10n.Text("Untitled chat")
	}
	if r := []rune(name); len(r) > chatLabelMax {
		name = strings.TrimSpace(string(r[:chatLabelMax-1])) + "…"
	}
	return name + " · " + c.UpdatedAt.Local().Format("Jan 2")
}

// HandoffSource is the account whose chats the menu offers: the one offered after the last Desktop switch,
// unless Desktop is back on it or it was removed since, else the other account whose Desktop snapshot was saved
// most recently.
func (a *App) HandoffSource() (state.AccountKey, bool) {
	if !a.chatHandoffOn() {
		return state.AccountKey{}, false
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return state.AccountKey{}, false
	}
	st, err := a.Store.State()
	if err != nil {
		return state.AccountKey{}, false
	}
	if k, ok := a.HandoffOffer(); ok && (st.ActiveDesktop == nil || k.AccountUUID != st.ActiveDesktop.AccountUUID) &&
		slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == k }) {
		return k, true
	}
	var best state.AccountKey
	var newest time.Time
	for _, x := range accts {
		uuid := x.Key.AccountUUID
		if (st.ActiveDesktop != nil && uuid == st.ActiveDesktop.AccountUUID) || !desktop.HasSnapshot(uuid) {
			continue
		}
		dir, err := desktop.SnapshotDir(uuid)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(dir); err == nil && fi.ModTime().After(newest) {
			best, newest = x.Key, fi.ModTime()
		}
	}
	return best, !newest.IsZero()
}
