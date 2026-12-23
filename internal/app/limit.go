package app

import (
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/sessions"
	"github.com/DogukanK/baton/internal/state"
)

// limitHitGrace: a limit reported this soon after a switch may come from a session still on the old account.
const limitHitGrace = 2 * time.Minute

// ClaudeHook handles a Claude Code hook event read from r. Only StopFailure with error "rate_limit" does
// anything: the account of the app the session runs in is marked full at once, so the next tick switches without
// waiting for a usage reading the endpoint may refuse. Other events and bad input are ignored, so the hook never gets in the way.
func (a *App) ClaudeHook(r io.Reader) error {
	var ev struct {
		Event   string `json:"hook_event_name"`
		Error   string `json:"error"`
		Session string `json:"session_id"`
	}
	if json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&ev) != nil || ev.Event != "StopFailure" || ev.Error != "rate_limit" {
		return nil
	}
	_, err := a.LimitHit(time.Now(), inDesktop(ev.Session))
	return err
}

// inDesktop reports whether the session this hook runs for is one of Claude Desktop's Code tab. Those use Desktop's
// login, not Claude Code's. When it can't be told, the session counts as Claude Code's own.
func inDesktop(session string) bool {
	live, _ := sessions.Live(paths.ClaudeHome(), sessions.PidAlive) // unreadable: the environment decides
	return sessions.InDesktop(live, session, os.Getenv("CLAUDE_CODE_ENTRYPOINT"))
}

// LimitHit records that Claude Code, or with inDesktop set Claude Desktop, just hit its account's limit: the 5h window reads 100% until its known
// reset, or for staleAfter when none is known. The next good usage reading replaces the window, but the mark
// (HitUntil) outlives it for at most staleAfter, so a short-lived 429 doesn't hold a healthy account for hours;
// a real limit is hit again, or shows in the readings.
func (a *App) LimitHit(now time.Time, inDesktop bool) (bool, error) {
	unlock, err := a.Store.Lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil {
		return false, err
	}
	k, where := st.ActiveCode, "Claude Code"
	if inDesktop {
		k, where = st.ActiveDesktop, "Claude Desktop"
		// Signed in by hand to another account, state.json can still name the one before
		if cur, in, err := desktop.LoginState(paths.DesktopDir()); err == nil && in && cur != "" && k != nil {
			accts, err := a.Store.Accounts()
			if err != nil {
				return false, err
			}
			signedIn, ok := byUUID(accts, cur, k)
			if !ok {
				return false, nil // an account baton doesn't manage
			}
			k = &signedIn
		}
	}
	// The grace is about Claude Code's switches: a Desktop session ends when Desktop changes accounts.
	// Abs: a switch that finished while this waited for the lock is a little ahead of now and still counts; one dated
	// far ahead (the clock was wrong) doesn't
	if k == nil || (!inDesktop && now.Sub(st.LastSwitch).Abs() < limitHitGrace) {
		return false, nil
	}
	us, err := a.Store.Usage()
	if err != nil {
		return false, err
	}
	u := us[*k]
	until := now.Add(staleAfter)
	for _, w := range []*state.Window{u.FiveHour, u.SevenDay} {
		if w != nil && w.ResetsAt.After(now) && (w.Pct >= 100 || w == u.FiveHour) {
			until = w.ResetsAt // the window that's out, or else the 5h one, decides when room comes back
		}
	}
	u.FiveHour = &state.Window{Pct: 100, ResetsAt: until}
	u.Limited, u.HitUntil = true, until
	if latest := now.Add(staleAfter); until.After(latest) {
		u.HitUntil = latest
	}
	us[*k] = u
	if err := a.Store.SaveUsage(us); err != nil {
		return false, err
	}
	a.logf("account %s hit its limit in %s", k.AccountUUID, where)
	return true, nil
}

// resumeWait bounds how long ResumeAfterSwitch waits for the daemon to switch; it polls every resumePoll.
// Vars so tests can shorten them. The hook's own timeout (300 s in the README) must stay above resumeWait
// plus resumeSettle.
var resumeWait, resumePoll = 4 * time.Minute, 2 * time.Second

// resumeSettle is how long after a switch a session is woken. Claude Code keeps the login it read from the Keychain
// for up to 30 s; woken sooner, a session could go on with the old account and stop again, with no second wake.
var resumeSettle = 35 * time.Second

// ResumeAfterSwitch serves `baton hook --resume`, an asyncRewake StopFailure hook. After a rate_limit stop it waits
// until baton has switched Claude Code to an account with room and resumeSettle has passed, then returns the message
// that wakes the session (the caller prints it to stderr and exits 2). It returns "" to leave the session alone:
// another event, a session in Desktop's Code tab (it doesn't move with Claude Code, and would only stop again and hold
// Desktop's own switch back), the autocontinue setting off, no switch within resumeWait, or this session already woken for this
// switch.
func (a *App) ResumeAfterSwitch(r io.Reader) (string, error) {
	var ev struct {
		Event   string `json:"hook_event_name"`
		Error   string `json:"error"`
		Session string `json:"session_id"`
	}
	if json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&ev) != nil || ev.Event != "StopFailure" || ev.Error != "rate_limit" || ev.Session == "" || inDesktop(ev.Session) {
		return "", nil
	}
	// a switch just before the stop counts too: the turn may have failed on the old account (see limitHitGrace)
	since := time.Now().Add(-limitHitGrace)
	for deadline := time.Now().Add(resumeWait); ; time.Sleep(resumePoll) {
		// read each poll: turning auto-continue off also stops a hook that is already waiting
		if set, err := a.Store.Settings(); err != nil || !set.AutoContinue {
			return "", err
		}
		st, err := a.Store.State()
		if err != nil {
			return "", err
		}
		settling := false
		// a session already woken for this switch waits for the next one
		if st.ActiveCode != nil && st.LastSwitch.After(since) && !st.Resumed[ev.Session].Equal(st.LastSwitch) {
			us, err := a.Store.Usage()
			if err != nil {
				return "", err
			}
			switch {
			case engine.Limited(us[*st.ActiveCode], time.Now()):
			case time.Since(st.LastSwitch) < resumeSettle:
				settling = st.LastSwitch.Before(deadline) // a switch in time gets its full delay, past the deadline too
			default:
				if msg, err := a.resumeOnce(ev.Session, *st.ActiveCode); msg != "" || err != nil {
					return msg, err
				}
			}
		}
		if !settling && time.Now().After(deadline) {
			return "", nil
		}
	}
}

// resumeOnce records that session was woken for the current switch and returns the wake message, or "" when it
// already was: a session that hits a limit again right after waking must not loop.
func (a *App) resumeOnce(session string, to state.AccountKey) (msg string, err error) {
	err = a.updateState(func(st *state.State) {
		if st.Resumed[session].Equal(st.LastSwitch) {
			return
		}
		for s, t := range st.Resumed {
			if time.Since(t) > 24*time.Hour {
				delete(st.Resumed, s)
			}
		}
		if st.Resumed == nil {
			st.Resumed = map[string]time.Time{}
		}
		st.Resumed[session] = st.LastSwitch
		msg = "baton switched Claude Code to " + a.displayName(to) + ". Continue the task you were doing before the usage limit."
	})
	if err != nil {
		return "", err
	}
	if msg != "" {
		a.logf("woke session %s after the switch to %s", session, to.AccountUUID)
	}
	return msg, nil
}
