package app

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/sessions"
	"github.com/DogukanK/baton/internal/state"
)

func TestClaudeHookMarksActiveAccountFull(t *testing.T) {
	e := newSwitchEnv(t)
	reset := time.Now().Add(3 * time.Hour)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 80, ResetsAt: reset}}})

	for _, in := range []string{`not json`, `{"hook_event_name":"Stop"}`, `{"hook_event_name":"StopFailure","error":"server_error"}`} {
		if err := e.a.ClaudeHook(strings.NewReader(in)); err != nil {
			t.Fatal(err)
		}
		if u := e.usage(t)[keyA]; u.FiveHour.Pct != 80 {
			t.Fatalf("%s changed usage: %+v", in, u)
		}
	}
	if err := e.a.ClaudeHook(strings.NewReader(`{"hook_event_name":"StopFailure","error":"rate_limit"}`)); err != nil {
		t.Fatal(err)
	}
	u := e.usage(t)[keyA]
	if u.FiveHour.Pct != 100 || !u.FiveHour.ResetsAt.Equal(reset) || !engine.Limited(u, time.Now()) {
		t.Fatalf("usage = %+v", u)
	}
	// the mark that outlives a good reading lasts at most staleAfter, not until the 3h reset
	if d := time.Until(u.HitUntil); d > staleAfter || d < staleAfter-time.Minute {
		t.Fatalf("HitUntil in %v", d)
	}
}

func TestLimitHitRightAfterSwitchIsIgnored(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if hit, err := e.a.LimitHit(time.Now(), false, sessions.Limit{}); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	later := time.Now().Add(limitHitGrace)
	hit, err := e.a.LimitHit(later, false, sessions.Limit{})
	u := e.usage(t)[keyA]
	if !hit || err != nil || !engine.Limited(u, later) {
		t.Fatalf("hit = %v %v, usage %+v", hit, err, u)
	}
	// nothing says when it resets: baton doesn't make a time up, and the mark ends by itself
	if u.FiveHour != nil || engine.Limited(u, later.Add(staleAfter)) {
		t.Fatalf("usage = %+v", u)
	}
}

// stopChat records a chat that just stopped on a limit, the way Claude Code does, and returns what its hook gets.
func stopChat(t *testing.T, kind, name string, reset, at time.Time) (hook, path string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "s1.jsonl")
	writeAll(t, map[string]string{path: fmt.Sprintf(`{"type":"assistant","error":"rate_limit","apiError":"usage_limit_reached","isApiErrorMessage":true,"quotaLimits":{"status":"rejected","resetsAt":%d,"rateLimitType":%q},"message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your %s limit"}]},"timestamp":%q}`,
		reset.Unix(), kind, name, at.UTC().Format(time.RFC3339Nano))})
	return fmt.Sprintf(`{"hook_event_name":"StopFailure","error":"rate_limit","session_id":"s1","transcript_path":%q,"last_assistant_message":"You've hit your %s limit"}`, path, name), path
}

