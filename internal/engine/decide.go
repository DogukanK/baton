// Package engine holds baton's pure switching logic: when and where to switch, and whether Desktop may restart.
package engine

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

type Decision struct {
	Switch             bool
	Target             state.AccountKey
	Reason             string
	NotifyAllExhausted bool
	StayUntil          time.Time // the account in use is out, but has room again so soon that leaving it gains nothing
}

// Point is the usage of each of an account's limits from which on that limit counts as full.
type Point struct{ FiveHour, SevenDay float64 }

// RealLimit is where Claude refuses requests.
var RealLimit = Point{100, 100}

// SwitchPoint is where auto-switch leaves an account.
func SwitchPoint(set state.Settings) Point {
	if set.WeeklyPct == 0 {
		return Point{set.ThresholdPct, set.ThresholdPct}
	}
	return Point{set.ThresholdPct, set.WeeklyPct}
}

// Under is p, lower by so many percentage points, but by half of it at most: below a low switch point something has to
// be left.
func (p Point) Under(points float64) Point {
	return Point{p.FiveHour - min(points, p.FiveHour/2), p.SevenDay - min(points, p.SevenDay/2)}
}

// Window is one of an account's limits.
type Window struct {
	Name string // as in "its weekly limit"
	state.Window
	Full float64 // the usage from which on it counts as full
}

// Windows are the limits u has numbers for, without those whose reset time has passed at now: they count as 0. A failed
// or rate-limited reading keeps its last numbers: usage only grows inside a window, so they are a floor until the reset.
func (p Point) Windows(u state.Usage, now time.Time) (ws []Window) {
	add := func(name string, w *state.Window, full float64) {
		if w != nil && (w.ResetsAt.IsZero() || !w.ResetsAt.Before(now)) {
			ws = append(ws, Window{name, *w, full})
		}
	}
	add("5-hour", u.FiveHour, p.FiveHour)
	add("weekly", u.SevenDay, p.SevenDay)
	return ws
}

// hit reports whether Claude Code ran into a limit at now that the usage endpoint doesn't show yet, or doesn't report at all.
func hit(u state.Usage, now time.Time) bool { return now.Before(u.HitUntil) && u.HitModel == "" }

// over reports whether one of u's limits is full at now.
func (p Point) over(u state.Usage, now time.Time) bool {
	return hit(u, now) || slices.ContainsFunc(p.Windows(u, now), func(w Window) bool { return w.Pct >= w.Full })
}

// maxPct is the higher of the 5h and 7d percentages at now; ok is false when usage has no numbers.
func maxPct(u state.Usage, now time.Time) (pct float64, ok bool) {
	if hit(u, now) {
		return 100, true
	}
	for _, w := range RealLimit.Windows(u, now) {
		pct = max(pct, w.Pct)
	}
	return pct, u.FiveHour != nil || u.SevenDay != nil
}

// Exhausted reports whether usage has numbers at or over the switch point at now.
func Exhausted(u state.Usage, set state.Settings, now time.Time) bool {
	return SwitchPoint(set).over(u, now)
}

// StoppedModel is the model whose own weekly limit just stopped Claude Code on the account, "" when none did. The
// account's other models still work, and the user may go on with one of them, so a stop counts only for a while.
func StoppedModel(u state.Usage, now time.Time) string {
	if now.Before(u.HitUntil) {
		return u.HitModel
	}
	return ""
}

// Stopped reports whether work on the account has stopped at now: it is used up, or Claude Code ran into one model's limit.
func Stopped(u state.Usage, now time.Time) bool { return Limited(u, now) || StoppedModel(u, now) != "" }

// StillStopped is StoppedModel for a switch that has been waiting since then. A stop that counted at that time, or came
// later, does while that limit is used up, for a day: the chat it stopped waits for the switch.
func StillStopped(u state.Usage, since, now time.Time) string {
	if now.Before(u.HitUntil) || u.HitUntil.After(since) && now.Sub(u.HitUntil) < 24*time.Hour && ModelOut(u, u.HitModel, now) {
		return u.HitModel
	}
	return ""
}

// ModelOut reports whether the readings say that model's own weekly limit is used up at now.
func ModelOut(u state.Usage, model string, now time.Time) bool {
	return slices.ContainsFunc(u.Models, func(m state.Model) bool { return m.Name == model && full(m, now) })
}

