package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

var (
	errLoggedOut = errors.New("Claude Code isn't logged in. Run claude, then /login, and try again.")
	errExpired   = errors.New("Your Claude Code login looks expired. Run any claude command once so it refreshes, then run baton add again.")
	// errLoginChanged: another login landed while Add asked whose the first one was.
	errLoginChanged = errors.New("Claude Code's login changed while baton was saving it. Run baton add again.")
	errSwapped      = errors.New("A previous switch was interrupted and baton can't tell which account Claude Code is on. Log in again with `claude /login`, then run `baton add`. (Details: ~/.baton/swap-journal.json)")
)

// Add captures the live Claude Code login (and Desktop's, when it is the same account). It never refreshes
// the live token: that would rotate the refresh token Claude Code itself holds.
// Desktop may be running: its login is saved as it is now, and the next switch re-saves it after a clean quit.
func (a *App) Add(ctx context.Context) (state.Account, error) {
	a.checkLogin(false)
	live, interrupted, err := a.settleLogin()
	if interrupted != nil && !errors.Is(interrupted, codeauth.ErrSwapInterrupted) {
		return state.Account{}, interrupted
	}
	if errors.Is(err, keychain.ErrNotFound) {
		return state.Account{}, errLoggedOut
	}
	if err != nil {
		return state.Account{}, err
	}
	if oauth.NeedsRefresh(live.Creds, time.Now()) {
		return state.Account{}, errExpired
	}
	email, acctUUID, orgUUID, orgName, err := a.Client.Profile(ctx, live.Creds.AccessToken)
	if err != nil && interrupted != nil {
		return state.Account{}, errSwapped
	}
	if errors.Is(err, oauth.ErrUnauthorized) {
		return state.Account{}, errExpired
	}
	if err != nil {
		return state.Account{}, err
	}
	// the token says who it belongs to; ~/.claude.json can be stale (a /login cut short, another switcher), and filing
	// the token under the wrong account would later log that account in as someone else
	if (acctUUID != "" && acctUUID != live.Key.AccountUUID) || (orgUUID != "" && orgUUID != live.Key.OrgUUID) {
		return state.Account{}, fmt.Errorf("%w: ~/.claude.json names another account than the login does. Run claude, then /login, and try again.", codeauth.ErrForeignLogin)
	}
	if interrupted != nil && (acctUUID != live.Key.AccountUUID || orgUUID != live.Key.OrgUUID) { // empty ids can't vouch
		return state.Account{}, errSwapped
	}
	if email == "" {
		email = live.Email
	}

	unlock, err := a.Store.Lock()
	if err != nil {
		return state.Account{}, err
	}
	defer unlock()
	// The profile request ran without the lock: only the login it vouched for may be saved.
	if now, err := codeauth.ReadLive(a.KC); err != nil || now.Key != live.Key || now.Creds.RefreshToken != live.Creds.RefreshToken {
		return state.Account{}, errLoginChanged
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return state.Account{}, err
	}
	st, err := a.Store.State()
	if err != nil {
		return state.Account{}, err
	}
	if interrupted != nil { // under the store lock: no switch can be writing a new journal
		if err := codeauth.DropJournal(); err != nil {
			return state.Account{}, err
		}
	}
	first := len(accts) == 0
	if first {
		if err := a.backup(); err != nil {
			return state.Account{}, fmt.Errorf("backup: %w", err)
		}
	}
	if err := codeauth.Replace(a.KC, live.Key, live.Creds); err != nil {
		return state.Account{}, err
	}
	clearUnsaved(live.Key) // the Keychain now holds this account's newest login
	uuid := live.Key.AccountUUID
	captured, err := a.captureDesktop(uuid)
	if err != nil {
		return state.Account{}, err
	}

	idx, maxSlot := -1, 0
	for i, x := range accts {
		maxSlot = max(maxSlot, x.Slot)
		if x.Key == live.Key {
			idx = i
		}
	}
	if idx < 0 {
		// Desktop's login is per account: another organization has the same one, working or not.
		others := slices.DeleteFunc(slices.Clone(accts), func(x state.Account) bool { return x.Key.AccountUUID != uuid })
		has := slices.ContainsFunc(others, func(x state.Account) bool { return x.HasDesktop }) || len(others) == 0 && desktop.HasSnapshot(uuid)
		accts = append(accts, state.Account{Slot: maxSlot + 1, Key: live.Key, HasDesktop: has})
		idx = len(accts) - 1
	}
	acct := &accts[idx]
	acct.Email, acct.OrgName, acct.OAuthAccount = email, orgName, live.OAuthAccount
	acct.HasCode = true
	acct.Unhealthy, acct.RefreshFailures = false, 0 // the profile request just showed the login works
	if captured && !st.DesktopSignedOut(uuid) {     // a snapshot alone may hold a login that stopped working
		setDesktop(accts, uuid, true)
	}
	if err := a.Store.SaveAccounts(accts); err != nil {
		return state.Account{}, err
	}
	// Claude Code is on this account now, whatever baton thought: an inactive account's token gets refreshed,
	// and refreshing this one would rotate the refresh token Claude Code holds.
	k := live.Key
	st.ActiveCode, st.Switching = &k, nil
	if first {
		st.AutoSwitch = true // on by default (README); a later toggle in the menu or `baton config` sticks
	}
	if captured {
		st.ActiveDesktop = &k
		if st.PendingDesktop != nil && *st.PendingDesktop == k { // Desktop is already there, like commitDesktop
			st.ClearPending()
		}
	}
	if err := a.Store.SaveState(st); err != nil {
		return state.Account{}, err
	}
	return *acct, nil
}

