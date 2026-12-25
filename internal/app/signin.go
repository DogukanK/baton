package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/state"
)

// signInDirs matches the folders SignIn makes. One older than signInMax was left by a baton that was killed.
const (
	signInDirs = "baton-signin-*"
	signInMax  = 24 * time.Hour
)

// SignIn gets account k a new login. login runs Claude Code's own sign-in with configDir as its config folder and the
// account's email filled in, and returns once the user is through. In a folder of its own Claude Code keeps the new login
// apart, so the one in use stays as it is, and open sessions and auto-switch go on meanwhile. in is the account they
// signed in to, which can be another one.
func (a *App) SignIn(ctx context.Context, k state.AccountKey, login func(configDir, email string) error) (in state.Account, err error) {
	accts, err := a.Store.Accounts()
	if err != nil {
		return in, err
	}
	i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == k })
	if i < 0 {
		return in, errNotSaved
	}
	a.dropSignIns(signInMax)
	dir, err := os.MkdirTemp("", signInDirs) // not in the baton home: that path may have letters the two apps write differently
	if err != nil {
		return in, err
	}
	defer a.dropSignIn(dir)
	lerr := login(dir, accts[i].Email)
	live, err := codeauth.ReadSignIn(a.KC, dir)
	if err != nil { // else the login is there, also when Claude Code says it failed
		if lerr != nil {
			return in, lerr
		}
		return in, fmt.Errorf("baton couldn't find the new login: %w", err)
	}
	a.FollowCodeLogin(ctx) // as a switch does: the login in use is saved under its own account first
	return a.saveSignIn(live)
}

// saveSignIn files a new login under its account, and gives it to Claude Code when that is on this account.
func (a *App) saveSignIn(live codeauth.Live) (state.Account, error) {
	unlock, err := a.Store.Lock()
	if err != nil {
		return state.Account{}, err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return state.Account{}, err
	}
	st, err := a.Store.State()
	if err != nil {
		return state.Account{}, err
	}
	var active state.AccountKey
	if st.ActiveCode != nil {
		active = *st.ActiveCode
	}
	kept := codeauth.Renew(a.KC, live.Key, live.Creds, live.OAuthAccount, active)
	if kept != nil && !errors.Is(kept, codeauth.ErrNotGiven) {
		return state.Account{}, fmt.Errorf("baton couldn't save the new login: %w", kept)
	}
	clearUnsaved(live.Key) // the Keychain now holds this account's newest login
	accts, acct := withLogin(accts, live)
	if org, _ := live.OAuthAccount["organizationName"].(string); org != "" {
		acct.OrgName = org
	}
	if err := a.Store.SaveAccounts(accts); err != nil {
		return state.Account{}, err
	}
	a.logf("account %s has a new login", live.Key.AccountUUID)
	if kept != nil {
		return *acct, fmt.Errorf("baton saved the new login, but couldn't give it to Claude Code. Run claude, then /login. (%w)", kept)
	}
	return *acct, nil
}

// withLogin is accts with live's account in it, whose login works now, and that account.
func withLogin(accts []state.Account, live codeauth.Live) ([]state.Account, *state.Account) {
	idx := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == live.Key })
	if idx < 0 {
		slot := 0
		for _, x := range accts {
			slot = max(slot, x.Slot)
		}
		uuid := live.Key.AccountUUID
		// Desktop's login is per account: another organization has the same one, working or not.
		others := slices.DeleteFunc(slices.Clone(accts), func(x state.Account) bool { return x.Key.AccountUUID != uuid })
		has := slices.ContainsFunc(others, func(x state.Account) bool { return x.HasDesktop }) || len(others) == 0 && desktop.HasSnapshot(uuid)
		accts = append(accts, state.Account{Slot: slot + 1, Key: live.Key, HasDesktop: has})
		idx = len(accts) - 1
	}
	acct := &accts[idx]
	acct.Email, acct.OAuthAccount = live.Email, live.OAuthAccount
	acct.HasCode, acct.Unhealthy, acct.RefreshFailures = true, false, 0
	return accts, acct
}

// dropSignIn deletes the folder of a sign-in and the login Claude Code kept for it.
func (a *App) dropSignIn(dir string) {
	if err := codeauth.ForgetSignIn(a.KC, dir); err != nil {
		a.logf("clean up after a sign-in: %v", err)
	}
}

// dropSignIns does that for those older than age.
func (a *App) dropSignIns(age time.Duration) {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), signInDirs))
	for _, d := range dirs {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() && time.Since(fi.ModTime()) >= age {
			a.dropSignIn(d)
		}
	}
}

// Slot is account k's number.
func (a *App) Slot(k state.AccountKey) (int, error) {
	accts, err := a.Store.Accounts()
	if err != nil {
		return 0, err
	}
	for _, x := range accts {
		if x.Key == k {
			return x.Slot, nil
		}
	}
	return 0, errNotSaved
}

// needsSignIn is what to say about account k, whose login stopped working.
func (a *App) needsSignIn(k state.AccountKey) string {
	text := a.displayName(k) + " needs to sign in again."
	if n, err := a.Slot(k); err == nil {
		text += fmt.Sprintf(" Run baton login %d.", n)
	}
	return text
}
