package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/state"
)

// remember notes a switch for the Settings window. It is only that, so a failure stops nothing. The caller holds the
// store lock.
func (a *App) remember(x state.Switched) {
	x.At = a.clock()
	if err := a.Store.AddHistory(x); err != nil {
		a.logf("note the switch in history.json: %v", err)
	}
}

// whyLimit says which limit made auto-switch leave an account used like u: the one that is the furthest over p.
func whyLimit(u state.Usage, p engine.Point, now time.Time) (limit string, pct float64) {
	over := 0.0
	for _, w := range p.Windows(u, now) {
		if by := w.Pct - w.Full; by >= 0 && (limit == "" || by > over) {
			limit, pct, over = w.Name, w.Pct, by
		}
	}
	if m := engine.StoppedModel(u, now); limit == "" && m != "" {
		return m, 100
	}
	return limit, pct // none: Claude Code ran into a limit the readings don't show
}

// historyShow is how many switches the Settings window shows.
const historyShow = 8

// historyRow are the last switches, or false when there are none.
func (a *App) historyRow(now time.Time) (SettingsRow, bool) {
	h, err := a.Store.History()
	if err != nil || len(h) == 0 {
		return SettingsRow{}, false
	}
	accts, _ := a.Store.Accounts() // unreadable: the menu says so
	all := names(accts)
	name := func(k state.AccountKey) string {
		if n := all[k]; n != "" {
			return n
		}
		return "a removed account"
	}
	var lines []string
	for _, x := range h[:min(len(h), historyShow)] {
		app := "Claude Code"
		if x.Desktop {
			app = "Desktop"
		}
		lines = append(lines, fmt.Sprintf("%s · %s: %s → %s%s", clockLabel(x.At, now), app, name(x.From), name(x.To), why(x)))
	}
	return SettingsRow{Name: "history", Label: "Recent switches", Help: strings.Join(lines, "\n"), Kind: RowText}, true
}

func why(x state.Switched) string {
	switch {
	case x.Why == state.WhyAsked:
		return " (by you)"
	case x.Why == state.WhyLogin:
		return " (you logged in)"
	case x.Why == state.WhyLimit && x.Limit != "":
		return fmt.Sprintf(" (%s limit at %.0f%%)", x.Limit, x.Pct)
	case x.Why == state.WhyLimit:
		return " (at a limit)"
	}
	return ""
}

var errMovedOn = errors.New("Claude Code has been switched since, so baton left it where it is.")

// stayFor is how long SwitchBack holds when nobody knows when the account has room again.
const stayFor = 5 * time.Hour

// SwitchBack undoes an automatic switch from one account to another, if Claude Code is still there. The user wants to use
// up from: until its limits reset, auto-switch leaves it only when work on it stops.
func (a *App) SwitchBack(ctx context.Context, from, to state.AccountKey) error {
	a.FollowCodeLogin(ctx)
	us, err := a.Store.Usage()
	if err != nil {
		return err
	}
	set, err := a.Store.Settings()
	if err != nil {
		return err
	}
	now, until := a.clock(), time.Time{}
	for _, w := range engine.SwitchPoint(set).Windows(us[from], now) {
		if w.Pct >= w.Full && w.ResetsAt.After(until) {
			until = w.ResetsAt
		}
	}
	if until.IsZero() && (engine.Exhausted(us[from], set, now) || engine.Stopped(us[from], now)) {
		until = now.Add(stayFor)
	}
	var stay *state.Stay // none for an account that has room again: auto-switch has no reason to leave it
	if !until.IsZero() {
		stay = &state.Stay{On: from, Until: until}
	}
	moved := false
	// before the switch: a tick right after it must know already
	err = a.updateState(func(s *state.State) {
		if moved = s.ActiveCode == nil || *s.ActiveCode != to; !moved {
			s.Stay = stay
		}
	})
	if err != nil {
		return err
	}
	if moved {
		return errMovedOn
	}
	if err := a.SwitchCode(ctx, from); err != nil {
		return errors.Join(err, a.updateState(func(s *state.State) { s.Stay = nil }))
	}
	return nil
}