// BackSoon is when usage is below p again, if that is at most within away. Claude waits at a limit and goes on by itself
// after the reset; a change of login would end that wait. It is zero when nothing is at p, or when it takes longer or
// nobody knows how long.
func BackSoon(u state.Usage, p Point, within time.Duration, now time.Time) (at time.Time) {
	for _, w := range p.Windows(u, now) {
		switch {
		case w.Pct < w.Full:
		case within == 0, w.ResetsAt.IsZero(), w.ResetsAt.Sub(now) > within:
			return time.Time{}
		case w.ResetsAt.After(at):
			at = w.ResetsAt
		}
	}
	return at
}

// Nearing are the limits that are close to the switch point, by the warn setting, the closest first. There are none once
// one is over it.
func Nearing(u state.Usage, set state.Settings, now time.Time) (near []Window) {
	p := SwitchPoint(set)
	if p.over(u, now) {
		return nil
	}
	warn := p.Under(set.WarnPct).Windows(u, now) // with 0 nothing is close: that is p, and none is over it
	for i, w := range p.Windows(u, now) {
		if w.Pct >= warn[i].Full {
			near = append(near, w)
		}
	}
	slices.SortStableFunc(near, func(a, b Window) int { return cmp.Compare(a.Full-a.Pct, b.Full-b.Pct) })
	return near
}

// Limited reports whether usage is at 100% at now: Claude refuses requests until a reset.
func Limited(u state.Usage, now time.Time) bool { return RealLimit.over(u, now) }

// HasRoom reports whether nothing says that Claude refuses requests at now: no limit of the account is used up and,
// with a model given, neither is that model's.
func HasRoom(u state.Usage, model string, now time.Time) bool {
	if Limited(u, now) {
		return false
	}
	return model == "" || StoppedModel(u, now) != model && !ModelOut(u, model, now)
}

// staleMargin is how far below limit a failed reading's last numbers must be for the fallback in
// Best to trust it: usage may have grown since, but rarely by this much.
const staleMargin = 30

// staleMaxAge is how old a failed reading's last good numbers may be for that fallback.
const staleMaxAge = 2 * time.Hour

// target reports an account's max(5h, 7d) at now and whether it may be switched to: enabled, healthy, its saved
// login working, and below limit. A failed usage request (ReadFailed) leaves old numbers, which may understate
// the account's use. strict: it only qualifies once its windows have reset. Not strict: also when those numbers sit
// staleMargin below limit.
func target(a state.Account, u state.Usage, exclude state.AccountKey, limit Point, now time.Time, strict bool) (float64, bool) {
	p, ok := maxPct(u, now)
	switch {
	case a.Key == exclude, a.Disabled, a.Unhealthy, a.RefreshFailures > 0, !ok, limit.over(u, now):
		return p, false
	case u.Err != "" && !u.ReadFailed: // the saved login fails: switching to it would too, however much room it has
		return p, false
	case u.Err != "" && p > 0 && (strict || limit.Under(staleMargin).over(u, now) || now.Sub(u.FetchedAt) > staleMaxAge):
		return p, false
	}
	return p, true
}

// modelFullPct is where a model's own weekly limit counts as used up. It doesn't follow the switch point, which is
// about the whole account.
const modelFullPct = 95

func full(m state.Model, now time.Time) bool {
	return m.Pct >= modelFullPct && (m.ResetsAt.IsZero() || !m.ResetsAt.Before(now))
}

// modelFull reports whether one model's weekly limit is used up, or nearly, at now. Other models still work.
func modelFull(u state.Usage, now time.Time) bool {
	return slices.ContainsFunc(u.Models, func(m state.Model) bool { return full(m, now) })
}

// prefer runs pick over the accounts from the surest choice down: first those with room for every model, since only
// using a model fills its limit, and within that good readings before old ones.
func prefer(accts []state.Account, usage map[state.AccountKey]state.Usage, now time.Time, pick func(accts []state.Account, strict bool) (state.AccountKey, bool)) (state.AccountKey, bool) {
	roomy := slices.DeleteFunc(slices.Clone(accts), func(a state.Account) bool { return modelFull(usage[a.Key], now) })
	for _, from := range [][]state.Account{roomy, accts} {
		for _, strict := range []bool{true, false} {
			if k, ok := pick(from, strict); ok {
				return k, true
			}
		}
	}
	return state.AccountKey{}, false
}

