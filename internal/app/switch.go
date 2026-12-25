package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/sessions"
	"github.com/DogukanK/baton/internal/state"
)

const (
	desktopBackoff    = 10 * time.Minute
	foreignDesktopMsg = "Desktop is signed in to an account baton doesn't manage. Log in to Claude Code with that account too, then run baton add."
)

var (
	errNoActiveCode = errors.New("baton doesn't know which account Claude Code is on. Run baton add first.")
	errNoCandidate  = errors.New("No other account has room right now. Pick one yourself: baton switch <n|email|alias>.")
	// errDesktopPaused is also TryDesktop's reason while a doctor check pauses Desktop switching.
	errDesktopPaused = errors.New("Desktop switching is paused because a check failed. Run baton doctor.")
)

// updateState re-reads state under the store lock, applies f and saves, so a concurrent change is not clobbered.
func (a *App) updateState(f func(st *state.State)) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	f(&st)
	return a.Store.SaveState(st)
}

// ahead reports whether a wait until t, of at most limit, still runs. One that ends later than that was saved while
// the Mac's clock was wrong, and counts as over.
func ahead(t, now time.Time, limit time.Duration) bool {
	left := t.Sub(now)
	return left > 0 && left <= limit
}

// byUUID finds the saved account for a Desktop login uuid, preferring prefer when it matches.
func byUUID(accts []state.Account, uuid string, prefer *state.AccountKey) (state.AccountKey, bool) {
	if prefer != nil && prefer.AccountUUID == uuid {
		return *prefer, true
	}
	for _, x := range accts {
		if x.Key.AccountUUID == uuid {
			return x.Key, true
		}
	}
	return state.AccountKey{}, false
}

// SwitchCode is the user's switch (menu or CLI): it moves Claude Code to `to` now and marks Desktop to follow once
// it is safe to restart, without waiting for Desktop's account to run out. Works whether or not auto-switch is on.
// The pre-switch hook can refuse the switch; the post-switch hook runs once it is done, after the store lock is
// released.
func (a *App) SwitchCode(ctx context.Context, to state.AccountKey) error {
	return a.switchCode(ctx, to, nil, false)
}

// SwitchNow is SwitchCode for a user who wants Desktop to go along now, with the forced TryDesktop that follows. It is
// saved with the switch, because a tick can come in between, and would drop it when Desktop is to be left alone.
func (a *App) SwitchNow(ctx context.Context, to state.AccountKey) error {
	return a.switchCode(ctx, to, nil, true)
}

// autoFrom is where an automatic switch saw Claude Code when it decided to leave.
type autoFrom struct {
	code       state.AccountKey
	lastSwitch time.Time
	limit      string // the limit it leaves for, and how much of that is used
	pct        float64
}

// errOvertaken: after auto-switch read the state, the user switched Claude Code or turned auto-switch off.
var errOvertaken = errors.New("Claude Code was switched meanwhile, or auto-switch turned off")

// switchCode is SwitchCode, or with auto set an automatic switch: that one goes ahead only if auto-switch is still on and
// Claude Code where auto saw it, and its Desktop switch waits for Desktop's account to run out. now is for SwitchNow.
func (a *App) switchCode(ctx context.Context, to state.AccountKey, auto *autoFrom, now bool) error {
	a.learnLogin(ctx, true)
	a.settleSpares(ctx, to)
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	var from *state.AccountKey // set once Claude Code has moved
	err = a.switchCodeLocked(ctx, to, auto, now, &from)
	unlock()
	if err == nil && from != nil {
		a.runHook("post-switch", *from, to) // logged; the switch already happened
	}
	return err
}

func (a *App) switchCodeLocked(ctx context.Context, to state.AccountKey, auto *autoFrom, now bool, from **state.AccountKey) error {
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == to })
	if i < 0 {
		return errors.New("that account isn't saved in baton. Run baton list to see your accounts.")
	}
	target := accts[i]
	if target.Unhealthy {
		return peopleErr{a.needsSignIn(to),
			"account " + to.AccountUUID + " needs to sign in again"}
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	if st.ActiveCode == nil {
		return errNoActiveCode
	}
	if auto != nil && (!st.AutoSwitch || *st.ActiveCode != auto.code || !st.LastSwitch.Equal(auto.lastSwitch)) {
		return errOvertaken
	}
	if auto == nil { // an automatic switch leaves this to followLive, which repairs a mismatch once it outlasts a tick
		if err := a.adoptCodeLogin(&st, accts); err != nil {
			return err
		}
	}
	if _, err := a.readLive(); *st.ActiveCode == to && errors.Is(err, codeauth.ErrEmptied) { // else this would do nothing, silently
		return peopleErr{a.needsSignIn(to), "account " + to.AccountUUID + " needs to sign in again"}
	}
	if *st.ActiveCode != to {
		if err := a.runHook("pre-switch", *st.ActiveCode, to); err != nil {
			return fmt.Errorf("%w, so Claude Code didn't switch", err)
		}
		// A refreshed login the daemon couldn't save yet must reach the Keychain first: the saved copy's
		// refresh token is already dead, and installing it would log Claude Code out.
		if err := a.saveUnsavedLocked(to); err != nil {
			return fmt.Errorf("baton couldn't save account %s's latest login to the Keychain, so it won't switch to it yet. Try again in a minute. (%w)", to.AccountUUID, err)
		}
		if hasUnsaved(to) { // the menu bar app holds it: switching from here would install a dead login
			return peopleErr{fmt.Sprintf("baton's menu bar app hasn't saved %s's latest login yet, so it won't switch to it. Try again in a minute; if it keeps happening, log in to that account in Claude Code and run baton add.", a.displayName(to)),
				"account " + to.AccountUUID + "'s latest login isn't saved yet"}
		}
		// Pending for the account being left too: Swap keeps it if the live login is older.
		if err := a.saveUnsavedLocked(*st.ActiveCode); err != nil {
			return fmt.Errorf("baton couldn't save account %s's latest login to the Keychain, so it won't switch away from it yet. Try again in a minute. (%w)", st.ActiveCode.AccountUUID, err)
		}
		// Swap only knows what the Keychain and ~/.claude.json say. Going on would save this login over another account's.
		if live, err := a.readLive(); errors.Is(err, codeauth.ErrForeignLogin) && a.owner(live.Creds) != (state.AccountKey{}) {
			return fmt.Errorf("%w than ~/.claude.json says, so baton didn't switch. Run claude, then /login, then baton add.", codeauth.ErrForeignLogin)
		}
		// Saved first, so a baton that dies after the swap still knows it switched.
		before := st.Switching
		st.Switching = &state.Switching{To: to, At: time.Now(), Auto: auto != nil}
		if err := a.Store.SaveState(st); err != nil {
			return err
		}
		// Swap re-sends a signal it held as it returns; keep holding until state.json names the new account.
		release := codeauth.HoldSignals()
		defer release()
		swap := a.swap
		if swap == nil {
			swap = codeauth.Swap
		}
		err := swap(a.KC, *st.ActiveCode, to, target.OAuthAccount)
		if err != nil && !errors.Is(err, codeauth.ErrJournalCleanup) { // a leftover journal is cleared by the next Recover
			// Nothing moved, unless this swap is unfinished or ~/.claude.json says it got there: then followLive
			// finds out. Else a /login to that account later would pass for this switch.
			unfinished, pending := codeauth.SwapTarget()
			if on, _ := codeauth.ConfigKey(); on != to && (!pending || unfinished != to) {
				if st.Switching = before; !pending {
					st.Switching = nil
				}
				err = errors.Join(err, a.Store.SaveState(st))
			}
			if errors.Is(err, codeauth.ErrSwapInterrupted) {
				return errors.Join(errSwapped, err)
			}
			return err
		}
		a.forgetUnsaved(*st.ActiveCode, to) // Swap saved from's live login and installed to's: anything pending is older
		a.logf("switched Claude Code from %s to %s", st.ActiveCode.AccountUUID, to.AccountUUID)
		*from = st.ActiveCode
		st.ActiveCode, st.LastSwitch, st.Switching = &to, time.Now(), nil
		st.NotifiedAllExhausted = false
		if st.Stay != nil && st.Stay.On != to {
			st.Stay = nil
		}
	}
	desktopFollows(&st, accts, target, auto != nil)
	if now && st.PendingDesktop != nil {
		if st.WantNow(); st.DesktopDisabled { // it goes when the pause ends: the user is told again then
			st.NoticeSince = time.Time{}
		}
	}
	if err := a.Store.SaveState(st); err != nil || *from == nil {
		return err
	}
	x := state.Switched{From: **from, To: to, Why: state.WhyAsked}
	if auto != nil {
		x.Why, x.Limit, x.Pct = state.WhyLimit, auto.limit, auto.pct
	}
	a.remember(x)
	return nil
}

