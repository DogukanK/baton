package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/state"
)

// otherAgents are the LaunchAgents of the tools baton replaces.
var otherAgents = []string{"com.claude-swap.menubar"}

type cswapList struct {
	ActiveAccountNumber int            `json:"activeAccountNumber"`
	Accounts            []cswapAccount `json:"accounts"`
}

type cswapAccount struct {
	Number int    `json:"number"`
	Email  string `json:"email"`
	Alias  string `json:"alias"`
}

// Import takes over from claude-swap: its accounts (through cswap), then which of them Desktop is on, then turns its
// agent off (disableOthers) or prints how. Progress goes to w, never tokens.
func (a *App) Import(ctx context.Context, w io.Writer, disableOthers bool) error {
	// the daemon must not poll or switch while claude-swap moves Claude Code around underneath it
	unlock, ok, err := a.Store.TryLock("daemon.lock")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("Quit baton from the menu bar first, then run baton import.")
	}
	defer unlock()
	_, _, _, err = a.importAll(ctx, w, disableOthers)
	return err
}

// CanImport: claude-swap is installed, so the menu can offer to import from it.
func (a *App) CanImport() bool { return a.cswapPath() != "" }

// ImportFromMenu is Import --disable-others for the menu bar daemon, which holds daemon.lock itself: it pauses
// the poll loop instead, so no tick polls or switches while claude-swap moves Claude Code around.
func (a *App) ImportFromMenu(ctx context.Context) error {
	a.ticking.Lock()
	defer a.ticking.Unlock()
	var n, total int
	var stopped bool
	err := a.Work(func() (err error) {
		n, total, stopped, err = a.importAll(ctx, io.Discard, true) // the output names accounts: not for the log
		return err
	})
	if err != nil {
		return err
	}
	a.tell(importedText(n, total, stopped))
	return nil
}

func importedText(n, total int, stopped bool) string {
	text := fmt.Sprintf("Imported %d of %d accounts from claude-swap", n, total)
	if stopped {
		text += " and turned off its menu bar app"
	}
	text += "."
	if n < total {
		text += " To see what was skipped, quit baton and run baton import."
	}
	return text
}

// importAll returns how many of claude-swap's accounts are in baton now, out of how many, and whether its agent
// was stopped.
func (a *App) importAll(ctx context.Context, w io.Writer, disableOthers bool) (n, total int, stopped bool, err error) {
	var errs []error
	bin := a.cswapPath()
	if bin != "" {
		n, total, err = a.importCswap(ctx, w, bin)
		errs = append(errs, err)
	}
	if ctx.Err() != nil {
		return n, total, false, errors.Join(append(errs, ctx.Err())...)
	}
	stopped, err = a.stopOthers(w, disableOthers, bin != "")
	errs = append(errs, a.markDesktopSnapshots(), err)
	return n, total, stopped, errors.Join(errs...)
}

// cswapPath finds claude-swap's CLI on PATH, then in ~/.local/bin; "" when it isn't installed.
func (a *App) cswapPath() string {
	if p, err := exec.LookPath("cswap"); err == nil {
		return p
	}
	p := filepath.Join(a.home(), ".local", "bin", "cswap")
	if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
		return p
	}
	return ""
}

// importCswap switches Claude Code to each claude-swap account and adds it. Claude Code always ends up back on
// claude-swap's active account, even on error or Ctrl-C (ctx), and baton records that account as active.
func (a *App) importCswap(ctx context.Context, w io.Writer, bin string) (n, total int, err error) {
	out, err := a.runCmd(bin, "list", "--json")
	if err != nil {
		return 0, 0, fmt.Errorf("cswap list: %w", err)
	}
	var l cswapList
	if err := json.Unmarshal(out, &l); err != nil {
		return 0, 0, fmt.Errorf("cswap list: %w", err)
	}
	total = len(l.Accounts)
	// without a known active account Claude Code couldn't be put back afterwards: don't start
	if l.ActiveAccountNumber <= 0 || !slices.ContainsFunc(l.Accounts, func(x cswapAccount) bool { return x.Number == l.ActiveAccountNumber }) {
		return 0, total, errors.New("claude-swap doesn't report an active account, so baton can't put Claude Code back afterwards. Run cswap switch <n>, then baton import again.")
	}
	if err := codeauth.Recover(a.KC); err != nil { // an interrupted baton switch must be settled before cswap writes
		if errors.Is(err, codeauth.ErrSwapInterrupted) {
			return 0, total, errSwapped
		}
		return 0, total, err
	}
	fmt.Fprintf(w, "Importing %d accounts from claude-swap\n", len(l.Accounts))
	defer func() {
		if _, rerr := a.runCmd(bin, "switch", strconv.Itoa(l.ActiveAccountNumber)); rerr != nil {
			err = errors.Join(err, fmt.Errorf("couldn't put Claude Code back on claude-swap account %d. Run cswap switch %d. (%w)",
				l.ActiveAccountNumber, l.ActiveAccountNumber, rerr))
		}
		err = errors.Join(err, a.syncActiveCode(ctx))
	}()
	for _, x := range l.Accounts {
		if ctx.Err() != nil {
			return n, total, ctx.Err()
		}
		name := shortName(x.Alias, x.Email)
		if _, err := a.runCmd(bin, "switch", strconv.Itoa(x.Number)); err != nil {
			fmt.Fprintf(w, "  -  %s  skipped: cswap switch failed (%v)\n", name, err)
			continue
		}
		if acct, ok := a.newerInBaton(ctx); ok {
			a.keepAlias(acct, x.Alias)
			fmt.Fprintf(w, "  %d  %s  already in baton\n", acct.Slot, name)
			n++
			continue
		}
		acct, err := a.Add(ctx)
		switch {
		case errors.Is(err, errExpired):
			fmt.Fprintf(w, "  -  %s  skipped: login expired. To add it, open Claude Code once on that account, then run baton add.\n", name)
		case err != nil:
			fmt.Fprintf(w, "  -  %s  skipped: %v\n", name, err)
		default:
			a.keepAlias(acct, x.Alias)
			fmt.Fprintf(w, "  %d  %s  ok\n", acct.Slot, name)
			n++
		}
	}
	return n, total, nil
}

