package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// try is one tick's attempt at the Desktop switch.
func (e *switchEnv) try(t *testing.T) (switched bool, reason string) {
	t.Helper()
	switched, reason, err := e.a.TryDesktop(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	return switched, reason
}

func (e *switchEnv) wantTry(t *testing.T, want string) {
	t.Helper()
	if switched, reason := e.try(t); switched || !strings.HasPrefix(reason, want) || (want == "") != (reason == "") {
		t.Fatalf("switched %v, reason %q, want %q; notes %q", switched, reason, want, e.notes)
	}
}

// With desktop off baton switches Claude Code alone.
func TestDesktopIsLeftAlone(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "desktop", "off")
	before := desktopFiles(t)
	for _, running := range []bool{true, false} {
		e.dt.running = running
		e.pendingB(t)
		e.notes = nil
		e.wantTry(t, "")
		if st := e.state(t); st.PendingDesktop != nil || *st.ActiveCode != keyB || e.dt.quits != 0 || desktopFiles(t) != before || len(e.notes) != 0 {
			t.Fatalf("running %v: quits %d, notes %q, state %+v", running, e.dt.quits, e.notes, st)
		}
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
	}
	// also when a switch was waiting already: the menu, which is built anew after the click, shows none any more
	e.dt.running = true
	e.set(t, "notice", "5m")
	for _, asked := range []bool{false, true} { // asked: by name, and Desktop is still to quit. This is the later word
		e.set(t, "desktop", "auto")
		e.pendingB(t)
		e.wantTry(t, "switching at ")
		e.a.updateState(func(s *state.State) { s.PendingAsked = asked })
		if e.set(t, "desktop", "off"); e.state(t).PendingDesktop != nil {
			t.Fatalf("asked %v: state %+v", asked, e.state(t))
		}
	}
	e.pendingB(t)
	e.a.updateState(func(s *state.State) { s.PendingAsked = true }) // asked for after that, it isn't up to the other settings
	e.set(t, "notice", "4m")
	if e.wantTry(t, "switching at "); !e.state(t).PendingAsked {
		t.Fatalf("state %+v", e.state(t))
	}
	e.a.updateState(func(s *state.State) { s.ClearPending() })
	if err := os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"desktop": "auto", "desktopNotice": "5m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	e.pendingB(t)
	e.wantTry(t, "switching at ")
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"desktop": "off"}`), 0o600) // by hand: the next tick sees to it
	if e.wantTry(t, ""); e.state(t).PendingDesktop != nil {
		t.Fatalf("state %+v", e.state(t))
	}
	// asked for by name it goes, this once
	e.pendingB(t)
	if switched, reason, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatalf("--now: %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}

// Auto-switch off means that nothing is switched by itself, also what was waiting already. The user's own switch goes on.
func TestAutoSwitchOffDropsItsDesktopSwitch(t *testing.T) {
	for _, running := range []bool{true, false} {
		e := newSwitchEnv(t)
		e.set(t, "notice", "2m")
		e.autoPendingB(t)
		e.wantTry(t, "switching at ")
		if e.set(t, "autoswitch", "off"); e.state(t).PendingDesktop != nil {
			t.Fatalf("state %+v", e.state(t))
		}
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		e.autoPendingB(t)
		e.a.updateState(func(s *state.State) { s.AutoSwitch, s.NoticeSince = false, time.Now().Add(-time.Hour) }) // a switch that was under way queued it just after
		e.dt.running = running
		before := desktopFiles(t)
		if e.wantTry(t, ""); e.state(t).PendingDesktop != nil || e.dt.quits != 0 || desktopFiles(t) != before {
			t.Fatalf("running %v: quits %d, state %+v", running, e.dt.quits, e.state(t))
		}
		for _, asked := range []bool{false, true} {
			if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
				t.Fatal(err)
			}
			e.pendingB(t)
			e.a.updateState(func(s *state.State) { s.PendingAsked = asked })
			e.set(t, "autoswitch", "off")
			if e.dt.running = true; e.state(t).PendingDesktop == nil {
				t.Fatal("the user's own switch is gone")
			}
			e.wantTry(t, "switching at ")
		}
	}
	e := newSwitchEnv(t)
	e.halfRestored(t)()
	e.endBackoff()
	e.a.updateState(func(s *state.State) { s.PendingManual = false })
	e.set(t, "autoswitch", "off")
	if switched, reason := e.try(t); !switched {
		t.Fatalf("still on half a login: %q", reason)
	}
}

// Switch Now, a dialog in Desktop keeps it open, and then Wait: the last word counts. Set to ask, baton asks again.
func TestPostponeTakesTheYesBack(t *testing.T) {
	for mode, want := range map[string]string{"auto": "switching at ", "ask": waitingForOK, "off": "switching at "} { // off: this one was asked for by name
		e := newSwitchEnv(t)
		e.set(t, "desktop", mode)
		e.set(t, "notice", "2m")
		e.pendingB(t)
		e.dt.quitErr = desktop.ErrQuitRefused
		if _, reason, err := e.a.TryDesktop(context.Background(), true); err != nil || !strings.HasPrefix(reason, "retrying at ") {
			t.Fatalf("%s: %q %v", mode, reason, err)
		}
		if err := e.a.PostponeDesktop(); err != nil {
			t.Fatal(err)
		}
		e.endBackoff()
		e.dt.quitErr = nil
		e.wantTry(t, "postponed until ")
		e.a.updateState(func(s *state.State) { s.PostponedUntil = time.Now().Add(-time.Second) })
		e.wantTry(t, want)
	}
}

// The last word counts up to the moment Desktop quits, also one that comes while a try is still looking at the Mac.
func TestCalledOffDuringATry(t *testing.T) {
	for _, mode := range []string{"auto", "ask"} {
		for what, callOff := range map[string]func(*switchEnv) error{
			"Wait 30 Minutes": func(e *switchEnv) error { return e.a.PostponeDesktop() },
			"Leave it alone":  func(e *switchEnv) error { return e.a.Configure("desktop", "off") },
		} {
			e := newSwitchEnv(t)
			e.set(t, "desktop", mode)
			e.pendingB(t)
			e.a.updateState(func(s *state.State) { s.PendingAsked = true }) // a yes that Desktop refused to quit for
			e.a.front = func() (bool, error) { return true, callOff(e) }
			before := desktopFiles(t)
			e.wantTry(t, changedMeanwhile)
			if st := e.state(t); e.dt.quits != 0 || st.RelaunchDesktop || desktopFiles(t) != before {
				t.Fatalf("%s, %s: quits %d, state %+v", mode, what, e.dt.quits, st)
			}
		}
	}
}

// A pause of something baton doesn't do is no news.
func TestNoPauseIsShownForADesktopLeftAlone(t *testing.T) {
	const paused = "Desktop switching paused: the Desktop config check failed. Run doctor."
	e := newSwitchEnv(t)
	os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(`{"oauth:tokenCache":"enc"}`), 0o600)
	for mode, c := range map[string]struct{ label, reason string }{"auto": {paused, errDesktopPaused.Error()}, "ask": {paused, errDesktopPaused.Error()}, "off": {}} {
		e.set(t, "desktop", mode)
		if e.wantTry(t, c.reason); !e.state(t).DesktopDisabled {
			t.Fatal("not paused")
		}
		s, err := e.a.Status()
		if err != nil || s.DesktopPaused != c.label || e.a.DesktopPaused(e.state(t)) != c.label {
			t.Errorf("desktop %s: status %q, menu %q, err %v", mode, s.DesktopPaused, e.a.DesktopPaused(e.state(t)), err)
		}
	}
	if _, _, err := e.a.TryDesktop(context.Background(), true); err == nil {
		t.Error("asked for by name: no word of the pause")
	}
}

// What baton owes Desktop it still does: it isn't left closed, nor on half a login.
func TestDesktopLeftAloneIsPutRightFirst(t *testing.T) {
	e := newSwitchEnv(t)
	e.pendingB(t)
	e.set(t, "desktop", "off")
	e.dt.running = false
	e.a.updateState(func(s *state.State) { s.RelaunchDesktop = true }) // baton had quit it for the switch
	e.wantTry(t, "")
	if st := e.state(t); e.dt.launches != 1 || st.RelaunchDesktop || st.PendingDesktop != nil {
		t.Fatalf("launches %d, state %+v", e.dt.launches, st)
	}

	for _, mode := range []string{"off", "ask"} {
		for _, opened := range []bool{false, true} { // by the user, as it is
			e = newSwitchEnv(t)
			e.halfRestored(t)()
			e.endBackoff()
			e.set(t, "desktop", mode)
			e.dt.running = opened
			if switched, reason := e.try(t); !switched {
				t.Fatalf("%s, opened %v: still on half a login: %q, notes %q", mode, opened, reason, e.notes)
			}
			e.wantDesktopOn(t, keyB, 1)
		}
	}
}

// "Switch Desktop now" is the user's answer, also when Desktop doesn't quit the first time: a dialog is open in it.
func TestSwitchNowIsRememberedWhenDesktopRefuses(t *testing.T) {
	for _, mode := range []string{"auto", "ask", "off"} {
		e := newSwitchEnv(t)
		e.set(t, "desktop", mode)
		e.nearLimit(t) // baton's own switch, which has time until the account is full
		e.dt.quitErr = desktop.ErrQuitRefused
		if switched, reason, err := e.a.TryDesktop(context.Background(), true); switched || err != nil || !strings.HasPrefix(reason, "retrying at ") {
			t.Fatalf("%s: %v %q %v", mode, switched, reason, err)
		}
		e.wantTry(t, "retrying at ")
		// the user was told when Desktop is asked again: that is the notice, so it isn't given once more by then
		if e.state(t).NoticeSince.IsZero() {
			t.Fatalf("%s: state %+v", mode, e.state(t))
		}
		e.a.updateState(func(s *state.State) { s.NoticeSince = s.NoticeSince.Add(-desktopBackoff) })
		e.endBackoff()
		e.dt.quitErr, e.notes = nil, nil
		if switched, reason := e.try(t); !switched {
			t.Fatalf("%s: %q, notes %q", mode, reason, e.notes)
		}
		e.wantDesktopOn(t, keyB, 1)
		if slices.ContainsFunc(e.notes, func(n string) bool {
			return strings.Contains(n, "when you're idle") || strings.Contains(n, "?") && !strings.HasPrefix(n, "Continue a chat")
		}) {
			t.Fatalf("%s: notes %q", mode, e.notes)
		}
		// that was about this one switch
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(err)
		}
		if st := e.state(t); st.PendingAsked || st.PendingDesktop == nil {
			t.Fatalf("%s: state %+v", mode, st)
		}
	}
}

// While Desktop switching is paused the user asks for the switch that waits since before. When the pause ends that is what
// they asked for, not baton's own: it waits for no limit, no yes and no postponement.
func TestSwitchNowOutlastsAPause(t *testing.T) {
	for _, mode := range []string{"auto", "ask", "off"} {
		e := newSwitchEnv(t)
		e.set(t, "desktop", mode)
		e.nearLimit(t)
		e.a.updateState(func(s *state.State) { // told, or asked, in the morning
			s.NoticeSince, s.NoticeAsks, s.PostponedUntil = time.Now().Add(-3*time.Hour), mode == "ask", time.Now().Add(time.Hour)
		})
		os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(`{"oauth:tokenCache":"enc"}`), 0o600)
		if e.try(t); !e.state(t).DesktopDisabled {
			t.Fatal("not paused")
		}
		if err := e.a.SwitchNow(context.Background(), keyB); err != nil {
			t.Fatal(err)
		}
		if switched, _, err := e.a.TryDesktop(context.Background(), true); switched || err == nil {
			t.Fatalf("%s: switched %v, err %v", mode, switched, err)
		}
		e.desktopLogin(t, acctA) // readable again. That can be hours later, so they are told once more
		e.notes = nil
		if switched, _ := e.try(t); switched || len(e.notes) != 1 || !strings.HasPrefix(e.notes[0], "Claude Desktop will switch to home in about 2 minutes") {
			t.Fatalf("%s: switched %v, notes %q", mode, switched, e.notes)
		}
		e.a.updateState(func(s *state.State) { s.NoticeSince = s.NoticeSince.Add(-2 * time.Minute) })
		if switched, reason := e.try(t); !switched {
			t.Fatalf("%s: %q, notes %q", mode, reason, e.notes)
		}
		e.wantDesktopOn(t, keyB, 1)
	}
}

// Typed in Desktop's Code tab, or while another switch runs, it is left to the daemon, which has to know it was asked for.
func TestSwitchNowIsLeftToTheDaemon(t *testing.T) {
	defer func(d time.Duration) { desktopLockWait = d }(desktopLockWait)
	desktopLockWait = 100 * time.Millisecond
	for _, inside := range []bool{true, false} {
		e := newSwitchEnv(t)
		e.set(t, "desktop", "off")
		e.pendingB(t)
		unlock := func() {}
		if e.dt.inside = inside; !inside {
			var err error
			if unlock, _, err = e.a.Store.TryLock("desktop.lock"); err != nil {
				t.Fatal(err)
			}
		}
		if switched, _, err := e.a.TryDesktop(context.Background(), true); switched || err != nil {
			t.Fatalf("inside %v: %v %v", inside, switched, err)
		}
		e.dt.inside = false
		unlock()
		if switched, reason := e.try(t); !switched {
			t.Fatalf("inside %v: %q", inside, reason)
		}
		e.wantDesktopOn(t, keyB, 1)
	}
}

// The user asked for it now and was told when Desktop is asked again. However long the notices are, that holds.
func TestSwitchNowIsNotHeldBackByALongNotice(t *testing.T) {
	for mode, status := range map[string]string{"auto": "idle", "off": "idle", "ask": "waiting"} {
		e := newSwitchEnv(t)
		e.set(t, "desktop", mode)
		e.set(t, "notice", "1h")
		e.set(t, "chatnotice", "2h")
		e.pendingB(t)
		e.chat(t, "1", status, time.Hour)
		if mode != "off" { // which drops it
			e.try(t) // the user has the notice, or the question
		}
		e.dt.quitErr = desktop.ErrQuitRefused
		if _, reason, err := e.a.TryDesktop(context.Background(), true); err != nil || !strings.HasPrefix(reason, "retrying at ") {
			t.Fatalf("%s: %q %v", mode, reason, err)
		}
		e.a.updateState(func(s *state.State) { s.NoticeSince = s.NoticeSince.Add(-desktopBackoff) })
		e.endBackoff()
		e.dt.quitErr, e.notes = nil, nil
		e.chat(t, "2", "waiting", 5*time.Minute) // it has asked something since, and that would be lost
		e.wantTry(t, "switching at "+time.Now().Add(desktopBackoff).Format("15:04"))
		if len(e.notes) != 1 || !strings.HasPrefix(e.notes[0], "A chat in Claude Desktop is waiting for your answer.") {
			t.Fatalf("%s: notes %q", mode, e.notes)
		}
		e.chat(t, "2", "idle", time.Minute)
		e.a.updateState(func(s *state.State) { s.NoticeSince = s.NoticeSince.Add(-desktopBackoff) })
		if switched, reason := e.try(t); !switched {
			t.Fatalf("%s: %q", mode, reason)
		}
	}
}

// That yes was for one account. Another one Claude Code moves to meanwhile needs its own.
func TestSwitchNowIsForOneAccount(t *testing.T) {
	e := newSwitchEnv(t)
	accts, _ := e.a.Store.Accounts()
	c := state.Account{Slot: 3, Key: state.AccountKey{AccountUUID: "acct-c", OrgUUID: "org-c"}, HasCode: true, HasDesktop: true}
	st := state.State{ActiveDesktop: &keyA, PendingDesktop: &keyB, PendingManual: true, PendingAsked: true, NoticeSince: time.Now()}
	desktopFollows(&st, accts, accts[1], true)
	if !st.PendingManual || !st.PendingAsked || st.NoticeSince.IsZero() {
		t.Fatalf("the same account: %+v", st)
	}
	desktopFollows(&st, append(accts, c), c, true)
	if *st.PendingDesktop != c.Key || st.PendingManual || st.PendingAsked || !st.NoticeSince.IsZero() {
		t.Fatalf("another one: %+v", st)
	}
}

const asksToSwitch = "Claude Desktop's account is full. Switch Desktop to home?"

// With desktop set to ask, baton never restarts it by itself.
func TestDesktopAsksFirst(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "desktop", "ask")
	e.set(t, "notice", "2m")
	e.autoPendingB(t)
	e.notes = nil
	e.a.idle = func() (time.Duration, error) { return 0, nil } // a question disturbs nobody: the user can be in Desktop
	e.chat(t, "1", "busy", 0)
	if e.wantTry(t, "session busy"); len(e.notes) != 0 {
		t.Fatalf("asked while a chat works: %q", e.notes)
	}
	e.chat(t, "1", "idle", time.Minute)
	for range 3 {
		e.wantTry(t, "waiting for your OK")
		e.a.updateState(func(s *state.State) { s.NoticeSince = s.NoticeSince.Add(-time.Hour) })
		e.chat(t, "1", "waiting", 0) // a chat that asks something later is no reason to ask again
	}
	if !slices.Equal(e.notes, []string{asksToSwitch + " It's Switch Desktop now in the baton menu."}) || e.dt.quits != 0 {
		t.Fatalf("quits %d, notes %q", e.dt.quits, e.notes)
	}
	if switched, reason, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
		t.Fatalf("Switch Desktop now: %v %q %v", switched, reason, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}

// Told "Switch Desktop to home?" the user hasn't been told that it restarts in 2 minutes, nor the other way round. So
// when the setting changes in between they hear of it anew.
func TestNoticeFollowsTheDesktopSetting(t *testing.T) {
	const question, notice = asksToSwitch + " It's Switch Desktop now in the baton menu.", "Claude Desktop will switch to home in about 2 minutes, when you're idle. Postpone it from the baton menu."
	e := newSwitchEnv(t)
	e.set(t, "desktop", "ask")
	e.set(t, "notice", "2m")
	e.autoPendingB(t)
	e.notes = nil
	hourLater := func() {
		e.a.updateState(func(s *state.State) { s.NoticeSince = s.NoticeSince.Add(-time.Hour) })
	}
	e.wantTry(t, "waiting for your OK")
	hourLater()
	e.set(t, "desktop", "auto")
	e.wantTry(t, "switching at ")
	hourLater()
	os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"desktop": "ask"}`), 0o600) // by hand
	e.wantTry(t, "waiting for your OK")
	if e.wantTry(t, "waiting for your OK"); !slices.Equal(e.notes, []string{question, notice, question}) || e.dt.quits != 0 {
		t.Fatalf("quits %d, notes %q", e.dt.quits, e.notes)
	}
}