// followed is the switch that follow found on st: a cut-off one of baton's, or a login of the user's.
func followed(st state.State, to state.AccountKey) state.Switched {
	x := state.Switched{From: *st.ActiveCode, To: to, Why: state.WhyLogin}
	if sw := st.Switching; sw != nil && sw.To == to {
		if x.Why = state.WhyAsked; sw.Auto {
			x.Why = state.WhyLimit
		}
	}
	return x
}

// follow makes st name k as the account Claude Code is on, and reports whether that changed st. When k is where a
// cut-off switch was going, the switch is recorded like a finished one. An account baton has no login for changes
// nothing. The caller holds the store lock and saves st.
func follow(st *state.State, accts []state.Account, k state.AccountKey) bool {
	i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == k && x.HasCode })
	sw := st.Switching
	if i < 0 || (sw == nil && st.ActiveCode != nil && *st.ActiveCode == k) {
		return false
	}
	st.ActiveCode, st.Switching = &k, nil
	if sw != nil && sw.To == k {
		st.LastSwitch, st.NotifiedAllExhausted = sw.At, false
		desktopFollows(st, accts, accts[i], sw.Auto)
	}
	return true
}

// desktopFollows marks Desktop to follow Claude Code to target, unless it is there already or isn't used.
func desktopFollows(st *state.State, accts []state.Account, target state.Account, auto bool) {
	to := target.Key
	if st.DesktopDisabled {
		if st.PendingDesktop != nil && *st.PendingDesktop != to { // it must not go through once the pause ends
			st.ClearPending()
		}
	} else {
		adoptDesktop(st, accts)
		cur, cerr := desktop.CurrentAccountUUID()
		half := st.DesktopHalfRestored                                      // also when the restore got done and baton died: TryDesktop finishes the switch
		used := st.ActiveDesktop != nil || cur != "" || cerr != nil || half // unreadable config: let TryDesktop report it
		switch {
		case noDesktop(): // deleted since: a switch could only fail, again and again
			st.ClearPending()
		// Desktop's login is per account, not per org, so Desktop on to's account is already there. Not when a
		// switch is under way or failed: Desktop is quit, or its login is half-restored and is put back first.
		case st.ActiveDesktop != nil && st.ActiveDesktop.AccountUUID == to.AccountUUID && !st.RelaunchDesktop && !half:
			st.ClearPending()
		case target.HasDesktop || used:
			if st.PendingDesktop == nil {
				st.PendingSince = time.Now()
			}
			if st.PendingDesktop == nil || *st.PendingDesktop != to { // a new target gets a fresh notice
				st.PendingManual, st.PendingAsked, st.NoticeSince, st.NoticeAsks = false, false, time.Time{}, false
			}
			st.PendingDesktop, st.PendingReason = &to, ""
			st.PendingManual = st.PendingManual || !auto
		default:
			st.ClearPending()
		}
	}
}

// noDesktop reports whether Desktop's folder is gone, as after deleting Desktop with all its data. A folder that is
// there but can't be read is not that.
func noDesktop() bool {
	_, err := os.Stat(paths.DesktopDir())
	return errors.Is(err, fs.ErrNotExist)
}

// adoptDesktop sets st.ActiveDesktop to the saved account Desktop is really on, when the user signed it in by hand,
// and reports whether that changed st. A signed-out Desktop can still name its last account, so that one counts only
// while baton knows no better.
func adoptDesktop(st *state.State, accts []state.Account) bool {
	cur, signedIn, err := desktop.LoginState(paths.DesktopDir())
	if err != nil || cur == "" || (st.ActiveDesktop != nil && !signedIn) {
		return false
	}
	k, ok := byUUID(accts, cur, st.ActiveDesktop)
	if !ok || (st.ActiveDesktop != nil && *st.ActiveDesktop == k) {
		return false
	}
	st.ActiveDesktop = &k
	return true
}

// followDesktop is followLive for Desktop.
func (a *App) followDesktop() {
	unlock, err := a.Store.Lock()
	if err != nil {
		a.logf("check Claude Desktop's login: %v", err)
		return
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil {
		return // the tick reports it
	}
	accts, err := a.Store.Accounts()
	if err != nil || !adoptDesktop(&st, accts) {
		return
	}
	if err := a.Store.SaveState(st); err != nil {
		a.logf("check Claude Desktop's login: %v", err)
		return
	}
	a.logf("Claude Desktop is on account %s: baton follows it", st.ActiveDesktop.AccountUUID)
}

// adoptCodeLogin does followLive's part for a switch the user asks for, since the daemon may not be running: it
// finishes a cut-off switch, puts a ~/.claude.json left behind the Keychain login right, and starts from the account
// Claude Code is really on. A login that belongs to no saved account is an error: replacing it would lose it. When the
// login can't be read, st stays as it is and Swap reports why. The caller holds the store lock and saves st.
func (a *App) adoptCodeLogin(st *state.State, accts []state.Account) error {
	if err := codeauth.Recover(a.KC); errors.Is(err, codeauth.ErrSwapInterrupted) { // also when st already names the target
		return errors.Join(errSwapped, err)
	} else if err != nil {
		return nil
	}
	live, err := a.readLive()
	if errors.Is(err, codeauth.ErrForeignLogin) {
		if live, err = a.fixClaudeJSON(err, false); err != nil {
			return fmt.Errorf("%w. Run baton add after that, then switch again.", err)
		}
	}
	emptied := errors.Is(err, codeauth.ErrEmptied)
	if err != nil && !emptied {
		return nil
	}
	if !slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == live.Key && x.HasCode }) {
		if live.Key == *st.ActiveCode || emptied { // nothing to lose
			return nil
		}
		return fmt.Errorf("%w that isn't saved in baton. Run baton add to save it, then switch again.", codeauth.ErrForeignLogin)
	}
	if x := followed(*st, live.Key); follow(st, accts, live.Key) && x.From != live.Key {
		a.logf("Claude Code is on account %s: baton follows it", live.Key.AccountUUID)
		if err := a.Store.SaveState(*st); err != nil { // now: a switch that is refused later would find it again
			return err
		}
		a.remember(x)
	}
	return nil
}