// Claude Code records which limit stopped it and when that resets.
func TestClaudeHookMarksTheLimitThatWasHit(t *testing.T) {
	five, week := time.Now().Add(3*time.Hour).Truncate(time.Second), time.Now().Add(60*time.Hour).Truncate(time.Second)
	before := func() state.Usage {
		return state.Usage{FiveHour: &state.Window{Pct: 80, ResetsAt: five}, SevenDay: &state.Window{Pct: 60, ResetsAt: week},
			Models: []state.Model{{Name: "Opus", Window: state.Window{Pct: 10, ResetsAt: week}}, {Name: "Fable", Window: state.Window{Pct: 40, ResetsAt: week}}}}
	}
	for _, c := range []struct {
		kind, name string
		in         time.Duration // until the reset
		want       func(u *state.Usage, reset time.Time)
		wholeOut   bool
	}{
		{"five_hour", "5-hour", 2 * time.Hour, func(u *state.Usage, r time.Time) { u.FiveHour = &state.Window{Pct: 100, ResetsAt: r} }, true},
		{"five_hour", "5-hour", 10 * time.Minute, func(u *state.Usage, r time.Time) { u.FiveHour = &state.Window{Pct: 100, ResetsAt: r} }, true},
		{"seven_day", "weekly", 50 * time.Hour, func(u *state.Usage, r time.Time) { u.SevenDay = &state.Window{Pct: 100, ResetsAt: r} }, true},
		{"seven_day_overage_included", "Fable", 50 * time.Hour, func(u *state.Usage, r time.Time) {
			u.HitModel, u.Models[1].Window = "Fable", state.Window{Pct: 100, ResetsAt: r}
		}, false},
		{"seven_day_new", "Mythos", 50 * time.Hour, func(u *state.Usage, r time.Time) {
			u.HitModel, u.Models = "Mythos", append(u.Models, state.Model{Name: "Mythos", Window: state.Window{Pct: 100, ResetsAt: r}})
		}, false},
		{"overage", "monthly spend", 500 * time.Hour, func(*state.Usage, time.Time) {}, true}, // no window of the plan's: only the mark
	} {
		e := newSwitchEnv(t)
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: before()})
		now := time.Now()
		reset := now.Add(c.in).Truncate(time.Second)
		hook, _ := stopChat(t, c.kind, c.name, reset, now)
		if err := e.a.ClaudeHook(strings.NewReader(hook)); err != nil {
			t.Fatal(err)
		}
		got, want := e.usage(t)[keyA], before()
		c.want(&want, reset)
		wantHit := reset
		if latest := now.Add(staleAfter); wantHit.After(latest) {
			wantHit = latest
		}
		if d := got.HitUntil.Sub(wantHit); d.Abs() > 5*time.Second {
			t.Errorf("%s in %v: marked until %v, want %v", c.name, c.in, got.HitUntil, wantHit)
		}
		if out := engine.Limited(got, time.Now()); out != c.wholeOut || got.Limited != c.wholeOut {
			t.Errorf("%s: the whole account is out: %v", c.name, out)
		}
		want.HitUntil, want.Limited = got.HitUntil, got.Limited
		if g, w := fmt.Sprintf("%v %v %v %q", *got.FiveHour, *got.SevenDay, got.Models, got.HitModel), fmt.Sprintf("%v %v %v %q", *want.FiveHour, *want.SevenDay, want.Models, want.HitModel); g != w {
			t.Errorf("%s:\n got %s\nwant %s", c.name, g, w)
		}
	}
}

// Claude Code writes the record just after it has started the hook.
func TestClaudeHookWaitsForTheRecord(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	reset := time.Now().Add(50 * time.Hour).Truncate(time.Second)
	hook, path := stopChat(t, "seven_day", "weekly", reset, time.Now())
	line, _ := os.ReadFile(path)
	// what is there so far: the limit this chat stopped on last week, and the message sent since came from no person
	_, old := stopChat(t, "five_hour", "5-hour", time.Now().Add(-100*time.Hour), time.Now().Add(-105*time.Hour))
	before, _ := os.ReadFile(old)
	before = append(before, "\n"+`{"type":"user","origin":{"kind":"auto-continuation"},"message":{"content":"go on"}}`+"\n"...)
	writeAll(t, map[string]string{path: string(before)})
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(150 * time.Millisecond)
		os.WriteFile(path, append(before, line...), 0o600)
	}()
	err := e.a.ClaudeHook(strings.NewReader(hook))
	<-done
	if u := e.usage(t)[keyA]; err != nil || u.FiveHour != nil || u.SevenDay == nil || u.SevenDay.Pct != 100 || !u.SevenDay.ResetsAt.Equal(reset) {
		t.Fatalf("%v, usage %+v", err, u)
	}
}

// Without a record the message still names the limit, and the last reading knows its reset.
func TestClaudeHookWithoutARecord(t *testing.T) {
	old := recordWait
	recordWait = 50 * time.Millisecond
	t.Cleanup(func() { recordWait = old })
	e := newSwitchEnv(t)
	five, week := time.Now().Add(3*time.Hour), time.Now().Add(60*time.Hour)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 80, ResetsAt: five}, SevenDay: &state.Window{Pct: 97, ResetsAt: week}}})
	hook, path := stopChat(t, "seven_day", "weekly", week, time.Now())
	os.Remove(path)
	if err := e.a.ClaudeHook(strings.NewReader(hook)); err != nil {
		t.Fatal(err)
	}
	if u := e.usage(t)[keyA]; u.FiveHour.Pct != 80 || u.SevenDay.Pct != 100 || !u.SevenDay.ResetsAt.Equal(week) || !engine.Limited(u, time.Now()) {
		t.Fatalf("usage = %+v %+v", u.FiveHour, u.SevenDay)
	}
}