// Best picks the account target allows whose max(5h, 7d) at now is lowest; ties go to the earlier 5h reset. InOrder
// picks by slot instead. Usage reads fail often (429s), so with no good reading to go by, an account whose last
// numbers leave plenty of room is picked too. One with a model's weekly limit full is the last choice.
func Best(accts []state.Account, usage map[state.AccountKey]state.Usage, exclude state.AccountKey, limit Point, now time.Time) (state.AccountKey, bool) {
	return prefer(accts, usage, now, func(from []state.Account, strict bool) (state.AccountKey, bool) {
		return best(from, usage, exclude, limit, now, strict)
	})
}

func best(accts []state.Account, usage map[state.AccountKey]state.Usage, exclude state.AccountKey, limit Point, now time.Time, strict bool) (state.AccountKey, bool) {
	var best *state.Account
	var bestPct float64
	var bestReset time.Time
	for i, a := range accts {
		u := usage[a.Key]
		p, ok := target(a, u, exclude, limit, now, strict)
		if !ok {
			continue
		}
		var reset time.Time
		if u.FiveHour != nil {
			reset = u.FiveHour.ResetsAt
		}
		if best == nil || p < bestPct || (p == bestPct && earlier(reset, bestReset)) {
			best, bestPct, bestReset = &accts[i], p, reset
		}
	}
	if best == nil {
		return state.AccountKey{}, false
	}
	return best.Key, true
}

// InOrder picks the first account by slot, the order shown in baton list, that is enabled, healthy, not exclude
// and below limit, falling back like Best. It is the "order" strategy: use up accounts one after another, in the
// order you set.
func InOrder(accts []state.Account, usage map[state.AccountKey]state.Usage, exclude state.AccountKey, limit Point, now time.Time) (state.AccountKey, bool) {
	return prefer(accts, usage, now, func(from []state.Account, strict bool) (state.AccountKey, bool) {
		return inOrder(from, usage, exclude, limit, now, strict)
	})
}

func inOrder(accts []state.Account, usage map[state.AccountKey]state.Usage, exclude state.AccountKey, limit Point, now time.Time, strict bool) (state.AccountKey, bool) {
	var best *state.Account
	for i, a := range accts {
		if _, ok := target(a, usage[a.Key], exclude, limit, now, strict); !ok {
			continue
		}
		if best == nil || a.Slot < best.Slot {
			best = &accts[i]
		}
	}
	if best == nil {
		return state.AccountKey{}, false
	}
	return best.Key, true
}

// Next picks the auto-switch target with the strategy in set: "order" uses InOrder, anything else Best.
func Next(accts []state.Account, usage map[state.AccountKey]state.Usage, exclude state.AccountKey, limit Point, now time.Time, set state.Settings) (state.AccountKey, bool) {
	if set.Strategy == state.StrategyOrder {
		return InOrder(accts, usage, exclude, limit, now)
	}
	return Best(accts, usage, exclude, limit, now)
}

// nearlyFull is where an account isn't worth a switch any more, unless the switch point is higher.
const nearlyFull = 95

// WithRoom are the most an account may have used to be worth going to at all, to be tried in this order: the switch
// point, and if that is low and no account is under it, nearlyFull.
func WithRoom(set state.Settings) []Point {
	p := SwitchPoint(set)
	return []Point{p, {max(p.FiveHour, nearlyFull), max(p.SevenDay, nearlyFull)}}
}

// targetLimits are WithRoom at a real limit, where any account with room beats staying. Below one the hysteresis margin
// keeps baton from flapping between two nearly full accounts.
func targetLimits(cur state.Usage, set state.Settings, now time.Time) []Point {
	if Limited(cur, now) {
		return WithRoom(set)
	}
	return []Point{SwitchPoint(set).Under(set.HysteresisPct)}
}

// stoppedPause is the longest baton rests after a switch once work has stopped. The hook that wakes a stopped session
// waits 4 minutes for the next one.
const stoppedPause = 5 * time.Minute

