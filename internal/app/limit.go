package app

import (
	"cmp"
	"encoding/json"
	"io"
	"os"
	"slices"
	"time"

	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/sessions"
	"github.com/DogukanK/baton/internal/state"
)

// limitHitGrace: a limit reported this soon after a switch may come from a session still on the old account.
const limitHitGrace = 2 * time.Minute

// stop is what Claude Code tells its StopFailure hook about a turn that a limit stopped.
type stop struct {
	Event      string `json:"hook_event_name"`
	Error      string `json:"error"`
	Session    string `json:"session_id"`
	Transcript string `json:"transcript_path"`
	Message    string `json:"last_assistant_message"`
}

// readStop reads the hook's input. ok is false for other events, other errors and bad input.
func readStop(r io.Reader) (ev stop, ok bool) {
	err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&ev)
	return ev, err == nil && ev.Event == "StopFailure" && ev.Error == "rate_limit"
}

// recordWait is how long limit waits for Claude Code's record of the stop, which it writes just after it has started
// the hook (0.1 s in 2.1.353).
var recordWait = 2 * time.Second

// limit is what stopped the turn: as recorded in the chat, with the exact reset, or else as far as the message says.
// ok is false when the server was only busy, which has the same error.
func (ev stop) limit() (l sessions.Limit, ok bool) {
	l, ok = sessions.LimitFromMessage(ev.Message)
	if !ok || ev.Transcript == "" {
		return l, ok
	}
	for end := time.Now().Add(recordWait); ; time.Sleep(20 * time.Millisecond) {
		// an older record is of an earlier stop
		if rec, ok := sessions.StoppedAtLimit(ev.Transcript); ok && time.Since(rec.At) < time.Minute {
			return rec, true
		}
		if time.Now().After(end) {
			return l, true
		}
	}
}

// ClaudeHook handles a Claude Code hook event read from r. Only a turn stopped by a usage limit does anything: the
// account of the app the session runs in is marked full at once, so the next tick switches without waiting for a usage
// reading the endpoint may refuse. Everything else is ignored, so the hook never gets in the way.
func (a *App) ClaudeHook(r io.Reader) error {
	ev, ok := readStop(r)
	if !ok {
		return nil
	}
	l, ok := ev.limit()
	if !ok {
		return nil
	}
	_, err := a.LimitHit(time.Now(), inDesktop(ev.Session), l)
	return err
}

// inDesktop reports whether the session this hook runs for is one of Claude Desktop's Code tab. Those use Desktop's
// login, not Claude Code's. When it can't be told, the session counts as Claude Code's own.
func inDesktop(session string) bool {
	live, _ := sessions.Live(paths.ClaudeHome(), sessions.PidAlive) // unreadable: the environment decides
	return sessions.InDesktop(live, session, os.Getenv("CLAUDE_CODE_ENTRYPOINT"))
}

// LimitHit records that Claude Code, or with inDesktop set Claude Desktop, just hit limit l of its account.
func (a *App) LimitHit(now time.Time, inDesktop bool, l sessions.Limit) (bool, error) {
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
	us[*k] = markFull(us[*k], l, now)
	if err := a.Store.SaveUsage(us); err != nil {
		return false, err
	}
	a.logf("account %s hit its %s limit in %s", k.AccountUUID, cmp.Or(l.Model, l.Kind, "usage"), where)
	return true, nil
}

// markFull is u after limit l was hit: the window it is about reads 100% until its reset. The next good usage reading
// replaces the window, but the mark (HitUntil) outlives it for at most staleAfter, for a reading that lags behind. Only
// the mark is set when nothing says when the limit ends, or for one the usage numbers don't show, like paid extra use.
func markFull(u state.Usage, l sessions.Limit, now time.Time) state.Usage {
	reset, until := l.Resets, now.Add(staleAfter)
	full := func(was *state.Window) *state.Window { // was as last read
		if !reset.After(now) && was != nil {
			reset = was.ResetsAt
		}
		if !reset.After(now) {
			return was
		}
		return &state.Window{Pct: 100, ResetsAt: reset}
	}
	switch i := slices.IndexFunc(u.Models, func(m state.Model) bool { return m.Name == l.Model }); {
	case i >= 0:
		u.Models[i].Window = *full(&u.Models[i].Window)
	case l.Model != "":
		if w := full(nil); w != nil {
			u.Models = append(u.Models, state.Model{Name: l.Model, Window: *w})
		}
	case l.Kind == sessions.SevenDay:
		u.SevenDay = full(u.SevenDay)
	case l.Kind == sessions.FiveHour, l.Kind == "":
		u.FiveHour = full(u.FiveHour)
	}
	if reset.After(now) && reset.Before(until) {
		until = reset
	}
	if l.Model == "" {
		u.Limited = true
	} else if u.HitModel == "" && now.Before(u.HitUntil) {
		return u // the whole account is out already
	}
	u.HitUntil, u.HitModel = until, l.Model
	return u
}

// resumeWait bounds how long ResumeAfterSwitch waits for the daemon to switch; it polls every resumePoll.
// Vars so tests can shorten them. The hook's own timeout (300 s in the README) must stay above resumeWait plus
// recordWait, resumeSettle and two polls.
var resumeWait, resumePoll = 4 * time.Minute, 2 * time.Second

// resumeSettle is how long after a switch a session is woken. Claude Code keeps the login it read from the Keychain
// for up to 30 s; woken sooner, a session could go on with the old account and stop again, with no second wake.
var resumeSettle = 35 * time.Second

// limitMenu: at a limit that resets later than this from now Claude Code opens a menu instead of waiting, and a session that
// is woken goes on only once the user has pressed Enter there (2.1.353).
const limitMenu = 24 * time.Hour