// "Server is temporarily limiting requests (not your usage limit)" comes with the same error code.
func TestClaudeHookIgnoresABusyServer(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 30, ResetsAt: time.Now().Add(time.Hour)}}})
	in := `{"hook_event_name":"StopFailure","error":"rate_limit","session_id":"s1","transcript_path":"/gone.jsonl","last_assistant_message":"API Error: Server is temporarily limiting requests (not your usage limit) · try again"}`
	if err := e.a.ClaudeHook(strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	if u := e.usage(t)[keyA]; u.FiveHour.Pct != 30 || !u.HitUntil.IsZero() {
		t.Fatalf("usage = %+v", u)
	}
}

// Stopped at Fable's weekly limit, with room for everything else: baton leaves only for an account with room for Fable.
func TestSwitchAtOneModelsLimit(t *testing.T) {
	for _, c := range []struct {
		fableB int
		want   state.AccountKey
	}{{20, keyB}, {99, keyA}} {
		e := newSwitchEnv(t)
		api := &fakeAPI{usage: map[string]int{"at-" + acctA: 40, "at-B": 10}, fable: map[string]int{"at-" + acctA: 97, "at-B": c.fableB}}
		api.serve(t, e)
		e.autoSwitch(t)
		e.a.updateState(func(s *state.State) { s.LastSwitch, s.PendingDesktop = time.Time{}, nil })
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
		hook, _ := stopChat(t, "seven_day_overage_included", "Fable", time.Now().Add(50*time.Hour), time.Now())
		if err := e.a.ClaudeHook(strings.NewReader(hook)); err != nil {
			t.Fatal(err)
		}
		e.notes = nil
		for range 2 { // the second reading keeps the mark
			e.skew += usageEvery
			if err := e.a.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if st := e.state(t); *st.ActiveCode != c.want {
			t.Errorf("Fable at %d%% on B: Claude Code on %v, want %v", c.fableB, *st.ActiveCode, c.want)
		}
		if c.want == keyA && len(e.notes) != 0 {
			t.Errorf("notes %q", e.notes)
		}
	}
}

// The usage endpoint can lag, or not show the limit Claude Code hit at all: the next reading must not undo the mark.
func TestLimitHitSurvivesALowerReading(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{usage: map[string]int{"at-" + acctA: 93, "at-B": 10}}
	api.serve(t, e)
	e.autoSwitch(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 93, ResetsAt: time.Now().Add(time.Hour)}}})
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Time{} })
	if err := e.a.ClaudeHook(strings.NewReader(`{"hook_event_name":"StopFailure","error":"rate_limit"}`)); err != nil {
		t.Fatal(err)
	}
	e.skew += usageEvery
	if err := e.a.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u := e.usage(t)[keyA]; u.HitUntil.IsZero() {
		t.Fatalf("the reading erased the limit mark: %+v", u)
	}
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("no switch after Claude Code hit the limit at a 93%% reading: %+v", st)
	}
}

const stopRateLimit = `{"hook_event_name":"StopFailure","error":"rate_limit","session_id":"s1","cwd":"/tmp"}`

func shortResume(t *testing.T) {
	oldWait, oldPoll, oldSettle := resumeWait, resumePoll, resumeSettle
	resumeWait, resumePoll, resumeSettle = 300*time.Millisecond, 10*time.Millisecond, 0
	t.Setenv(doctor.AccountDialogEnv, "1") // the Claude Code that runs the hook doesn't ask
	t.Cleanup(func() { resumeWait, resumePoll, resumeSettle = oldWait, oldPoll, oldSettle })
}

func TestResumeWakesOncePerSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.Configure("autocontinue", "on") // opt-in
	resumeWait = 5 * time.Second
	go func() { // the daemon switches while the hook waits
		time.Sleep(50 * time.Millisecond)
		e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
	}()
	msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
	if err != nil || msg != "baton switched Claude Code to home. Continue the task you were doing before the usage limit." {
		t.Fatalf("msg = %q, %v", msg, err)
	}
	// the woken session hits a limit again before another switch: no second wake
	resumeWait = 100 * time.Millisecond
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil {
		t.Fatalf("woke twice for one switch: %q, %v", msg, err)
	}
	// stopped again before another switch, it wakes on the next switch rather than giving up
	resumeWait = 5 * time.Second
	go func() {
		time.Sleep(50 * time.Millisecond)
		e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	}()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" || err != nil {
		t.Fatalf("not woken by the next switch: %q, %v", msg, err)
	}
	resumeWait = 100 * time.Millisecond
	// another session stopped by the same limit wakes too
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(strings.Replace(stopRateLimit, "s1", "s2", 1))); msg == "" {
		t.Fatal("second session not woken")
	}
	// a later switch wakes s1 again
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyA, time.Now() })
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); !strings.Contains(msg, "to work.") {
		t.Fatalf("msg = %q after a new switch", msg)
	}
}

func TestResumeLeavesSessionAlone(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.Configure("autocontinue", "on") // opt-in
	for _, in := range []string{`not json`, `{"hook_event_name":"StopFailure","error":"server_error","session_id":"s1"}`, `{"hook_event_name":"StopFailure","error":"rate_limit"}`} {
		if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(in)); msg != "" || err != nil {
			t.Fatalf("%s: %q, %v", in, msg, err)
		}
	}
	// no switch: times out quietly
	start := time.Now()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil {
		t.Fatalf("no switch: %q, %v", msg, err)
	}
	if d := time.Since(start); d < resumeWait {
		t.Fatalf("returned after %v, before the wait ran out", d)
	}
	// switched, but to an account that is full too
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" {
		t.Fatalf("woke on a full account: %q", msg)
	}
	// switched to room, but auto-continue is off
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	e.a.Configure("autocontinue", "off")
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" {
		t.Fatalf("woke with auto-continue off: %q", msg)
	}
	e.a.Configure("autocontinue", "on")
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" {
		t.Fatal("no wake with auto-continue back on")
	}
	// turned off while the hook waits: the next switch doesn't wake it
	resumeWait = 5 * time.Second
	done := make(chan struct{})
	defer func() { <-done }() // it still writes state.json once the hook is back
	go func() {
		defer close(done)
		time.Sleep(50 * time.Millisecond)
		e.a.Configure("autocontinue", "off")
		e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	}()
	start = time.Now()
	if msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || time.Since(start) > time.Second {
		t.Fatalf("woke after auto-continue went off: %q after %v", msg, time.Since(start))
	}
}