// FollowCodeLogin makes baton's state name the account Claude Code is on now, as each daemon tick does, for commands
// that start from that account and may run without a daemon. Like a switch it doesn't wait for a second look.
func (a *App) FollowCodeLogin(ctx context.Context) {
	a.learnLogin(ctx, true)
	a.followLogin(false)
}

// desktopLockWait is how long a forced Desktop switch waits for desktop.lock. Tests shorten it.
var desktopLockWait = 5 * time.Second

// leavesDesktop reports whether the user wants baton to leave Desktop alone.
func (a *App) leavesDesktop() bool {
	set, err := a.Store.Settings()
	return err == nil && set.Desktop == state.DesktopOff
}

// upToSettings reports whether the settings decide about the pending Desktop switch: not about one the user asked for by
// name, nor about one that puts back a login.
func upToSettings(st state.State) bool {
	return st.PendingDesktop != nil && !st.PendingAsked && !st.DesktopHalfRestored
}

// ruledOut reports whether the pending Desktop switch may not happen any more: Desktop is to be left alone, or auto-switch
// is off and the switch is its own.
func ruledOut(st state.State, set state.Settings) bool {
	return upToSettings(st) && (set.Desktop == state.DesktopOff || !st.AutoSwitch && !st.PendingManual)
}

// TryDesktop moves Claude Desktop to the pending account if the restart rule allows it now (force skips the rule,
// the backoff, the notice, a postpone and the version gate). Desktop's files are only touched while it is quit,
// and it is never relaunched half-restored. While a doctor check pauses Desktop switching, the reason says so
// (and forced, so does the error). A switch that the settings rule out is dropped, unless the user asked for it with force,
// now or in an earlier try.
func (a *App) TryDesktop(ctx context.Context, force bool) (switched bool, reason string, err error) {
	if err := a.checkDesktop(); err != nil {
		return false, "", err
	}
	st, err := a.Store.State()
	if err != nil {
		return false, "", err
	}
	if (st.DesktopDisabled || st.PendingDesktop == nil) && !st.RelaunchDesktop && !st.DesktopHalfRestored {
		return a.nothingToSwitch(st, force)
	}
	unlock, ok, err := a.Store.TryLock("desktop.lock")
	// The daemon holds the lock on every tick, mostly just to find that it has to wait. A forced switch outlasts that.
	for deadline := time.Now().Add(desktopLockWait); force && err == nil && !ok && ctx.Err() == nil && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		unlock, ok, err = a.Store.TryLock("desktop.lock")
	}
	if err != nil {
		return false, "", err
	}
	if !ok {
		reason := "another Desktop switch is running"
		if force && st.PendingDesktop != nil { // that one may give up before the limit
			_, err = a.askedFor(*st.PendingDesktop, reason)
		}
		return false, reason, err
	}
	defer unlock()
	if st, err = a.Store.State(); err != nil {
		return false, "", err
	}
	if noDesktop() { // whatever was pending, owed or half done went with it
		err := a.updateState(func(s *state.State) {
			s.ClearPending()
			s.RelaunchDesktop, s.QuitUnfinished, s.DesktopHalfRestored = false, false, false
		})
		if force {
			reason = "Claude Desktop has no data on this Mac"
		}
		return false, reason, err
	}
	if st, err = a.checkHalfRestored(st); err != nil {
		return false, "", err
	}
	if st, err = a.checkQuit(st); err != nil {
		return false, "", err
	}
	if !force && upToSettings(st) {
		set, err := a.Store.Settings()
		if err != nil { // it may say to leave Desktop alone
			return false, "", err
		}
		if ruledOut(st, set) {
			if err := a.updateState(func(s *state.State) {
				if ruledOut(*s, set) { // still
					s.ClearPending()
				}
				st = *s
			}); err != nil {
				return false, "", err
			}
		}
	}
	if st.DesktopDisabled || st.PendingDesktop == nil { // the other switch may have just finished
		return a.nothingToSwitch(st, force)
	}
	target := *st.PendingDesktop
	wait := func(reason string, err error) (bool, string, error) {
		serr := a.updateState(func(s *state.State) {
			if s.PendingDesktop != nil && *s.PendingDesktop == target {
				s.PendingReason = reason
			}
		})
		return false, reason, errors.Join(err, serr)
	}
	if force {
		still, err := a.askedFor(target, "")
		if err != nil {
			return wait("couldn't save baton's state", err)
		}
		if !still {
			return false, changedMeanwhile, nil
		}
	}
	foreign := func(err error) (bool, string, error) {
		if st.PendingReason != foreignDesktopMsg {
			a.notify(foreignDesktopMsg)
		}
		return wait(foreignDesktopMsg, err)
	}

	if cur, signedIn, err := desktop.LoginState(paths.DesktopDir()); err == nil && signedIn && cur == target.AccountUUID {
		// Already there: signed in by hand, or baton died once the restore was done. No restart.
		running, err := a.Desktop.Running()
		if err != nil {
			return wait("can't tell if Claude Desktop is running", err)
		}
		var shareErr error
		var check *state.LoginCheck
		if !running { // sessions can only be shared while Desktop is quit
			a.checkLogin(true)
			accts, err := a.Store.Accounts()
			if err != nil {
				return false, "", err
			}
			shareErr = a.shareSessions(accts)
			chats, err := a.goOn(st.ActiveDesktop, target, nil)
			shareErr = errors.Join(shareErr, err)
			check = newLoginCheck(target, chats)
		}
		err = a.updateState(func(s *state.State) {
			if s.ActiveDesktop = &target; !s.QuitUnfinished {
				s.DesktopBackoffUntil = time.Time{}
			}
			if check != nil {
				s.LoginCheck = check
			}
			if s.PendingDesktop != nil && *s.PendingDesktop == target {
				s.ClearPending()
			}
		})
		if err != nil {
			return false, "", errors.Join(shareErr, err)
		}
		_, reason, err := a.nothingToSwitch(st, force)
		return false, reason, errors.Join(shareErr, err)
	}

	if !force {
		if why := a.DesktopUntested(); why != "" && !st.DesktopHalfRestored { // a half-restored login itself makes checks warn
			return wait(why, a.reopen(st)) // it can have updated itself as it quit
		}
		// The backoff holds while Desktop is quit too, so a failing step isn't retried every tick. But a Desktop that only
		// took longer to quit is ready now, and closed until the switch is done.
		if ahead(st.DesktopBackoffUntil, time.Now(), desktopBackoff) && !a.quitLate(st) {
			return wait("retrying at "+st.DesktopBackoffUntil.Local().Format("15:04"), nil)
		}
	}
	running, err := a.Desktop.Running()
	if err != nil {
		return wait("can't tell if Claude Desktop is running", err)
	}
	if running && st.RelaunchDesktop && !st.QuitUnfinished { // opened since
		if err := a.updateState(func(s *state.State) { s.RelaunchDesktop = false }); err != nil {
			return false, "", err
		}
		st.RelaunchDesktop = false
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return false, "", err
	}
	// Without a login to bring Desktop up with it opens at its login page. Only the user gets on from there, so an
	// automatic switch leaves that to them.
	signIn := !force && !st.PendingManual && !st.DesktopHalfRestored && !savedDesktop(accts, target)
	signInMsg := "Desktop needs you to sign in to " + a.displayName(target)
	if signIn && !running {
		return wait(signInMsg, a.reopen(st)) // baton can have quit it for a switch to another account
	}
	early := false // Desktop's account isn't full yet: nobody waits for this switch
	if running && !force {
		// read-only look first, so a foreign login doesn't cost the user a Desktop restart every poll
		if cur, err := desktop.CurrentAccountUUID(); err == nil && cur != "" {
			if _, ok := byUUID(accts, cur, st.ActiveDesktop); !ok {
				return foreign(nil)
			}
		}
		set, err := a.Store.Settings()
		if err != nil {
			return false, "", err
		}
		// Only a yes restarts Desktop then. A question cuts nothing off, so it needn't wait until the user is away.
		ask := set.Desktop == state.DesktopAsk && !st.PendingAsked && !st.DesktopHalfRestored && !signIn
		in, room := a.restartInputs(st, set, target, !signIn && !ask)
		in.DesktopFront = in.DesktopFront && !ask
		if st.PendingAsked { // they want it now, and heard when it is tried again. Only a chat that asked since gets time
			in.Notice = min(in.Notice, desktopBackoff)
		}
		early = !in.CurrentLimited
		// Desktop's account got room back, or the quiet moment passed: the next time the user is told again, not held to
		// an old notice. The count keeps that from happening in every short break.
		if early && !(in.NearLimit && in.Quiet) && (!st.NoticeSince.IsZero() || room && st.EarlyTold > 0) {
			if err := a.updateState(func(s *state.State) {
				if s.EarlyTold++; room {
					s.EarlyTold = 0
				}
				s.NoticeSince = time.Time{}
			}); err != nil {
				return false, "", err
			}
			st.NoticeSince = time.Time{}
		}
		noNotice := in
		noNotice.Notice = 0
		ok, _ := engine.CanRestartDesktop(noNotice, set)
		model := "" // the one whose limit Desktop's account is out of, when it isn't the whole account
		// the user's own switch goes ahead: they asked for that account; and any account beats a half-restored login
		if ok && !st.PendingManual && !st.DesktopHalfRestored {
			if us, err := a.Store.Usage(); err == nil {
				if on := st.ActiveDesktop; on != nil && !engine.Limited(us[*on], in.Now) {
					model = engine.StillStopped(us[*on], st.PendingSince, in.Now)
				}
				if !engine.HasRoom(us[target], model, in.Now) {
					return wait("the other account is out of room too", nil) // a restart would gain nothing
				}
			}
		}
		if ok && (in.Notice > 0 || signIn || ask) {
			// Only the notice is left. It runs from when the user is told, which can be long after Code switched
			// (Desktop's account may fill up hours later): tell them now if this pending switch hasn't been, if a chat has
			// asked them something since, or if it was a question and no longer is, or the other way round.
			now := time.Now()
			asked := !ask && in.AskedAt.After(st.NoticeSince) && !in.AskedAt.After(now)
			if st.NoticeSince.IsZero() || st.NoticeSince.After(now) || st.NoticeAsks != ask || asked { // a new target clears it; ahead: the clock was wrong
				if err := a.updateState(func(s *state.State) {
					if s.PendingDesktop != nil && *s.PendingDesktop == target { // a switch elsewhere may have landed
						s.NoticeSince, s.NoticeAsks = now, ask
					}
				}); err != nil {
					return false, "", err
				}
				at, to := now.Add(in.Notice).Local().Format("15:04"), a.displayName(target)
				text := "Claude Desktop will switch to " + to + " in about " + state.Words(in.Notice) + ", when you're idle."
				menu, reason := " Postpone it from the baton menu.", "switching at "+at
				if signIn || ask {
					menu = " It's Switch Desktop now in the baton menu."
				}
				switch {
				case signIn:
					text = "Claude Desktop needs you to sign in to " + to + ", so it stays where it is. Switch it now and sign in there once: from then on baton switches it by itself."
					reason = signInMsg
				case ask:
					text, reason = switchQuestion(to, model, st.PendingManual, in.Waiting), waitingForOK
				case in.Waiting:
					text = "A chat in Claude Desktop is waiting for your answer. Answer it by " + at + ", or Desktop switches to " + to + " without it."
				}
				switch n, _ := a.Desktop.Commands(); { // can't tell: 0
				case signIn:
				case n == 1:
					text += " 1 command running in it will stop."
				case n > 1:
					text += fmt.Sprintf(" %d commands running in it will stop.", n)
				}
				if a.NotifyDesktop == nil || !a.NotifyDesktop(text, a.LaterButton()) {
					a.tell(text + menu)
				}
				return wait(reason, nil)
			}
			switch {
			case signIn:
				return wait(signInMsg, nil)
			case ask:
				return wait(waitingForOK, nil)
			}
			in.PendingSince = st.NoticeSince
		}
		if ok, why := engine.CanRestartDesktop(in, set); !ok {
			return wait(why, nil)
		}
	}
	if running {
		if inside, err := a.Desktop.Inside(); err == nil && inside {
			return a.leaveToDaemon(target)
		}
		// Remembered before quitting: a Desktop that quits after the timeout, or that a failed restore or a crash leaves
		// quit, is reopened once the switch commits or goes away.
		postponed := false // while this try looked at the Mac
		still, err := a.ifPending(target, func(s *state.State) {
			if postponed = !force && !s.PostponedUntil.Equal(st.PostponedUntil); !postponed {
				s.RelaunchDesktop = true
			}
		})
		if err != nil {
			return wait("couldn't save baton's state", err)
		}
		if !still || postponed {
			return false, changedMeanwhile, nil
		}
		a.news("Switching Claude Desktop to " + a.displayName(target))
		if err := a.Desktop.Quit(ctx, !early); err != nil {
			// back off on any failure, so a daemon poll doesn't re-announce the switch every minute
			until := time.Now().Add(desktopBackoff)
			at := until.Local().Format("15:04")
			again, waits := "at "+at, false
			serr := a.updateState(func(s *state.State) {
				s.DesktopBackoffUntil, s.QuitUnfinished = until, true
				if waits = s.PendingDesktop != nil && *s.PendingDesktop == target; waits { // else it was called off meanwhile
					s.PendingReason, s.EarlyRefused = "retrying at "+at, s.EarlyRefused || early
					if s.NoticeSince.IsZero() { // what they are told below is their notice
						s.NoticeSince = time.Now()
					}
				}
				if early && !s.PendingManual {
					again = "when its account is full"
				}
			})
			if errors.Is(err, desktop.ErrQuitRefused) {
				err = nil // expected outcome (a dialog is open), not a failure
			}
			if !waits && serr == nil {
				return false, changedMeanwhile, err
			}
			a.notify("Claude Desktop didn't quit. The switch goes on once it has, and baton asks it again " + again + ".")
			return false, "retrying at " + at, errors.Join(err, serr)
		}
	}

	atLoginPage := a.checkLogin(true) // Desktop's last word on the login it had, which is saved now
	// Save the outgoing login under the account Desktop is really signed in to (adopting it if baton knows it).
	prev := st.ActiveDesktop
	cur, err := desktop.CurrentAccountUUID()
	half := st.DesktopHalfRestored && cur == ""
	relaunch := func() error {
		if (running || st.RelaunchDesktop) && !half {
			return a.relaunchDesktop()
		}
		return nil
	}
	// abort ends a try before Desktop's files are touched. It backs off, so a step that keeps failing doesn't quit and
	// reopen Desktop on every tick.
	abort := func(reason string, err error) (bool, string, error) {
		serr := a.updateState(func(s *state.State) {
			s.DesktopBackoffUntil, s.QuitUnfinished = time.Now().Add(desktopBackoff), false
		})
		return wait(reason, errors.Join(err, serr, relaunch()))
	}
	if err != nil {
		return abort("can't read Claude Desktop's login", err)
	}
	saved := false
	if cur != "" {
		k, ok := byUUID(accts, cur, st.ActiveDesktop)
		if !ok { // race guard: the login changed after the pre-check, or force skipped it
			return foreign(relaunch())
		}
		prev = &k
		switch err := desktop.Save(cur); {
		case err == nil:
			saved = true
		case errors.Is(err, desktop.ErrNotLoggedIn): // no token cache: backed up below in case it is a login anyway
		default:
			return abort("couldn't save Claude Desktop's login", err)
		}
	}
	if !half || running { // a half-restored login is baton's own copy, unless Desktop has run on it since
		if err := a.backupUnsaved(saved, cur); err != nil {
			return abort("couldn't back up Claude Desktop's login", err)
		}
	}

	// Saved before the first file changes, so a crash is covered too, with the account Desktop is leaving. From here on
	// a switch back stays pending instead of taking this one away.
	works := false
	still, err := a.ifPending(target, func(s *state.State) {
		switch {
		case s.LoginCheck != nil && atLoginPage: // kept until the switch is done: a retry has to know this too
			s.LoginCheck.SignedOut = true
		case running || st.RelaunchDesktop: // Desktop has been open, even if its log doesn't say on which account
			hadTurn(s)
		default:
			s.LoginCheck = nil
		}
		works = saved && !s.DesktopSignedOut(cur)
		s.DesktopHalfRestored, s.ActiveDesktop = true, prev
	})
	if err != nil {
		return abort("couldn't save baton's state", err)
	}
	if !still {
		return false, changedMeanwhile, relaunch()
	}
	if _, err := desktop.Restore(target.AccountUUID); err != nil {
		if _, err = desktop.Restore(target.AccountUUID); err != nil {
			// Desktop stays quit, never relaunched half-restored; the next try waits out a backoff
			serr := a.updateState(func(s *state.State) {
				s.DesktopBackoffUntil, s.QuitUnfinished = time.Now().Add(desktopBackoff), false
				s.DesktopHalfRestored = halfRestored() // Restore can also refuse before it changes anything
			})
			a.notify("Claude Desktop's switch failed. baton will retry.")
			return wait("Claude Desktop's switch failed", errors.Join(err, serr))
		}
	}

	shareErr := a.shareSessions(accts)
	chats, goErr := a.goOn(prev, target, nil)
	half = false
	err = errors.Join(shareErr, goErr, a.commitDesktop(prev, target, cur, works, chats), relaunch())
	if prev != nil && *prev != target && desktop.HasSnapshot(prev.AccountUUID) {
		a.OfferHandoff(*prev)
	}
	return true, "", err
}