// With a mistake in settings.json baton doesn't know whether it is to leave Desktop alone. So it does, closed or not.
func TestAMistakeLeavesDesktopAlone(t *testing.T) {
	for _, running := range []bool{true, false} {
		e := newSwitchEnv(t)
		e.pendingB(t)
		e.dt.running = running
		before := desktopFiles(t)
		os.WriteFile(filepath.Join(paths.Home(), "settings.json"), []byte(`{"desktop": "off", "cooldown": 5}`), 0o600)
		if switched, _, err := e.a.TryDesktop(context.Background(), false); switched || err == nil || !strings.Contains(err.Error(), "cooldown: 5") ||
			desktopFiles(t) != before || e.dt.quits != 0 || *e.state(t).PendingDesktop != keyB {
			t.Fatalf("running %v: switched %v, err %v, quits %d, state %+v", running, switched, err, e.dt.quits, e.state(t))
		}
	}
}

func TestDesktopAsksOnlyWhenItMatters(t *testing.T) {
	e := newSwitchEnv(t)
	e.nearLimit(t) // nobody is there to ask at a quiet moment, and there is room left
	e.set(t, "desktop", "ask")
	if e.wantTry(t, "account still has room"); len(e.notes) != 0 {
		t.Fatalf("notes %q", e.notes)
	}
	// closed there is nothing to restart
	e.dt.running = false
	if switched, reason := e.try(t); !switched {
		t.Fatalf("closed: %q", reason)
	}
	e.wantDesktopOn(t, keyB, 0)

	// only one model's limit
	e = newSwitchEnv(t)
	e.set(t, "desktop", "ask")
	e.autoPendingB(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 10}, HitUntil: hour(), HitModel: "Fable"}})
	e.notes = nil
	if e.wantTry(t, "waiting for your OK"); len(e.notes) != 1 || !strings.HasPrefix(e.notes[0], "Claude Desktop's account is at its Fable limit. Switch Desktop to home?") {
		t.Fatalf("notes %q", e.notes)
	}

	// the user's own switch: Desktop's account isn't what it is about
	e = newSwitchEnv(t)
	e.set(t, "desktop", "ask")
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 10}}})
	e.pendingB(t)
	e.dt.commands, e.notes = 2, nil
	e.chat(t, "1", "waiting", time.Minute)
	var asked []string
	e.a.NotifyDesktop = func(text, later string) bool { wantTurkish(t, text, later); asked = append(asked, text); return true }
	e.wantTry(t, "waiting for your OK")
	if want := "Switch Claude Desktop to home too? A chat in it is waiting for your answer: answer it first. 2 commands running in it will stop."; !slices.Equal(asked, []string{want}) || len(e.notes) != 0 {
		t.Fatalf("asked %q, notes %q", asked, e.notes)
	}
}