// ResumeAfterSwitch serves `baton hook --resume`, an asyncRewake StopFailure hook. After a rate_limit stop it waits
// until baton has switched Claude Code to an account with room and resumeSettle has passed, then returns the message
// that wakes the session (the caller prints it to stderr and exits 2). It returns "" to leave the session alone:
// another event, a session in Desktop's Code tab (it doesn't move with Claude Code, and would only stop again and hold
// Desktop's own switch back), the autocontinue setting off, no switch within resumeWait, or nothing left to wake. So that
// the daemon knows what a switch does, it notes the session in state.json's StoppedSessions, with its own process id.
func (a *App) ResumeAfterSwitch(r io.Reader) (msg string, err error) {
	return a.resumeAfterSwitch(r, os.Getpid())
}

// waiter is a hook that waits for a switch, to wake its session.
type waiter struct {
	session         string
	stopped         *state.StoppedSession // what it notes; nil when no limit did it: the server was only busy
	noted           bool
	seen            bool // Claude Code has listed the session as open
	since, deadline time.Time
}

func (a *App) resumeAfterSwitch(r io.Reader, hook int) (msg string, err error) {
	ev, ok := readStop(r)
	if !ok || ev.Session == "" || inDesktop(ev.Session) {
		return "", nil
	}
	l, limited := ev.limit()
	// a switch just before the stop counts too: the turn may have failed on the old account (see limitHitGrace)
	w := waiter{session: ev.Session, since: time.Now().Add(-limitHitGrace), deadline: time.Now().Add(resumeWait)}
	if limited {
		// Its menu is open? Without Claude Code's record nobody knows how far away the end of a week is.
		menu := time.Until(l.Resets) > limitMenu || l.Resets.IsZero() && (l.Kind == sessions.SevenDay || l.Model != "")
		w.stopped = &state.StoppedSession{Hook: hook, Since: time.Now(), Asks: menu || !questionOff(os.Getenv(doctor.AccountDialogEnv)), Model: l.Model}
	}
	for {
		msg, wait, err := a.look(&w)
		if !wait {
			return msg, err
		}
		time.Sleep(resumePoll)
	}
}

// look is one look of w: the message that wakes its session, or whether to wait on. An error may be gone at the next one.
func (a *App) look(w *waiter) (msg string, wait bool, err error) {
	wait = time.Now().Before(w.deadline)
	live, _ := sessions.Live(paths.ClaudeHome(), sessions.PidAlive)
	switch open, known := sessions.IsOpen(live, w.session); {
	case open:
		w.seen = true
	case known && w.seen: // closed, or it has begun another chat, with /clear
		return "", false, a.updateState(func(st *state.State) { delete(st.StoppedSessions, w.session) })
	}
	if w.stopped != nil && !w.noted {
		err := a.updateState(func(st *state.State) {
			checkStopped(st)
			if st.StoppedSessions == nil {
				st.StoppedSessions = map[string]state.StoppedSession{}
			}
			st.StoppedSessions[w.session] = *w.stopped
		})
		if err != nil {
			return "", wait, err
		}
		w.noted = true
	}
	set, err := a.Store.Settings()
	if err != nil {
		return "", wait, err
	}
	if !set.AutoContinue { // read each time: turning it off also stops a hook that is already waiting
		return "", false, nil
	}
	st, err := a.Store.State()
	if err != nil {
		return "", wait, err
	}
	if w.noted && st.StoppedSessions[w.session].Hook != w.stopped.Hook { // it has stopped again: that hook waits, or has woken it
		return "", false, nil
	}
	// a session already woken for this switch waits for the next one
	if st.ActiveCode == nil || !st.LastSwitch.After(w.since) || st.Resumed[w.session].Equal(st.LastSwitch) {
		return "", wait, nil
	}
	model := ""
	if w.stopped != nil {
		model = w.stopped.Model
	}
	us, err := a.Store.Usage()
	if err != nil || !engine.HasRoom(us[*st.ActiveCode], model, time.Now()) {
		return "", wait, err
	}
	if time.Since(st.LastSwitch) < resumeSettle {
		// A switch while it still waited gets its full delay, past the deadline too. Both are taken by their age, since the
		// deadline moves on while the Mac sleeps.
		return "", wait || time.Since(w.deadline)-time.Since(st.LastSwitch) <= resumePoll, nil
	}
	msg, err = a.resumeOnce(w.session, *st.ActiveCode)
	return msg, wait && msg == "", err
}

// hookLife is how long the process id of a hook counts. A hook waits for minutes, or longer while the Mac sleeps. Later, or
// after a restart, another process can have its number, one that never ends.
const hookLife = 24 * time.Hour

// checkStopped goes through the sessions st says have stopped: one without its hook needs the user now, unless it is closed.
// It reports whether anything has changed.
func checkStopped(st *state.State) (changed bool) {
	if len(st.StoppedSessions) == 0 {
		return false
	}
	live, _ := sessions.Live(paths.ClaudeHome(), sessions.PidAlive)
	for id, s := range st.StoppedSessions {
		if s.Hook != 0 && time.Since(s.Since).Abs() < hookLife && sessions.PidAlive(s.Hook) {
			continue // that one looks after its session
		}
		if open, known := sessions.IsOpen(live, id); known && !open {
			delete(st.StoppedSessions, id)
			changed = true
		} else if s.Hook != 0 {
			s.Hook, changed = 0, true
			st.StoppedSessions[id] = s
		}
	}
	return changed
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
		delete(st.StoppedSessions, session)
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