// newerInBaton: the live login's account is already saved in baton with a login at least as fresh, so adding
// claude-swap's copy would overwrite baton's working login with an older one.
func (a *App) newerInBaton(ctx context.Context) (state.Account, bool) {
	a.learnLogin(ctx, true)
	live, err := a.readLive()
	if err != nil {
		return state.Account{}, false // let Add report it
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return state.Account{}, false
	}
	i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == live.Key })
	if i < 0 {
		return state.Account{}, false
	}
	saved, err := codeauth.Load(a.KC, live.Key)
	return accts[i], err == nil && (saved.ExpiresAt == live.Creds.ExpiresAt || codeauth.Newer(saved, live.Creds))
}

// keepAlias carries claude-swap's alias over when the baton account has none. It is cosmetic: an alias
// SetAlias refuses (a number, or already taken) is just not kept.
func (a *App) keepAlias(acct state.Account, alias string) {
	if alias != "" && acct.Alias == "" {
		a.SetAlias(strconv.Itoa(acct.Slot), alias)
	}
}

// syncActiveCode records the account Claude Code is really on as baton's active one, or none if baton doesn't
// manage it: a switch must never save the live login under the wrong account.
func (a *App) syncActiveCode(ctx context.Context) error {
	a.learnLogin(ctx, true)
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	live, err := a.readLive()
	if errors.Is(err, codeauth.ErrForeignLogin) {
		live, err = a.fixClaudeJSON(err, false)
	}
	if err != nil {
		return err
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	st.ActiveCode, st.Switching = nil, nil
	if slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == live.Key }) {
		st.ActiveCode = &live.Key
	}
	return a.Store.SaveState(st)
}

// markDesktopSnapshots sets HasDesktop for accounts with a snapshot and, when baton doesn't know where Desktop
// is, adopts Desktop's current login if it is a managed account.
func (a *App) markDesktopSnapshots() error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	for i := range accts {
		accts[i].HasDesktop = accts[i].HasDesktop || desktop.HasSnapshot(accts[i].Key.AccountUUID)
	}
	if err := a.Store.SaveAccounts(accts); err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	if st.ActiveDesktop != nil {
		return nil
	}
	cur, err := desktop.CurrentAccountUUID()
	if err != nil || cur == "" {
		return err
	}
	if k, ok := byUUID(accts, cur, nil); ok {
		st.ActiveDesktop = &k
		return a.Store.SaveState(st)
	}
	return nil
}

// stopOthers turns off claude-swap's agent when run is set (disable keeps them off after the next
// login; their files are never deleted), else prints the commands. stopped reports that an agent was turned off.
func (a *App) stopOthers(w io.Writer, run, hasCswap bool) (stopped bool, err error) {
	var found []string
	for _, l := range otherAgents {
		if _, err := os.Stat(filepath.Join(a.agentsDir(), l+".plist")); err == nil {
			found = append(found, l)
		}
	}
	var errs []error
	switch {
	case !run && len(found) > 0:
		fmt.Fprintln(w, "\nTo stop claude-swap from switching too, run:")
		for _, l := range found {
			fmt.Fprintf(w, "  launchctl unload -w %s\n", filepath.Join(a.agentsDir(), l+".plist"))
		}
		fmt.Fprintln(w, "or run baton import --disable-others.")
	case run:
		for _, l := range found {
			if _, err := a.runCmd(launchctl, "disable", guiDomain()+"/"+l); err != nil {
				errs = append(errs, fmt.Errorf("launchctl disable %s: %w", l, err))
			}
			if err := a.bootout(l, filepath.Join(a.agentsDir(), l+".plist")); err != nil {
				errs = append(errs, err)
				continue
			}
			fmt.Fprintf(w, "Stopped %s\n", l)
			stopped = true
		}
	}
	if hasCswap { // cswap auto is a foreground loop with no off setting
		fmt.Fprintln(w, "If cswap auto is running in a terminal, stop it with Ctrl-C.")
	}
	return stopped, errors.Join(errs...)
}