// "Wait 30 Minutes" is a snooze: the question, or the notice, comes back then.
func TestPostponedNoticeComesBack(t *testing.T) {
	for _, mode := range []string{"auto", "ask"} {
		e := newSwitchEnv(t)
		e.set(t, "desktop", mode)
		e.set(t, "notice", "2m")
		e.set(t, "postpone", "2h")
		e.pendingB(t)
		e.notes = nil
		var buttons []string
		e.a.NotifyDesktop = func(text, later string) bool { buttons = append(buttons, later); return true }
		e.try(t)
		if err := e.a.PostponeDesktop(); err != nil {
			t.Fatal(err)
		}
		e.wantTry(t, "postponed until "+time.Now().Add(2*time.Hour).Format("15:04"))
		e.set(t, "postpone", "15m") // the one that runs stays as it was
		e.wantTry(t, "postponed until "+time.Now().Add(2*time.Hour).Format("15:04"))
		e.a.updateState(func(s *state.State) { s.PostponedUntil = time.Now().Add(-time.Second) })
		if e.try(t); !slices.Equal(buttons, []string{"Wait 2 Hours", "Wait 15 Minutes"}) || e.dt.quits != 0 {
			t.Fatalf("%s: buttons %q, quits %d", mode, buttons, e.dt.quits)
		}
	}
}