// Wakes reports whether every Claude Code session known to have stopped at a limit goes on by itself after a switch at now
// to an account used like to: its hook waits, Claude Code asks nothing first, and that account has room for it.
func Wakes(st state.State, to state.Usage, now time.Time) bool {
	for _, s := range st.StoppedSessions {
		if s.Hook == 0 || s.Asks || !HasRoom(to, s.Model, now) {
			return false
		}
	}
	return true
}

// stayMax is the longest a limit takes to reset. A Stay that ends later was saved while the Mac's clock was wrong.
const stayMax = 8 * 24 * time.Hour

// stays reports whether the user went back to the active account to use it up.
func stays(st state.State, now time.Time) bool {
	return st.Stay != nil && st.Stay.On == *st.ActiveCode && now.Before(st.Stay.Until) && st.Stay.Until.Sub(now) <= stayMax
}

// Decide picks a switch target for Claude Code with the strategy in set. An account that is out leaves for any with
// room, unless it has room again soon (BackSoon) and staying is what makes the sessions that have stopped go on: those not
// Wakes, or all with auto-continue off in set, as the caller has it too when no hook would wake one. An account that is only
// out of a single model (StoppedModel) leaves just for one with room for that model. One the user went back to (Stay) is
// left only once work on it has stopped.
func Decide(now time.Time, st state.State, set state.Settings, accts []state.Account, usage map[state.AccountKey]state.Usage) Decision {
	if !st.AutoSwitch || st.ActiveCode == nil {
		return Decision{}
	}
	cur := usage[*st.ActiveCode]
	out, model := Exhausted(cur, set, now), StoppedModel(cur, now)
	if !out && model == "" {
		return Decision{}
	}
	if stays(st, now) && !Stopped(cur, now) {
		return Decision{}
	}
	pause := set.Cooldown
	if Stopped(cur, now) {
		pause = min(pause, stoppedPause)
	}
	if !st.LastSwitch.IsZero() && now.Sub(st.LastSwitch).Abs() < pause { // Abs: a switch dated far ahead (the clock was wrong) is no reason to wait
		return Decision{}
	}
	if !out {
		accts = slices.DeleteFunc(slices.Clone(accts), func(a state.Account) bool { return !HasRoom(usage[a.Key], model, now) })
	}
	var target state.AccountKey
	ok, room := false, SwitchPoint(set) // what the active account has to be under again to be worth staying on
	for _, limit := range targetLimits(cur, set, now) {
		if target, ok = Next(accts, usage, *st.ActiveCode, limit, now, set); ok {
			room = Point{max(room.FiveHour, limit.FiveHour), max(room.SevenDay, limit.SevenDay)} // no less than the other one is
			break
		}
	}
	if !ok {
		return Decision{NotifyAllExhausted: out && !st.NotifiedAllExhausted}
	}
	if !out {
		return Decision{Switch: true, Target: target, Reason: "active account stopped at its " + model + " limit"}
	}
	// Claude goes on by itself only where the user left that on. With auto-continue baton wakes the session after a switch.
	if at := BackSoon(cur, room, set.StayWithin, now); !at.IsZero() && !(set.AutoContinue && Wakes(st, usage[target], now)) {
		return Decision{StayUntil: at}
	}
	curPct, _ := maxPct(cur, now)
	return Decision{Switch: true, Target: target, Reason: fmt.Sprintf("active account at %.0f%%", curPct)}
}