// settleLogin reads Claude Code's login under the store lock, after finishing a switch that was cut off and putting a
// ~/.claude.json left behind a saved login right. interrupted is Recover's error: an interrupted swap can't tell which
// account Claude Code is on, but the token's own profile can.
func (a *App) settleLogin() (live codeauth.Live, interrupted, err error) {
	unlock, err := a.Store.Lock()
	if err != nil {
		return codeauth.Live{}, nil, err
	}
	defer unlock()
	interrupted = codeauth.Recover(a.KC)
	live, err = a.readLive()
	if errors.Is(err, codeauth.ErrForeignLogin) {
		live, err = a.fixClaudeJSON(err, false)
	}
	return live, interrupted, err
}

// captureDesktop saves Desktop's login for uuid when Desktop is signed in to that account. It skips the capture,
// with a note, while a Desktop switch holds desktop.lock: those files are changing under it. A login that can't be
// copied never fails the add: Claude Code's is saved by then.
func (a *App) captureDesktop(uuid string) (bool, error) {
	if cur, _ := desktop.CurrentAccountUUID(); cur != uuid {
		return false, nil
	}
	unlock, ok, err := a.Store.TryLock("desktop.lock")
	if err != nil {
		return false, err
	}
	if !ok {
		a.tell("Claude Desktop is switching right now, so its login wasn't saved. Run baton add again in a minute.")
		return false, nil
	}
	defer unlock()
	switch err := desktop.SaveLive(uuid); {
	case err == nil:
		return true, nil
	case errors.Is(err, desktop.ErrNotLoggedIn), errors.Is(err, desktop.ErrForeignLogin):
		return false, nil
	case errors.Is(err, desktop.ErrInUse) && desktop.HasSnapshot(uuid):
		a.tell("Claude Desktop is busy, so baton kept the Desktop login it saved before. If you signed Desktop in again since, quit it and run baton add again.")
		return true, nil // Desktop is on this account, and a switch away saves it again
	default:
		a.logf("save Claude Desktop's login: %v", err)
		a.tell("baton couldn't copy Claude Desktop's login, so it wasn't saved. Quit Claude Desktop and run baton add again.")
		return false, nil
	}
}

// backup is the one-time safety copy of both logins, taken before baton changes anything.
func (a *App) backup() error {
	ts := time.Now().UTC().Format(time.RFC3339)
	if err := codeauth.BackupLive(a.KC, "backup:"+ts); err != nil {
		return err
	}
	return desktop.BackupLogin(filepath.Join(paths.Home(), "backups", ts, "desktop"))
}

