package app

import (
	"encoding/json"
	"io"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

// limitHitGrace: a limit reported this soon after a switch may come from a session still on the old account.
const limitHitGrace = 2 * time.Minute

// ClaudeHook handles a Claude Code hook event read from r. Only StopFailure with error "rate_limit" does
// anything: the active account is marked full at once, so the next tick switches without waiting for a usage
// reading the endpoint may refuse. Other events and bad input are ignored, so the hook never gets in the way.
func (a *App) ClaudeHook(r io.Reader) error {
	var ev struct {
		Event string `json:"hook_event_name"`
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&ev) != nil || ev.Event != "StopFailure" || ev.Error != "rate_limit" {
		return nil
	}
	_, err := a.LimitHit(time.Now())
	return err
}

// LimitHit records that Claude Code just hit the active account's limit: its 5h window reads 100% until its known
// reset, or for staleAfter when none is known. The next good usage reading replaces the window, but the mark
// (HitUntil) outlives it for at most staleAfter, so a short-lived 429 doesn't hold a healthy account for hours;
// a real limit is hit again, or shows in the readings.
func (a *App) LimitHit(now time.Time) (bool, error) {
	unlock, err := a.Store.Lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil || st.ActiveCode == nil || now.Sub(st.LastSwitch) < limitHitGrace {
		return false, err
	}
	us, err := a.Store.Usage()
	if err != nil {
		return false, err
	}
	u := us[*st.ActiveCode]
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
	us[*st.ActiveCode] = u
	if err := a.Store.SaveUsage(us); err != nil {
		return false, err
	}
	a.logf("account %s hit its limit in Claude Code", st.ActiveCode.AccountUUID)
	return true, nil
}