func TestDesktopNoticeSettings(t *testing.T) {
	for _, c := range []struct {
		notice, chatnotice string
		chat               string
		minutes            int
		text               string
	}{
		{"5m", "10m", "idle", 5, "Claude Desktop will switch to home in about 5 minutes, when you're idle."},
		{"5m", "30m", "waiting", 30, "A chat in Claude Desktop is waiting for your answer. Answer it by "},
		{"20m", "10m", "waiting", 20, "A chat in Claude Desktop is waiting for your answer. Answer it by "}, // never less than without the chat
		{"off", "10m", "waiting", 10, "A chat in Claude Desktop is waiting for your answer. Answer it by "}, // it would lose its question
		{"1h", "10m", "idle", 60, "Claude Desktop will switch to home in about 1 hour, when you're idle."},
	} {
		e := newSwitchEnv(t)
		e.set(t, "notice", c.notice)
		e.set(t, "chatnotice", c.chatnotice)
		e.pendingB(t)
		e.chat(t, "1", c.chat, time.Hour)
		e.notes = nil
		_, reason := e.try(t)
		until := e.state(t).NoticeSince.Add(time.Duration(c.minutes) * time.Minute).Local().Format("15:04")
		if reason != "switching at "+until || len(e.notes) != 1 || !strings.HasPrefix(e.notes[0], c.text) {
			t.Errorf("%+v: %q, notes %q", c, reason, e.notes)
		}
	}
	e := newSwitchEnv(t)
	e.set(t, "notice", "off")
	e.pendingB(t)
	if switched, reason := e.try(t); !switched {
		t.Errorf("without a notice: %q", reason)
	}
}