type Row struct {
	Slot       int              `json:"slot"`
	Email      string           `json:"email"`
	OrgName    string           `json:"org"`
	Alias      string           `json:"alias,omitempty"`
	Active     bool             `json:"active"`
	Disabled   bool             `json:"disabled"`
	HasCode    bool             `json:"hasCode"`
	HasDesktop bool             `json:"hasDesktop"`
	Unhealthy  bool             `json:"unhealthy"`
	Usage      *state.Usage     `json:"usage,omitempty"`
	Stale      string           `json:"stale,omitempty"` // like "usage not updated in 45m" when reads keep failing
	Key        state.AccountKey `json:"-"`
	Name       string           `json:"-"` // what the menu and the status line call it, see names
	showOrg    bool             // another account has the same email: FormatRow adds the organization
}

// shown is usage as the rows show it at now: a window whose reset has passed is back at 0%, as the switching
// logic counts it, instead of repeating the last reading until the next one comes in.
func shown(u state.Usage, now time.Time) state.Usage {
	for _, w := range []**state.Window{&u.FiveHour, &u.SevenDay} {
		if *w != nil && !(*w).ResetsAt.IsZero() && !(*w).ResetsAt.After(now) {
			*w = &state.Window{Pct: 0, ResetsAt: (*w).ResetsAt}
		}
	}
	u.Models = slices.Clone(u.Models)
	for i, m := range u.Models {
		if !m.ResetsAt.IsZero() && !m.ResetsAt.After(now) {
			u.Models[i].Pct = 0
		}
	}
	return u
}

// pctLabel rounds down, so a label never shows the switch point before the account reaches it.
func pctLabel(p float64) string { return strconv.Itoa(int(math.Floor(p))) + "%" }