// The daemon goes by what the hook notes about its session: who it is, so that baton sees whether it still waits, and whether
// Claude Code asks the user something before the session goes on.
func TestResumeNotesItsSession(t *testing.T) {
	week, _ := stopChat(t, "seven_day", "weekly", time.Now().Add(50*time.Hour), time.Now())
	today, _ := stopChat(t, "seven_day", "weekly", time.Now().Add(20*time.Hour), time.Now())
	fable, _ := stopChat(t, "seven_day_overage_included", "Fable", time.Now().Add(20*time.Hour), time.Now())
	const weekly = `{"hook_event_name":"StopFailure","error":"rate_limit","session_id":"s1","last_assistant_message":"You've hit your weekly limit"}`
	for name, c := range map[string]struct {
		hook, auto, question string
		model                string
		asks                 bool
	}{
		"a limit":                                {stopRateLimit, "on", "1", "", false},
		"auto-continue off":                      {stopRateLimit, "off", "1", "", false}, // its hook ends at once, which says it
		"Claude Code asks":                       {stopRateLimit, "on", "", "", true},
		"it is told to ask":                      {stopRateLimit, "on", "0", "", true},
		"its menu is open, days from here":       {week, "on", "1", "", true},
		"nobody knows how far the week's end is": {weekly, "on", "1", "", true},
		"the week ends today":                    {today, "on", "1", "", false},
		"one model's limit":                      {fable, "on", "1", "Fable", false},
	} {
		e := newSwitchEnv(t)
		shortResume(t)
		e.set(t, "autocontinue", c.auto)
		t.Setenv(doctor.AccountDialogEnv, c.question)
		want := map[string]state.StoppedSession{"s1": {Hook: os.Getpid(), Asks: c.asks, Model: c.model}}
		back := make(chan string, 1)
		go func() {
			msg, err := e.a.ResumeAfterSwitch(strings.NewReader(c.hook))
			back <- fmt.Sprint(msg, err)
		}()
		time.Sleep(resumeWait / 2)
		if got := e.state(t).StoppedSessions; !maps.Equal(got, want) {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
		if msg := <-back; msg != "<nil>" || !maps.Equal(e.state(t).StoppedSessions, want) {
			t.Errorf("%s: %s, then %+v", name, msg, e.state(t).StoppedSessions)
		}
	}
}

// A session can stop twice before baton switches, when the user has sent it another message. One hook waits for it then, the
// later one, and one switch wakes it once.
func TestResumeLeavesItToTheLaterHook(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	resumeWait = 5 * time.Second
	e.set(t, "autocontinue", "on")
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	hook := func(pid int) <-chan string {
		woken := make(chan string, 1)
		go func() {
			msg, _ := e.a.resumeAfterSwitch(strings.NewReader(stopRateLimit), pid)
			woken <- msg
		}()
		return woken
	}
	earlier := hook(os.Getppid())
	time.Sleep(100 * time.Millisecond)
	later := hook(os.Getpid())
	select {
	case msg := <-earlier:
		if msg != "" || e.state(t).StoppedSessions["s1"].Hook != os.Getpid() {
			t.Fatalf("the earlier one: %q, %+v", msg, e.state(t).StoppedSessions)
		}
	case <-time.After(resumeWait / 2):
		t.Fatal("the earlier one still waits")
	}
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if msg := <-later; msg == "" || len(e.state(t).StoppedSessions) != 0 {
		t.Fatalf("the later one: %q, %+v", msg, e.state(t).StoppedSessions)
	}
}

// Nothing is left to wake once the session is closed, or has begun a new chat with /clear: that ends its entry, and the hook.
// One that baton has never seen among the open ones is woken all the same: Claude Code may note it late, or elsewhere.
func TestResumeEndsWithItsSession(t *testing.T) {
	for _, seen := range []bool{true, false} {
		e := newSwitchEnv(t)
		shortResume(t)
		resumeWait = 5 * time.Second
		e.set(t, "autocontinue", "on")
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
		e.terminals(t, map[bool]string{true: "s1", false: "s2"}[seen])
		woken := make(chan string, 1)
		go func() {
			msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
			woken <- msg
		}()
		time.Sleep(100 * time.Millisecond)
		e.terminals(t, "s2")
		if err := e.a.autoSwitch(context.Background()); err != nil {
			t.Fatal(err)
		}
		e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
		if msg := <-woken; (msg == "") != seen || len(e.state(t).StoppedSessions) != 0 {
			t.Fatalf("seen %v: %q, %+v", seen, msg, e.state(t).StoppedSessions)
		}
	}
}

// A woken session isn't one that waits any more. One that isn't woken still is, whatever the reason.
func TestResumeForgetsTheSessionItWakes(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.set(t, "autocontinue", "on")
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	try := func(what string, woken bool) {
		t.Helper()
		msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
		if _, waits := e.state(t).StoppedSessions["s1"]; err != nil || (msg != "") != woken || waits == woken {
			t.Errorf("%s: %q, err %v, still listed %v", what, msg, err, waits)
		}
	}
	try("the new account is full too", false)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	try("switched", true)
	try("woken for that switch already", false)
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now().Add(-time.Hour) })
	for _, in := range []string{
		`{"hook_event_name":"StopFailure","error":"server_error","session_id":"s2"}`,
		`{"hook_event_name":"StopFailure","error":"rate_limit","session_id":"s2","last_assistant_message":"This is not your usage limit"}`, // a busy server
	} {
		if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(in)); err != nil || len(e.state(t).StoppedSessions) != 1 {
			t.Errorf("%s: %q %v, %+v", in, msg, err, e.state(t).StoppedSessions)
		}
	}
}