// savedDesktop reports whether baton has a login to bring Desktop up with on k, as far as can be told from here.
func savedDesktop(accts []state.Account, k state.AccountKey) bool {
	if !slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key.AccountUUID == k.AccountUUID && x.HasDesktop }) ||
		!desktop.HasSnapshot(k.AccountUUID) {
		return false
	}
	dir, err := desktop.SnapshotDir(k.AccountUUID)
	ends := desktop.SessionExpires(dir)
	return err == nil && (ends.IsZero() || time.Now().Before(ends))
}

// loginCheckFor is how long checkLogin waits for Desktop, which may be closed all the while.
const loginCheckFor = 24 * time.Hour

func newLoginCheck(to state.AccountKey, chats map[string]time.Time) *state.LoginCheck {
	now := time.Now()
	return &state.LoginCheck{To: to, At: now, LogFrom: desktop.LogEnd(), Chats: chats, ChatsAt: now}
}

// checkLogin finds out whether the login a switch gave Desktop works. When Desktop came up at its login page instead, no
// automatic switch goes to that account until a new login has been saved, and the user is told. Not by a switch that is
// leaving that page, though: if it doesn't go through, the next tick tells them.
func (a *App) checkLogin(leaving bool) (atLoginPage bool) {
	atLoginPage, err := a.readLoginCheck(leaving)
	if err != nil {
		a.logf("check Claude Desktop's login: %v", err)
	}
	return atLoginPage
}