// List returns accounts with stored usage; it never hits the network.
func (a *App) List() ([]Row, error) {
	accts, err := a.Store.Accounts()
	if err != nil {
		return nil, err
	}
	st, err := a.Store.State()
	if err != nil {
		return nil, err
	}
	us, err := a.Store.Usage()
	if err != nil {
		return nil, err
	}
	now := a.clock()
	rows, name := make([]Row, 0, len(accts)), names(accts)
	for _, x := range accts {
		r := Row{Slot: x.Slot, Email: x.Email, OrgName: x.OrgName, Alias: x.Alias, Disabled: x.Disabled,
			HasCode: x.HasCode, HasDesktop: x.HasDesktop, Unhealthy: x.Unhealthy, Key: x.Key, Name: name[x.Key],
			showOrg: slices.ContainsFunc(accts, func(o state.Account) bool { return o.Key != x.Key && strings.EqualFold(o.Email, x.Email) }),
			Active:  st.ActiveCode != nil && *st.ActiveCode == x.Key}
		if u, ok := us[x.Key]; ok {
			u = shown(u, now)
			r.Usage = &u
			if u.Err != "" && !u.FetchedAt.IsZero() && now.Sub(u.FetchedAt) >= staleAfter {
				r.Stale = "usage not updated in " + countdown(now.Sub(u.FetchedAt))
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// Status is the list plus where Code and Desktop currently are.
type Status struct {
	ActiveCode    string `json:"activeCode,omitempty"`
	CodeNote      string `json:"codeNote,omitempty"` // why ActiveCode is empty although baton had an account there
	ActiveDesktop string `json:"activeDesktop,omitempty"`
	AutoSwitch    bool   `json:"autoSwitch"`
	PendingReason string `json:"pendingReason,omitempty"`
	DesktopPaused string `json:"desktopPaused,omitempty"` // why Desktop switching is paused; no switch is pending then
	AutoUpdate    bool   `json:"autoUpdate"`
	Update        string `json:"updateAvailable,omitempty"` // a newer release not installed yet, like "1.3.0"
	Accounts      []Row  `json:"accounts"`
}

func (a *App) Status() (Status, error) {
	rows, err := a.List()
	if err != nil {
		return Status{}, err
	}
	st, err := a.Store.State()
	if err != nil {
		return Status{}, err
	}
	s := Status{AutoSwitch: st.AutoSwitch, PendingReason: st.PendingReason, AutoUpdate: a.autoUpdateOn(), Update: a.UpdateAvailable(st), Accounts: rows}
	if st.DesktopDisabled { // like the menu: the pending switch can't happen, so say why
		s.PendingReason, s.DesktopPaused = "", DesktopPausedLabel(st, "")
	}
	on := st.ActiveCode
	if on != nil { // without a daemon nothing has followed a /login or a logout since the last command
		switch live, err := a.liveCode(); {
		case errors.Is(err, keychain.ErrNotFound):
			on, s.CodeNote = nil, "Claude Code isn't logged in."
		case err == nil && !slices.ContainsFunc(rows, func(r Row) bool { return r.Key == live }):
			on, s.CodeNote = nil, "Claude Code is logged in to an account that isn't saved in baton. Run baton add to save it."
		case err == nil:
			on = &live
		}
	}
	for i := range rows {
		r := &rows[i]
		r.Active = on != nil && r.Key == *on
		if r.Active {
			s.ActiveCode = r.Email
		}
		if st.ActiveDesktop != nil && r.Key == *st.ActiveDesktop {
			s.ActiveDesktop = r.Email
		}
	}
	return s, nil
}

// FormatRow renders `✓ 3  work  me@x.com  5h 2% (4h 45m) · 7d 2% (6d 18h)`; countdowns are computed from now.
func FormatRow(r Row, now time.Time) string {
	mark := " "
	if r.Active {
		mark = "✓"
	}
	parts := []string{fmt.Sprintf("%s %d", mark, r.Slot)}
	if r.Alias != "" {
		parts = append(parts, r.Alias)
	}
	email := r.Email
	if r.showOrg && r.OrgName != "" {
		email += " (" + r.OrgName + ")"
	}
	parts = append(parts, email)
	line := strings.Join(parts, "  ")
	if ws := windowLabels(r.Usage, func(name string, w *state.Window) string {
		if !w.ResetsAt.After(now) { // unknown or already passed: no countdown to show
			return name + " " + pctLabel(w.Pct)
		}
		return fmt.Sprintf("%s %s (%s)", name, pctLabel(w.Pct), countdown(w.ResetsAt.Sub(now)))
	}); ws != "" {
		line += "  " + ws
	}
	var flags []string
	if r.Disabled {
		flags = append(flags, "auto-switch off")
	}
	if r.Unhealthy {
		flags = append(flags, "needs sign-in")
	} else if r.Stale != "" {
		flags = append(flags, r.Stale)
	}
	if len(flags) > 0 {
		line += "  " + strings.Join(flags, " · ")
	}
	return line
}

// windowLabels renders u's 5h and 7d windows, and those of models in use, with f, joined by " · "; f returning ""
// skips a window.
func windowLabels(u *state.Usage, f func(name string, w *state.Window) string) string {
	if u == nil {
		return ""
	}
	var ws []string
	add := func(name string, w *state.Window) {
		if w != nil {
			if s := f(name, w); s != "" {
				ws = append(ws, s)
			}
		}
	}
	add("5h", u.FiveHour)
	add("7d", u.SevenDay)
	for _, m := range u.Models {
		if m.Pct > 0 || u.SevenDay == nil {
			add(m.Name, &m.Window)
		}
	}
	return strings.Join(ws, " · ")
}

// mainWindow is the one window shown where there is room for one: the 5h one, or for an account without it the 7d one,
// else its fullest model's. w is nil when there is none.
func mainWindow(u *state.Usage) (name string, w *state.Window) {
	switch {
	case u == nil:
		return "", nil
	case u.FiveHour != nil:
		return "5h", u.FiveHour
	case u.SevenDay != nil:
		return "7d", u.SevenDay
	}
	for _, m := range u.Models {
		if w == nil || m.Pct > w.Pct {
			name, w = m.Name, &m.Window
		}
	}
	return name, w
}

func countdown(d time.Duration) string {
	if d < time.Minute {
		return "0m"
	}
	m := int(d.Minutes())
	switch {
	case m >= 24*60:
		return fmt.Sprintf("%dd %dh", m/(24*60), m%(24*60)/60)
	case m >= 60:
		return fmt.Sprintf("%dh %dm", m/60, m%60)
	}
	return strconv.Itoa(m) + "m"
}

// Remove forgets an account's saved logins. The active account is refused.
func (a *App) Remove(query string) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	acct, err := a.Store.Find(query)
	if err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	if (st.ActiveCode != nil && *st.ActiveCode == acct.Key) || (st.ActiveDesktop != nil && *st.ActiveDesktop == acct.Key) {
		if len(accts) == 1 {
			return fmt.Errorf("%s is your only account. To stop using baton, run baton uninstall --purge.", acct.Email)
		}
		return fmt.Errorf("%s is the active account. Switch to another account first, then remove it.", acct.Email)
	}
	var keep []state.Account
	shared := false
	for _, x := range accts {
		if x.Key == acct.Key {
			continue
		}
		shared = shared || x.Key.AccountUUID == acct.Key.AccountUUID
		keep = append(keep, x)
	}
	if st.PendingDesktop != nil && *st.PendingDesktop == acct.Key { // Desktop can't follow to an account that's gone
		st.ClearPending()
		if err := a.Store.SaveState(st); err != nil {
			return err
		}
	}
	if err := codeauth.Forget(a.KC, acct.Key); err != nil {
		return err
	}
	clearUnsaved(acct.Key)
	if !shared {
		if err := desktop.RemoveSnapshot(acct.Key.AccountUUID); err != nil {
			return err
		}
	}
	if err := a.Store.SaveAccounts(keep); err != nil {
		return err
	}
	us, err := a.Store.Usage()
	if err != nil {
		return err
	}
	delete(us, acct.Key)
	return a.Store.SaveUsage(us)
}

// update applies f to account k under the store lock and saves.
func (a *App) update(k state.AccountKey, f func(x *state.Account, all []state.Account) error) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == k })
	if i < 0 {
		return errors.New("that account isn't saved in baton anymore.")
	}
	if err := f(&accts[i], accts); err != nil {
		return err
	}
	return a.Store.SaveAccounts(accts)
}