// A file saved with a mistake, and put right a moment later, doesn't cost the session its wake.
func TestResumeWaitsThroughAMistake(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.set(t, "autocontinue", "on")
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	file := filepath.Join(paths.Home(), "settings.json")
	good := readFile(t, file)
	os.WriteFile(file, []byte(`{"autoContinue": tru`), 0o600)
	resumeWait = 5 * time.Second
	done := make(chan struct{})
	defer func() { <-done }()
	go func() {
		defer close(done)
		time.Sleep(100 * time.Millisecond)
		e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
		time.Sleep(100 * time.Millisecond) // what it says isn't known yet: no wake
		os.WriteFile(file, []byte(good), 0o600)
	}()
	began := time.Now()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" || err != nil || time.Since(began) < 200*time.Millisecond {
		t.Fatalf("%q %v after %v", msg, err, time.Since(began))
	}
	// one that stays is told in the end
	os.WriteFile(file, []byte(`{"autoContinue": tru`), 0o600)
	resumeWait = 100 * time.Millisecond
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err == nil {
		t.Fatalf("%q %v", msg, err)
	}
	os.WriteFile(file, []byte(good), 0o600)
	// nor does one in its own file, which it couldn't note its session in at first
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now().Add(-time.Hour) })
	file = filepath.Join(paths.Home(), "state.json")
	good = readFile(t, file)
	os.WriteFile(file, []byte(`{"autoSwitch": tru`), 0o600)
	resumeWait = 5 * time.Second
	woken := make(chan string, 1)
	go func() {
		msg, _ := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
		woken <- msg
	}()
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(file, []byte(good), 0o600)
	time.Sleep(100 * time.Millisecond)
	if s := e.state(t).StoppedSessions["s1"]; s.Hook != os.Getpid() {
		t.Fatalf("not noted: %+v", s)
	}
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now() })
	if msg := <-woken; msg == "" {
		t.Fatal("not woken")
	}
}

func TestLimitHitWithLastSwitchAhead(t *testing.T) {
	e := newSwitchEnv(t)
	now := time.Now()
	// the hook waited for the store lock while a switch finished: still the old account's limit
	e.a.updateState(func(s *state.State) { s.LastSwitch = now.Add(5 * time.Second) })
	if hit, err := e.a.LimitHit(now, false, sessions.Limit{}); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	// saved while the clock was a day ahead
	e.a.updateState(func(s *state.State) { s.LastSwitch = now.Add(24 * time.Hour) })
	if hit, err := e.a.LimitHit(now, false, sessions.Limit{}); !hit || err != nil {
		t.Fatalf("limit dropped: %v %v", hit, err)
	}
}

// A session woken while Claude Code still uses the old account's cached login would stop again, for good.
func TestResumeWaitsForClaudeCodeToPickUpTheSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.Configure("autocontinue", "on")
	resumeWait, resumeSettle = 100*time.Millisecond, 400*time.Millisecond // a switch seen in time still gets its full delay
	at := time.Now()
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, at })
	msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit))
	if msg == "" || err != nil {
		t.Fatalf("not woken: %q, %v", msg, err)
	}
	if d := time.Since(at); d < resumeSettle {
		t.Fatalf("woken %v after the switch, want at least %v", d, resumeSettle)
	}
	// a switch dated far ahead (the clock was wrong) is not one to wake for, and must not keep the hook waiting
	e.a.updateState(func(s *state.State) { s.LastSwitch = time.Now().Add(24 * time.Hour) })
	start := time.Now()
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("msg = %q, %v after %v", msg, err, time.Since(start))
	}
}

func TestResumeFitsTheHookTimeout(t *testing.T) {
	if total := recordWait + resumeWait + resumeSettle + 2*resumePoll; total >= 300*time.Second {
		t.Fatalf("the hook may run %v, past the README's 300 s timeout", total)
	}
}