func (a *App) readLoginCheck(leaving bool) (atLoginPage bool, err error) {
	st, err := a.Store.State()
	if err != nil || st.LoginCheck == nil {
		return false, err
	}
	c := *st.LoginCheck
	in, err := desktop.SignInSince(c.LogFrom)
	if err != nil {
		a.logf("read Claude Desktop's log: %v", err)
	}
	late := time.Since(c.At) > loginCheckFor
	if in.Account == "" && (c.SignedOut || !in.Page && !late) {
		return c.SignedOut, nil // nothing new
	}
	unlock, err := a.Store.Lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	if st, err = a.Store.State(); err != nil || st.LoginCheck == nil || !st.LoginCheck.At.Equal(c.At) { // Desktop has been switched since
		return false, err
	}
	if !in.Page {
		if in.Account == "" {
			a.logf("Claude Desktop's log doesn't say whether the login of account %s works", c.To.AccountUUID)
		}
		if in.Account != "" && in.Account != c.To.AccountUUID {
			// The user signed in to another account, at the login page or after signing out: this login is over.
			if err := a.markDesktop(c.To.AccountUUID, false); err != nil {
				return false, err
			}
			st.LoginCheck = nil
		} else {
			hadTurn(&st)
		}
		return false, a.Store.SaveState(st)
	}
	a.logf("Claude Desktop came up at its login page for account %s", c.To.AccountUUID)
	if err := a.markDesktop(c.To.AccountUUID, false); err != nil || leaving {
		return true, err
	}
	st.LoginCheck.SignedOut = true
	if err := a.Store.SaveState(st); err != nil {
		return true, err
	}
	a.notify("Claude Desktop came up at its login page. Sign in to " + a.displayName(c.To) + " there once: from then on baton switches it by itself.")
	return true, nil
}