// SetDisabledKey turns auto-switch off or on for an account. It takes a key, not a slot: slots can change
// under the menu.
func (a *App) SetDisabledKey(k state.AccountKey, disabled bool) error {
	return a.update(k, func(x *state.Account, _ []state.Account) error {
		x.Disabled = disabled
		return nil
	})
}

// SetAlias sets a display name; "" clears it. Names must not look like a slot number or collide.
func (a *App) SetAlias(query, alias string) error {
	acct, err := a.Store.Find(query)
	if err != nil {
		return err
	}
	return a.SetAliasKey(acct.Key, alias)
}

// SetAliasKey is SetAlias by account key: the menu uses it, since a slot number can change under an open menu.
func (a *App) SetAliasKey(k state.AccountKey, alias string) error {
	alias = strings.TrimSpace(alias)
	return a.update(k, func(x *state.Account, all []state.Account) error {
		if _, err := strconv.Atoi(alias); err == nil {
			return errors.New("an alias can't be a number, it would clash with slot numbers")
		}
		for _, o := range all {
			// "<email> #<number>" is baton's own name for an account whose email is shared
			name, _, _ := strings.Cut(alias, " #")
			if alias != "" && o.Key != x.Key && (o.Alias == alias || strings.EqualFold(o.Email, alias) || strings.EqualFold(o.Email, name)) {
				return peopleErr{fmt.Sprintf("alias %q is already in use", alias), "that alias is already in use"} // it may be an email
			}
		}
		x.Alias = alias
		return nil
	})
}

// SetOrder renumbers the accounts: the ones named come first, in the order given, then the rest as they were. The
// numbers are what baton list shows, what "baton switch <n>" takes, and the order the "order" strategy uses.
func (a *App) SetOrder(queries []string) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	slices.SortFunc(accts, func(x, y state.Account) int { return x.Slot - y.Slot })
	var first []state.AccountKey
	for _, q := range queries {
		x, err := a.Store.Find(q)
		if err != nil {
			return err
		}
		if slices.Contains(first, x.Key) {
			return fmt.Errorf("%s is named twice", q)
		}
		first = append(first, x.Key)
	}
	rank := func(x state.Account) int {
		if i := slices.Index(first, x.Key); i >= 0 {
			return i
		}
		return len(first) + x.Slot
	}
	slices.SortStableFunc(accts, func(x, y state.Account) int { return rank(x) - rank(y) })
	for i := range accts {
		accts[i].Slot = i + 1
	}
	return a.Store.SaveAccounts(accts)
}