// After an automatic switch Claude Code is on B while Desktop finishes A. A limit hit in Desktop's Code tab is A's: it
// must let Desktop move to B, not mark B full. A session baton can't place counts as Claude Code's, as before.
func TestLimitHitInDesktopIsDesktopsAccount(t *testing.T) {
	for name, c := range map[string]struct {
		env, file string // CLAUDE_CODE_ENTRYPOINT, and the entrypoint in the session's own file
		desktop   bool
	}{
		"env":            {"claude-desktop", "", true},
		"session file":   {"", "claude-desktop", true},
		"terminal":       {"cli", "cli", false},
		"file beats env": {"claude-desktop", "cli", false},
		"can't tell":     {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			t.Setenv("CLAUDE_CODE_ENTRYPOINT", c.env)
			if c.file != "" {
				writeAll(t, map[string]string{filepath.Join(paths.ClaudeHome(), "sessions", "1.json"): fmt.Sprintf(`{"pid":%d,"sessionId":"s1","entrypoint":%q,"status":"idle"}`, os.Getpid(), c.file)})
			}
			e.autoPendingB(t)
			e.a.updateState(func(s *state.State) { s.AutoSwitch, s.LastSwitch = true, time.Now().Add(-time.Hour) })
			reset := time.Now().Add(3 * time.Hour)
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{
				keyA: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 97, ResetsAt: reset}},
				keyB: {FetchedAt: time.Now(), FiveHour: &state.Window{Pct: 10, ResetsAt: reset}}})
			if err := e.a.ClaudeHook(strings.NewReader(stopRateLimit)); err != nil {
				t.Fatal(err)
			}
			us := e.usage(t)
			if a, b := !us[keyA].HitUntil.IsZero(), !us[keyB].HitUntil.IsZero(); a != c.desktop || b == c.desktop {
				t.Fatalf("marked full: Desktop's account %v, Claude Code's %v", a, b)
			}
			if !c.desktop {
				return
			}
			if err := e.a.autoSwitch(context.Background()); err != nil {
				t.Fatal(err)
			}
			if st := e.state(t); *st.ActiveCode != keyB || *st.ActiveDesktop != keyB || e.dt.quits != 1 {
				t.Fatalf("Code on %v, Desktop on %v (%d restarts), notes %q", *st.ActiveCode, *st.ActiveDesktop, e.dt.quits, e.notes)
			}
		})
	}
}

func TestLimitHitInDesktop(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
	// right after a Claude Code switch it still counts: that switch didn't move the session
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
	if hit, err := e.a.LimitHit(time.Now(), true, sessions.Limit{}); !hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
	if us := e.usage(t); !engine.Limited(us[keyA], time.Now()) || len(us) != 1 {
		t.Fatalf("usage = %+v", us)
	}
	// Desktop on no account baton knows: nothing to mark
	e.a.updateState(func(s *state.State) { s.ActiveDesktop = nil })
	if hit, err := e.a.LimitHit(time.Now(), true, sessions.Limit{}); hit || err != nil {
		t.Fatalf("hit = %v %v", hit, err)
	}
}

// state.json names the account Desktop was on before a sign-in by hand.
func TestLimitHitAfterADesktopSignInByHand(t *testing.T) {
	for uuid, want := range map[string]*state.AccountKey{acctB: &keyB, "99999999-0000-0000-0000-000000000000": nil} {
		e := newSwitchEnv(t)
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{})
		e.desktopLogin(t, uuid)
		if hit, err := e.a.LimitHit(time.Now(), true, sessions.Limit{}); hit != (want != nil) || err != nil {
			t.Fatalf("%s: hit = %v %v", uuid, hit, err)
		}
		us := e.usage(t)
		if want == nil && len(us) != 0 || want != nil && (len(us) != 1 || !engine.Limited(us[*want], time.Now())) {
			t.Errorf("%s: usage = %+v", uuid, us)
		}
	}
}

// A Claude Code switch doesn't move a Desktop session, so waking it would only stop it again.
func TestResumeLeavesDesktopSessionsAlone(t *testing.T) {
	e := newSwitchEnv(t)
	shortResume(t)
	e.a.Configure("autocontinue", "on")
	e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg != "" || err != nil {
		t.Fatalf("msg = %q, %v", msg, err)
	}
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(stopRateLimit)); msg == "" || err != nil {
		t.Fatalf("a terminal session wasn't woken: %v", err)
	}
}

// Woken on an account whose limit for the same model is used up, the session would only stop again.
func TestResumeNeedsRoomForTheModel(t *testing.T) {
	for _, full := range []bool{false, true} {
		e := newSwitchEnv(t)
		shortResume(t)
		e.a.Configure("autocontinue", "on")
		u := state.Usage{FiveHour: &state.Window{Pct: 10, ResetsAt: time.Now().Add(time.Hour)}}
		if full {
			u.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: 100, ResetsAt: time.Now().Add(50 * time.Hour)}}}
		}
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyB: u})
		e.a.updateState(func(s *state.State) { s.ActiveCode, s.LastSwitch = &keyB, time.Now() })
		hook, _ := stopChat(t, "seven_day_overage_included", "Fable", time.Now().Add(50*time.Hour), time.Now())
		if msg, err := e.a.ResumeAfterSwitch(strings.NewReader(hook)); (msg == "") != full || err != nil {
			t.Errorf("Fable full on the new account %v: msg = %q, %v", full, msg, err)
		}
	}
}