// markDesktop records whether baton has a login for Desktop that works for the accounts with this uuid. The caller holds
// the store's lock.
func (a *App) markDesktop(uuid string, has bool) error {
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	setDesktop(accts, uuid, has)
	return a.Store.SaveAccounts(accts)
}

func setDesktop(accts []state.Account, uuid string, has bool) {
	for i := range accts {
		if accts[i].Key.AccountUUID == uuid {
			accts[i].HasDesktop = has
		}
	}
}

// checkQuit drops what baton owes a Desktop that didn't quit in time and still runs when the switch would ask it again: it
// didn't quit for baton, and if it does later, the user quit it. One that is closed at the first look after that counts as
// having quit for the switch, since the Mac sleeping is what mostly keeps baton from looking. The caller holds desktop.lock.
func (a *App) checkQuit(st state.State) (state.State, error) {
	if !st.QuitUnfinished || ahead(st.DesktopBackoffUntil, time.Now(), desktopBackoff) {
		return st, nil
	}
	if running, err := a.Desktop.Running(); err != nil || !running {
		return st, nil
	}
	err := a.updateState(func(s *state.State) {
		s.RelaunchDesktop, s.QuitUnfinished = false, false
		st = *s
	})
	return st, err
}

// quitLate reports whether Desktop, which didn't quit in time when a switch asked it to, has quit since.
func (a *App) quitLate(st state.State) bool {
	if !st.QuitUnfinished {
		return false
	}
	running, err := a.Desktop.Running()
	return err == nil && !running
}

// reopen opens a Desktop that baton quit for a switch which doesn't go on now, but not before it has quit.
func (a *App) reopen(st state.State) error {
	if !st.RelaunchDesktop || st.DesktopHalfRestored || st.QuitUnfinished && !a.quitLate(st) {
		return nil
	}
	return a.relaunchDesktop()
}

// leaveToDaemon answers TryDesktop when Desktop would have to quit, but started this baton itself (`baton switch` in a
// Code tab): that would end this process too, halfway through the switch. The daemon does it, once the session is done.
func (a *App) leaveToDaemon(target state.AccountKey) (bool, string, error) {
	still, err := a.ifPending(target, func(*state.State) {})
	if err == nil && !still {
		return false, changedMeanwhile, nil
	}
	if unlock, free, lerr := a.Store.TryLock("daemon.lock"); lerr == nil && free {
		unlock()
		return false, "it runs this session, so it has to be done from outside: open baton, or run this in Terminal", err
	}
	return false, "it runs this session, so baton does it from the menu bar once no session is busy", err
}

// changedMeanwhile is TryDesktop's reason when the switch it was making was taken back or got another target. The next
// tick goes by what is pending then.
const changedMeanwhile = "the switch was changed meanwhile"

// waitingForOK is TryDesktop's reason while the user hasn't said yes to a restart, with the desktop setting on ask.
const waitingForOK = "waiting for your OK"

// switchQuestion asks for that yes. manual: it is about the user's own switch, else about Desktop's account, which is
// full, or only at model's limit. waiting: a chat has asked the user something, and a restart loses the question.
func switchQuestion(to, model string, manual, waiting bool) string {
	text := "Claude Desktop's account is full. Switch Desktop to " + to + "?"
	switch {
	case manual:
		text = "Switch Claude Desktop to " + to + " too?"
	case model != "":
		text = "Claude Desktop's account is at its " + model + " limit. Switch Desktop to " + to + "?"
	}
	if waiting {
		text += " A chat in it is waiting for your answer: answer it first."
	}
	return text
}

// ifPending is updateState, but changes nothing and returns false when the pending Desktop switch no longer goes to
// target: the user can switch elsewhere while Desktop quits or its login is being saved, and may have removed target.
func (a *App) ifPending(target state.AccountKey, f func(s *state.State)) (still bool, err error) {
	err = a.updateState(func(s *state.State) {
		if still = s.PendingDesktop != nil && *s.PendingDesktop == target; still {
			f(s)
		}
	})
	return still, err
}

// askedFor records that the user wants the pending switch to target now, for the tries after this one. reason is why this
// try can't make it, if that is known already.
func (a *App) askedFor(target state.AccountKey, reason string) (still bool, err error) {
	return a.ifPending(target, func(s *state.State) {
		s.WantNow()
		s.PendingReason = reason
	})
}

// shareSessions merges the Code tab sessions of every saved account. Desktop must be quit.
func (a *App) shareSessions(accts []state.Account) error {
	keys := make([]state.AccountKey, len(accts))
	for i, x := range accts {
		keys[i] = x.Key
	}
	m, err := sessions.Share(paths.DesktopDir(), paths.Home(), keys)
	if m.Removed > 0 {
		set, _ := a.Store.Settings()
		a.logf("%d chats deleted on one account are gone from the others too (copies in backups for %s)", m.Removed, state.Words(set.KeepCopies))
	}
	if m.PutBack > 0 {
		a.logf("%d chats were missing from one account's Code tab list at once: put them back", m.PutBack)
	}
	return err
}

const goOnAgain = 5 * time.Hour // see keepGoingOn