// DecideDesktop is Decide for a Claude Desktop that is on another account than Claude Code. Desktop follows Claude Code,
// so nothing else would move it when its own account runs out. It goes to Claude Code's account when that has room,
// else where the strategy says. An account Desktop has no saved login for comes last, since the user has to sign in
// there first. A switch that is pending already gives way to a better one when it waits for such a sign-in, or when its
// own account is out as well.
func DecideDesktop(now time.Time, st state.State, set state.Settings, accts []state.Account, usage map[state.AccountKey]state.Usage) (state.AccountKey, bool) {
	if !st.AutoSwitch || st.DesktopDisabled || set.Desktop == state.DesktopOff || st.ActiveDesktop == nil || st.ActiveCode == nil || st.PendingDesktop != nil && st.PendingManual ||
		st.ActiveDesktop.AccountUUID == st.ActiveCode.AccountUUID { // Desktop's login is per account, not per organization
		return state.AccountKey{}, false
	}
	on, pending, since := *st.ActiveDesktop, st.PendingDesktop, now
	if pending != nil {
		since = st.PendingSince
	}
	cur := usage[on]
	out, model := Exhausted(cur, set, now), StillStopped(cur, since, now)
	if !out && model == "" || out && !BackSoon(cur, SwitchPoint(set), set.StayWithin, now).IsZero() {
		return state.AccountKey{}, false
	}
	if out {
		model = "" // any account with room beats this one
	}
	if pending != nil && HasRoom(usage[*pending], model, now) &&
		slices.ContainsFunc(accts, func(a state.Account) bool { return a.Key == *pending && a.HasDesktop }) {
		return state.AccountKey{}, false
	}
	pick := func(saved bool) (state.AccountKey, bool) {
		from := slices.DeleteFunc(slices.Clone(accts), func(a state.Account) bool {
			return a.HasDesktop != saved || a.Key.AccountUUID == on.AccountUUID || !HasRoom(usage[a.Key], model, now)
		})
		i := slices.IndexFunc(from, func(a state.Account) bool { return a.Key == *st.ActiveCode })
		for _, limit := range targetLimits(cur, set, now) {
			if i >= 0 && !modelFull(usage[from[i].Key], now) {
				if _, ok := target(from[i], usage[from[i].Key], on, limit, now, true); ok {
					return from[i].Key, true
				}
			}
			if to, ok := Next(from, usage, on, limit, now, set); ok {
				return to, true
			}
		}
		return state.AccountKey{}, false
	}
	if to, ok := pick(true); ok || pending != nil {
		return to, ok
	}
	return pick(false)
}

// LeavesEarly reports whether Desktop may leave an account that isn't full yet: it is at the switch point, and the one
// Desktop would move to clearly has more room.
func LeavesEarly(cur, to state.Usage, set state.Settings, now time.Time) bool {
	_, ok := maxPct(to, now)
	read := to.Err == "" || to.ReadFailed && now.Sub(to.FetchedAt) <= staleMaxAge // one reading that fails changes nothing
	return Exhausted(cur, set, now) && ok && read && !SwitchPoint(set).Under(set.HysteresisPct).over(to, now)
}

// earlier reports whether a resets before b; a zero time sorts last.
func earlier(a, b time.Time) bool {
	if a.IsZero() {
		return false
	}
	return b.IsZero() || a.Before(b)
}

type RestartInputs struct {
	SessionBusy    bool
	InputIdle      time.Duration
	DesktopFront   bool      // Desktop is the app in front: only then can a restart cut off what you are doing
	CurrentLimited bool      // Desktop's account is actually rate-limited, no baton account is on Desktop, or the user asked
	NearLimit      bool      // else: it is about to be, and Desktop may leave it already (LeavesEarly)
	Quiet          bool      // a restart now would disturb nothing and nobody
	BackAt         time.Time // that account has room again then, which is soon (BackSoon); zero when it isn't
	Now            time.Time
	PendingSince   time.Time // the notice period runs from here
	Notice         time.Duration
	Waiting        bool      // a chat waits for the user's answer, which a restart loses
	AskedAt        time.Time // since when, by the newest such question; zero when that isn't known
	PostponedUntil time.Time
}

// CanRestartDesktop applies the restart rule to a running Desktop. "Switch now" skips it altogether. The retry
// backoff after a failed attempt is checked by the caller, since it applies whether or not Desktop runs.
func CanRestartDesktop(in RestartInputs, set state.Settings) (bool, string) {
	noticeEnds := in.PendingSince.Add(in.Notice)
	switch {
	case in.Now.Before(in.PostponedUntil):
		return false, "postponed until " + in.PostponedUntil.Local().Format("15:04")
	case in.SessionBusy:
		return false, "session busy"
	case in.DesktopFront && in.InputIdle < set.InputIdle:
		return false, "you're active"
	case !in.CurrentLimited && !in.NearLimit:
		return false, "account still has room"
	case !in.CurrentLimited && !in.Quiet:
		return false, "waiting for a quiet moment"
	case !in.BackAt.IsZero():
		return false, "room again at " + in.BackAt.Local().Format("15:04")
	case in.Now.Before(noticeEnds):
		return false, "switching at " + noticeEnds.Local().Format("15:04")
	}
	return true, ""
}