// Desktop too stays on an account that has room again soon.
func TestStaySettingHoldsForDesktop(t *testing.T) {
	for stay, want := range map[string]string{"off": "switching at ", "30m": "switching at ", "1h": "room again at "} {
		e := newSwitchEnv(t)
		e.set(t, "notice", "2m")
		e.set(t, "stay", stay)
		e.autoPendingB(t)
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 100, ResetsAt: time.Now().Add(40 * time.Minute)}}, keyB: {FiveHour: &state.Window{Pct: 20}}})
		if _, reason := e.try(t); !strings.HasPrefix(reason, want) {
			t.Errorf("stay %s: %q, want %q", stay, reason, want)
		}
	}
}

// How long it has to be quiet before Desktop leaves an account that still has some room, and whether it does at all.
func TestQuietSetting(t *testing.T) {
	for _, c := range []struct{ quiet, want string }{
		{"off", "account still has room"}, {"30m", "waiting for a quiet moment"}, {"9m", "switching at "}, // the last chat is 10 minutes ago
	} {
		e := newSwitchEnv(t)
		e.nearLimit(t)
		e.set(t, "quiet", c.quiet)
		if _, reason := e.try(t); !strings.HasPrefix(reason, c.want) {
			t.Errorf("quiet %s: %q, want %q", c.quiet, reason, c.want)
		}
	}
	e := newSwitchEnv(t)
	e.nearLimit(t)
	e.set(t, "quiet", "10m")
	e.chat(t, "1", "idle", time.Hour)
	e.a.idle = func() (time.Duration, error) { return 8 * time.Minute, nil }
	e.wantTry(t, "waiting for a quiet moment")
}