// Desktop follows when one of its chats stopped at a single model's limit, if the other account has room for that model.
func TestDesktopFollowsAtOneModelsLimit(t *testing.T) {
	for _, full := range []bool{false, true} {
		e := newSwitchEnv(t)
		e.autoPendingB(t)
		week := time.Now().Add(50 * time.Hour)
		b := state.Usage{FiveHour: &state.Window{Pct: 10, ResetsAt: week}}
		if full {
			b.Models = []state.Model{{Name: "Fable", Window: state.Window{Pct: 100, ResetsAt: week}}}
		}
		e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: {FiveHour: &state.Window{Pct: 40, ResetsAt: week}}, keyB: b})
		if switched, reason, err := e.a.TryDesktop(context.Background(), false); switched || reason != "account still has room" || err != nil {
			t.Fatalf("before the limit: %v %q %v", switched, reason, err)
		}
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", "claude-desktop")
		hook, _ := stopChat(t, "seven_day_overage_included", "Fable", week, time.Now())
		if err := e.a.ClaudeHook(strings.NewReader(hook)); err != nil {
			t.Fatal(err)
		}
		switched, reason, err := e.a.TryDesktop(context.Background(), false)
		if switched == full || full && reason != "the other account is out of room too" || err != nil {
			t.Errorf("Fable full on the other account %v: %v %q %v", full, switched, reason, err)
		}
	}
}

// A switch at a model's limit can be held back for long, by the user or by a busy chat. The chat that stopped still waits
// for it then, however old the stop is.
func TestDesktopStillLeavesAModelsLimitLater(t *testing.T) {
	keyC := state.AccountKey{AccountUUID: "cccccccc-0000-0000-0000-000000000003", OrgUUID: "org-c"}
	week := time.Now().Add(50 * time.Hour)
	with := func(five, fable float64) state.Usage {
		return state.Usage{FiveHour: &state.Window{Pct: five, ResetsAt: week}, Models: []state.Model{{Name: "Fable", Window: state.Window{Pct: fable, ResetsAt: week}}}}
	}
	for name, c := range map[string]struct {
		stop, pending time.Duration // how long ago
		a, b          state.Usage   // as read since
		on            state.AccountKey
		reason        string
	}{
		"Fable is still used up":              {40 * time.Minute, 39 * time.Minute, with(40, 100), with(10, 10), keyB, ""},
		"the switch was pending before":       {40 * time.Minute, 3 * time.Hour, with(40, 100), with(10, 10), keyB, ""},
		"Fable has room again":                {40 * time.Minute, 39 * time.Minute, with(40, 0), with(10, 10), keyA, "account still has room"},
		"the switch came long after the stop": {40 * time.Minute, 5 * time.Minute, with(40, 100), with(10, 10), keyA, "account still has room"}, // the user went on with another model
		"it stopped the day before yesterday": {48 * time.Hour, 49 * time.Hour, with(40, 100), with(10, 10), keyA, "account still has room"},
		"the other account ran out of Fable":  {40 * time.Minute, 39 * time.Minute, with(40, 100), with(10, 100), keyC, ""},
		"the whole account is out by now":     {10 * time.Minute, 9 * time.Minute, with(100, 100), with(10, 100), keyB, ""}, // B has room for the other models
	} {
		e := newSwitchEnv(t)
		e.threeAccounts(t)
		e.setPct(keyC, 40)
		stopped := with(40, 100)
		stopped.HitModel, stopped.HitUntil = "Fable", time.Now().Add(staleAfter-c.stop)
		us := e.usage(t)
		us[keyA] = stopped
		e.a.Store.SaveUsage(us)
		e.a.updateState(func(s *state.State) { s.PendingDesktop, s.PendingSince = &keyB, time.Now().Add(-c.pending) })
		if _, err := e.a.saveReadings([]pollResult{{key: keyA, usage: c.a}, {key: keyB, usage: c.b}}, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := e.a.autoSwitch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if st := e.state(t); *st.ActiveDesktop != c.on || st.PendingReason != c.reason {
			t.Errorf("%s: Desktop on %s, %q", name, st.ActiveDesktop.AccountUUID, st.PendingReason)
		}
	}
}