// goOn makes Desktop go on by itself, once it runs again, with the Code tab chats that a usage limit stopped before it
// moved to another account. With auto-continue that is at once, and every chat the new account has room for, but only
// once for each stop: the user may have unticked it then, and Desktop forgets that. Without it, or without room, it is
// the chats Desktop would have gone on with anyway, each at its own reset. Desktop must be quit. from is nil when baton
// doesn't know where Desktop was. only, if not nil, are the stops goOn may take up. It returns those it did.
func (a *App) goOn(from *state.AccountKey, to state.AccountKey, only map[string]time.Time) (map[string]time.Time, error) {
	set, err := a.Store.Settings()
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
	now := time.Now()
	var at time.Time
	var also []sessions.StoppedChat
	if set.AutoContinue && engine.HasRoom(us[to], "", now) {
		at = now
		also, err = sessions.Stopped(paths.DesktopDir(), paths.ClaudeHome(), to, now.Add(-set.CatchUp))
		also = slices.DeleteFunc(also, func(c sessions.StoppedChat) bool {
			skip := st.WentOn[c.ID].Equal(c.Limit.At)
			if only != nil {
				skip = !only[c.ID].Equal(c.Limit.At)
			}
			return skip || !engine.HasRoom(us[to], c.Limit.Model, now)
		})
	}
	if from == nil {
		from = &state.AccountKey{}
	}
	live, _ := sessions.Live(paths.ClaudeHome(), sessions.PidAlive) // unreadable: no chat counts as open in a terminal
	ids, gerr := sessions.GoOn(paths.DesktopDir(), *from, to, also, live, at, now)
	if len(ids) > 0 {
		a.logf("%d chats that a limit stopped go on by themselves under account %s", len(ids), to.AccountUUID)
	}
	chats := map[string]time.Time{}
	for _, c := range also {
		if slices.Contains(ids, c.ID) {
			chats[c.ID] = c.Limit.At
		}
	}
	return chats, errors.Join(err, gerr)
}

// hadTurn ends the wait for a word from Desktop after the last switch. It has been open since, so the chats of that switch
// had their turn, unless it got them too late to go on with.
func hadTurn(s *state.State) {
	c := s.LoginCheck
	if c == nil {
		return
	}
	s.LoginCheck = nil
	if time.Since(c.ChatsAt) >= sessions.ListSpan {
		return
	}
	if s.WentOn == nil {
		s.WentOn = map[string]time.Time{}
	}
	maps.DeleteFunc(s.WentOn, func(_ string, at time.Time) bool { return time.Since(at) >= state.MaxCatchUp })
	maps.Copy(s.WentOn, c.Chats)
}

// keepGoingOn enters the chats of the last switch anew every few hours while Desktop stays closed: it drops those that
// should have gone on 6 hours ago.
func (a *App) keepGoingOn() error {
	due := func() (*state.LoginCheck, error) {
		st, err := a.Store.State()
		c := st.LoginCheck // none: Desktop has been open
		if err != nil || c == nil || len(c.Chats) == 0 || st.DesktopDisabled || ahead(c.ChatsAt.Add(goOnAgain), time.Now(), goOnAgain) {
			return nil, err
		}
		us, err := a.Store.Usage()
		if err != nil || !engine.HasRoom(us[c.To], "", time.Now()) {
			return nil, err
		}
		return c, nil
	}
	if c, err := due(); c == nil {
		return err
	}
	unlock, ok, err := a.Store.TryLock("desktop.lock")
	if err != nil || !ok {
		return err
	}
	defer unlock()
	c, err := due() // again: Desktop may have been switched just now
	if c == nil {
		return err
	}
	if running, err := a.Desktop.Running(); err != nil || running {
		return err
	}
	_, err = a.goOn(nil, c.To, c.Chats)
	return errors.Join(err, a.updateState(func(s *state.State) {
		if s.LoginCheck != nil {
			s.LoginCheck.ChatsAt = time.Now()
		}
	}))
}

// nothingToSwitch answers TryDesktop when nothing is pending or Desktop switching is paused. A Desktop baton quit
// for a switch that has gone away since is relaunched, but never on a half-restored login, and not before it has quit.
// Before taking desktop.lock, TryDesktop calls it only when there is nothing to relaunch or repair.
func (a *App) nothingToSwitch(st state.State, force bool) (bool, string, error) {
	err := a.reopen(st)
	if !st.DesktopDisabled || !force && a.leavesDesktop() { // left alone anyway: a pause changes nothing
		return false, "", err
	}
	if force { // asked for by name: an error, not just a reason
		err = errors.Join(errDesktopPaused, err)
	}
	return false, errDesktopPaused.Error(), err
}

// halfRestored reports whether Desktop's files still look half-restored after a restore that began: Restore removes
// the account from config.json first and puts it back last. Unreadable counts as half-restored.
func halfRestored() bool {
	cur, err := desktop.CurrentAccountUUID()
	return err != nil || cur == ""
}

// checkHalfRestored drops a DesktopHalfRestored that no longer holds (Desktop names an account again: the restore had
// finished or never changed anything, or the user signed in). While it does hold and no switch is pending, it makes
// one pending that puts back the login Desktop had, else the one of Claude Code's account. The caller holds
// desktop.lock.
func (a *App) checkHalfRestored(st state.State) (state.State, error) {
	if !st.DesktopHalfRestored {
		return st, nil
	}
	half := halfRestored()
	err := a.updateState(func(s *state.State) {
		s.DesktopHalfRestored = half
		if half && s.PendingDesktop == nil && !s.DesktopDisabled {
			to := s.ActiveCode
			if s.ActiveDesktop != nil && desktop.HasSnapshot(s.ActiveDesktop.AccountUUID) {
				to = s.ActiveDesktop
			}
			if to != nil {
				s.PendingDesktop, s.PendingSince, s.PendingManual = to, time.Now(), true
			}
		}
		st = *s
	})
	return st, err
}

// relaunchDesktop starts Desktop again after baton quit it for a switch, unless it is running, and clears that debt.
func (a *App) relaunchDesktop() error {
	if running, err := a.Desktop.Running(); err != nil || !running {
		if err := a.Desktop.Launch(); err != nil {
			return err
		}
	}
	return a.updateState(func(s *state.State) {
		if s.RelaunchDesktop = false; s.QuitUnfinished { // it has quit after all: the next switch needn't wait
			s.QuitUnfinished, s.DesktopBackoffUntil = false, time.Time{}
		}
	})
}