// Told in a break, the user comes back before the restart. So that this isn't repeated in every break, the next one has to
// be twice as long.
func TestShortBreaksDontBringTheNoticeAgainAndAgain(t *testing.T) {
	e := newSwitchEnv(t)
	e.nearLimit(t)
	e.chat(t, "1", "idle", 24*time.Hour)
	away := func(minutes int, want string, notes int) {
		t.Helper()
		e.a.idle = func() (time.Duration, error) { return time.Duration(minutes) * time.Minute, nil }
		for range 2 {
			if e.wantTry(t, want); len(e.notes) != notes {
				t.Fatalf("%d minutes: notes %q, want %d", minutes, e.notes, notes)
			}
		}
	}
	const quiet = "waiting for a quiet moment"
	away(4, quiet, 0)
	away(5, "switching at ", 1)
	away(2, quiet, 1)
	away(9, quiet, 1)
	away(10, "switching at ", 2)
	away(2, quiet, 2)
	away(19, quiet, 2)
	away(20, "switching at ", 3)
	away(2, quiet, 3)
	e.setPct(keyA, 5) // the window is over: that was about the last one
	away(30, "account still has room", 3)
	e.setPct(keyA, 97)
	away(5, "switching at ", 4)
	away(2, quiet, 4)
	// full, it needs no quiet moment
	e.setPct(keyA, 100)
	away(2, "switching at ", 5)
	// nor does the next switch start with the count of this one
	e.setPct(keyA, 97)
	away(2, quiet, 5)
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	e.autoPendingB(t)
	e.notes = nil
	away(5, "switching at ", 1)
	for range 70 { // however often: no overflow
		away(2, quiet, 1)
		e.a.updateState(func(s *state.State) { s.NoticeSince = time.Now() })
	}
	away(60, quiet, 1)
}

// One reading of the other account fails, or its login does. The first changes nothing. The second holds the switch back, but
// is no reason to forget how often the user has been told.
func TestAFailedReadingKeepsTheCountOfNotices(t *testing.T) {
	e := newSwitchEnv(t)
	e.nearLimit(t)
	e.chat(t, "1", "idle", 24*time.Hour)
	good := e.usage(t)
	break5 := func(minutes int) {
		e.a.idle = func() (time.Duration, error) { return time.Duration(minutes) * time.Minute, nil }
	}
	break5(5)
	e.wantTry(t, "switching at ")
	since := e.state(t).NoticeSince
	for range 2 {
		us := e.usage(t)
		b := us[keyB]
		b.Err, b.ReadFailed, b.FetchedAt = "HTTP 500", true, time.Now().Add(-10*time.Minute)
		us[keyB] = b
		e.a.Store.SaveUsage(us)
		e.wantTry(t, "switching at ")
		e.a.Store.SaveUsage(good)
		e.wantTry(t, "switching at ")
	}
	if st := e.state(t); len(e.notes) != 1 || st.EarlyTold != 0 || !st.NoticeSince.Equal(since) {
		t.Fatalf("notes %q, state %+v", e.notes, st)
	}
	break5(2)
	e.wantTry(t, "waiting for a quiet moment")
	for _, idle := range []int{2, 5, 10} { // also in a break that would be long enough
		us := e.usage(t)
		b := us[keyB]
		b.Err = "offline"
		us[keyB] = b
		e.a.Store.SaveUsage(us)
		break5(idle)
		e.wantTry(t, "account still has room")
	}
	e.a.Store.SaveUsage(good)
	break5(5)
	if e.wantTry(t, "waiting for a quiet moment"); len(e.notes) != 1 {
		t.Fatalf("told again: %q", e.notes)
	}
	// and it was one of them that this interrupts
	break5(10)
	e.wantTry(t, "switching at ")
	us := e.usage(t)
	b := us[keyB]
	b.Err = "offline"
	us[keyB] = b
	e.a.Store.SaveUsage(us)
	e.wantTry(t, "account still has room")
	e.a.Store.SaveUsage(good)
	break5(19)
	if e.wantTry(t, "waiting for a quiet moment"); len(e.notes) != 2 {
		t.Fatalf("told again: %q", e.notes)
	}
}