// backupUnsaved copies Desktop's login aside when it is about to be replaced without a snapshot but still has
// cookies, so a login baton doesn't recognize (no token cache, no account uuid) is never destroyed.
func (a *App) backupUnsaved(saved bool, uuid string) error {
	if _, err := os.Lstat(filepath.Join(paths.DesktopDir(), "Cookies")); saved || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if uuid == "" {
		uuid = "unknown"
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	return desktop.BackupLogin(filepath.Join(paths.Home(), "backups", ts+unsavedTag+uuid))
}

const unsavedTag = "-unsaved-"

// pruneBackups removes the logins backupUnsaved and the chat records sessions.Share put aside longer than keep before
// now, going by the time in their names. The first-run backup stays.
func pruneBackups(now time.Time, keep time.Duration) error {
	dir := filepath.Join(paths.Home(), "backups")
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		ts, _, ok := strings.Cut(e.Name(), unsavedTag)
		if !ok {
			ts, ok = strings.CutSuffix(e.Name(), sessions.RemovedTag)
		}
		if t, err := time.Parse(time.RFC3339, ts); ok && err == nil && now.Sub(t) > keep {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// commitDesktop records Desktop on target, with the chats that go on there. works is whether the login just saved for the
// account savedUUID does. Whether the new one works shows once Desktop runs: see checkLogin.
func (a *App) commitDesktop(from *state.AccountKey, target state.AccountKey, savedUUID string, works bool, chats map[string]time.Time) error {
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	if works {
		if err := a.markDesktop(savedUUID, true); err != nil {
			return err
		}
	}
	a.logf("switched Claude Desktop to %s", target.AccountUUID)
	st.ActiveDesktop, st.DesktopBackoffUntil, st.QuitUnfinished, st.DesktopHalfRestored = &target, time.Time{}, false, false
	st.LoginCheck = newLoginCheck(target, chats)
	if from != nil && *from != target {
		x := state.Switched{From: *from, To: target, Desktop: true}
		if st.PendingManual {
			x.Why = state.WhyAsked
		}
		a.remember(x)
	}
	if st.PendingDesktop != nil && *st.PendingDesktop == target {
		st.ClearPending()
	}
	return a.Store.SaveState(st)
}

// LaterButton is the title of the button that postpones a Desktop switch, like "Wait 30 Minutes".
func (a *App) LaterButton() string {
	set, _ := a.Store.Settings() // unreadable: the default
	title := "Wait"
	for _, w := range strings.Fields(state.Words(set.Postpone)) {
		title += " " + strings.ToUpper(w[:1]) + w[1:]
	}
	return title
}

// PostponeDesktop holds the pending Desktop switch back for as long as the postpone setting says; after that the user is
// told again. "Switch Desktop now" still goes through.
func (a *App) PostponeDesktop() error {
	set, err := a.Store.Settings()
	if err != nil {
		return err
	}
	none := false
	err = a.updateState(func(s *state.State) {
		if s.PendingDesktop == nil {
			none = true
			return
		}
		s.PostponedUntil, s.NoticeSince = time.Now().Add(set.Postpone), time.Time{}
		if set.Desktop == state.DesktopAsk { // a yes they gave is over: they are asked again
			s.PendingAsked = false
		}
		s.PendingReason = "postponed until " + s.PostponedUntil.Local().Format("15:04")
	})
	if err == nil && none {
		return errors.New("No Desktop switch is waiting.")
	}
	return err
}

// DesktopUntested is why automatic Desktop switching is held back on a Desktop newer than baton was tested with;
// else "". Such a Desktop still switches automatically, but only while every other doctor Desktop check passes
// outright, warnings included. An unreadable version (Desktop not in /Applications) holds nothing back.
func (a *App) DesktopUntested() string {
	v, err := desktop.Version(paths.DesktopInfoPlist())
	if err != nil || !desktop.Untested(v) {
		return ""
	}
	return holdUntested(v, doctor.Desktop(a.DoctorEnv()))
}

// holdUntested picks the first Desktop check, other than the version itself, that didn't pass outright.
func holdUntested(v string, checks []doctor.Check) string {
	for _, c := range checks {
		if !c.OK && c.Name != doctor.DesktopVersionCheck {
			why := "Claude Desktop " + v + " isn't tested yet and the " + c.Name + " check didn't pass"
			if c.Detail != "" {
				why += ": " + c.Detail
			}
			return why
		}
	}
	return ""
}

// restartInputs gathers the restart rule's inputs for a switch to target; anything unreadable counts against restarting.
// early allows one before Desktop's account is full. room: that account is under the switch point.
func (a *App) restartInputs(st state.State, set state.Settings, target state.AccountKey, early bool) (in engine.RestartInputs, room bool) {
	idle := a.idle
	if idle == nil {
		idle = engine.InputIdle
	}
	d, err := idle()
	if err != nil {
		d = 0
	}
	front := a.front
	if front == nil {
		front = desktop.Frontmost
	}
	inFront, ferr := front()
	live, err := sessions.Live(paths.ClaudeHome(), sessions.PidAlive)
	tab := sessions.CodeTabOf(live)
	in = engine.RestartInputs{
		DesktopFront:   inFront || ferr != nil,
		SessionBusy:    err != nil || tab.Busy,
		InputIdle:      d,
		CurrentLimited: true, // no baton account on Desktop: nothing to protect
		Now:            time.Now(),
		PendingSince:   st.PendingSince,
		PostponedUntil: st.PostponedUntil,
		Notice:         set.DesktopNotice,
		Waiting:        tab.Waiting,
		AskedAt:        tab.Asked,
	}
	if in.Waiting {
		in.Notice = max(in.Notice, set.ChatNotice)
	}
	// The user asked for it, or Desktop's login is half-restored and so on no account: no need to wait for a limit.
	if st.ActiveDesktop != nil && !st.PendingManual && !st.DesktopHalfRestored {
		// only a real limit, not the 95% threshold: a Desktop restart is disruptive
		us, err := a.Store.Usage()
		u := us[*st.ActiveDesktop]
		in.CurrentLimited = err == nil && (engine.Limited(u, in.Now) || engine.StillStopped(u, st.PendingSince, in.Now) != "")
		room = err == nil && !engine.Exhausted(u, set, in.Now)
		full := engine.RealLimit
		// Before that it may go too, if nobody notices. Once it wouldn't quit for that, it isn't asked again.
		if early && set.Quiet > 0 && !in.CurrentLimited && st.AutoSwitch && !st.EarlyRefused && engine.LeavesEarly(u, us[target], set, in.Now) {
			in.NearLimit, full = true, engine.SwitchPoint(set)
			long := set.Quiet << min(st.EarlyTold, 10) // twice as long after each notice that the user came back to
			in.Quiet = a.quiet(tab, min(d, in.Now.Sub(tab.Changed)) >= long)
		}
		in.BackAt = engine.BackSoon(u, full, set.StayWithin, in.Now)
	}
	if !ahead(in.PostponedUntil, in.Now, state.MaxPostpone) {
		in.PostponedUntil = time.Time{}
	}
	return in, room
}

// quiet reports whether a restart of Desktop would disturb nothing and nobody: long says that the user has been away from
// the Mac for a while and the Code tab's chats have been done for as long; besides, no command may run in it.
func (a *App) quiet(tab sessions.CodeTab, long bool) bool {
	if !long || tab.Busy || tab.Waiting || tab.Running {
		return false
	}
	n, err := a.Desktop.Commands()
	return err == nil && n == 0
}

// BestTarget picks where `baton switch` goes when the user names no account: the one with the most room, whatever
// auto-switch's margin and pause.
func (a *App) BestTarget() (state.AccountKey, error) {
	st, err := a.Store.State()
	if err != nil {
		return state.AccountKey{}, err
	}
	if st.ActiveCode == nil {
		return state.AccountKey{}, errNoActiveCode
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return state.AccountKey{}, err
	}
	usage, err := a.Store.Usage()
	if err != nil {
		return state.AccountKey{}, err
	}
	set, err := a.Store.Settings()
	if err != nil {
		return state.AccountKey{}, err
	}
	for _, limit := range engine.WithRoom(set) {
		if k, ok := engine.Best(accts, usage, *st.ActiveCode, limit, time.Now()); ok {
			return k, nil
		}
	}
	return state.AccountKey{}, errNoCandidate
}