// Desktop can take longer to quit than baton waits. When the user calls the switch off meanwhile it is opened again all the
// same: it was baton that had it quit. Later than the next try would have been, it is the user who does.
func TestLateQuitOfASwitchCalledOff(t *testing.T) {
	ctx := context.Background()
	itsOwn := func(e *switchEnv) { e.autoPendingB(t); e.a.TryDesktop(ctx, false) }
	setOff := func(name string) func(e *switchEnv) { return func(e *switchEnv) { e.set(t, name, "off") } }
	back := func(e *switchEnv) {
		if err := e.a.SwitchCode(ctx, keyA); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct{ begin, off func(e *switchEnv) }{
		"auto-switch's own, auto-switch off":      {itsOwn, setOff("autoswitch")},
		"Switch Desktop now, then leave it alone": {func(e *switchEnv) { e.pendingB(t); e.a.TryDesktop(ctx, true) }, setOff("desktop")},
		"auto-switch's own, switched back":        {itsOwn, back},
		"the user's own, switched back":           {func(e *switchEnv) { e.pendingB(t); e.a.TryDesktop(ctx, false) }, back},
	} {
		for _, late := range []bool{true, false} {
			for looks := range 3 { // before it quits
				e := newSwitchEnv(t)
				e.dt.quitErr = desktop.ErrQuitRefused
				c.begin(e)
				c.off(e)
				for range looks {
					e.wantTry(t, "")
				}
				if !late {
					e.endBackoff()
					e.wantTry(t, "")
				}
				e.dt.running, e.dt.quitErr = false, nil
				for range 2 {
					e.wantTry(t, "")
				}
				if st := e.state(t); e.dt.running != late || e.dt.quits != 1 || *st.ActiveDesktop != keyA || st.PendingDesktop != nil || st.RelaunchDesktop || st.QuitUnfinished {
					t.Errorf("%s, late %v, %d looks: running %v, %d quits, state %+v", name, late, looks, e.dt.running, e.dt.quits, st)
				}
				// that is over: the next switch waits for nothing
				e.dt.running = true
				e.set(t, "desktop", "auto")
				e.pendingB(t)
				if switched, reason := e.try(t); !switched {
					t.Errorf("%s, late %v, %d looks: the next switch: %q", name, late, looks, reason)
				}
			}
		}
	}
}

// The Mac can sleep while Desktop quits. If Desktop is closed when baton looks again, it quit for the switch. If it runs, it
// didn't, and what it does from then on is the user's doing.
func TestDesktopQuitsWhileNobodyLooks(t *testing.T) {
	for _, c := range []struct {
		calledOff, running bool
		quits, launches    int
		on                 state.AccountKey
	}{
		{true, true, 1, 0, keyA},
		{true, false, 1, 1, keyA},
		{false, true, 2, 1, keyB}, // asked again
		{false, false, 1, 1, keyB},
	} {
		e := newSwitchEnv(t)
		e.autoPendingB(t)
		e.dt.quitErr = desktop.ErrQuitRefused
		e.try(t)
		e.dt.running, e.dt.quitErr = c.running, nil
		e.a.updateState(func(s *state.State) {
			if s.DesktopBackoffUntil = time.Now().Add(-3 * time.Hour); c.calledOff {
				s.ClearPending()
			}
		})
		e.try(t)
		if st := e.state(t); !e.dt.running || e.dt.quits != c.quits || e.dt.launches != c.launches || *st.ActiveDesktop != c.on || st.RelaunchDesktop || st.QuitUnfinished {
			t.Errorf("%+v: running %v, %d quits, %d launches, state %+v", c, e.dt.running, e.dt.quits, e.dt.launches, st)
		}
	}
}

// Called off and wanted again while Desktop still quits, the switch goes on once it has.
func TestCalledOffAndOnAgainWhileDesktopQuits(t *testing.T) {
	for _, c := range [][3]string{{"autoswitch", "off", "on"}, {"desktop", "off", "auto"}} {
		e := newSwitchEnv(t)
		look := func() {
			t.Helper()
			if err := e.a.autoSwitch(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		e.setPct(keyB, 10)
		e.autoPendingB(t)
		e.dt.quitErr = desktop.ErrQuitRefused
		look()
		for _, v := range c[1:] {
			e.set(t, c[0], v)
			look()
		}
		if st := e.state(t); st.PendingDesktop == nil || !strings.HasPrefix(st.PendingReason, "retrying at ") {
			t.Fatalf("%s: %+v", c[0], st)
		}
		e.dt.running, e.dt.quitErr = false, nil // now it has
		look()
		if e.dt.quits != 1 {
			t.Errorf("%s: asked %d times", c[0], e.dt.quits)
		}
		e.wantDesktopOn(t, keyB, 1)
	}
}

// Called off while baton waits for the quit, nothing goes on, and nothing is said to.
func TestCalledOffWhileDesktopQuits(t *testing.T) {
	for name, off := range map[string]func(e *switchEnv){
		"auto-switch off": func(e *switchEnv) { e.set(t, "autoswitch", "off") },
		"switched back": func(e *switchEnv) {
			if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
				t.Error(err)
			}
		},
	} {
		e := newSwitchEnv(t)
		e.autoPendingB(t)
		e.dt.quitErr = desktop.ErrQuitRefused
		e.a.Desktop = &hookDesktop{fakeDesktop: e.dt, atQuit: func() { off(e) }}
		e.notes = nil
		if switched, reason := e.try(t); switched || reason != changedMeanwhile || !slices.Equal(e.notes, []string{"Switching Claude Desktop to home"}) {
			t.Fatalf("%s: %v %q, notes %q", name, switched, reason, e.notes)
		}
		e.wantTry(t, "")
		if st := e.state(t); st.PendingDesktop != nil || !st.QuitUnfinished || !st.RelaunchDesktop {
			t.Fatalf("%s: state = %+v", name, st)
		}
		e.dt.running = false // now it has
		if e.wantTry(t, ""); !e.dt.running {
			t.Fatalf("%s: Desktop stays closed", name)
		}
	}
}
