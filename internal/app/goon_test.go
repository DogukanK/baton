package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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

// desktopChat puts a chat in A's Code tab that a limit stopped an hour ago; no kind: Claude finished it.
func desktopChat(t *testing.T, id, kind, name string, reset time.Time) {
	t.Helper()
	end := `{"type":"assistant","message":{"model":"claude-opus-5-5","content":[{"type":"text","text":"done"}]}}`
	if kind != "" {
		_, path := stopChat(t, kind, name, reset, time.Now().Add(-time.Hour))
		end = readFile(t, path)
	}
	writeAll(t, map[string]string{
		filepath.Join(paths.DesktopDir(), "claude-code-sessions", acctA, orgA, "local_"+id+".json"): `{"cliSessionId":"cli-` + id + `","isArchived":false,"lastActivityAt":1}`,
		filepath.Join(paths.ClaudeHome(), "projects", "-app", "cli-"+id+".jsonl"):                   end,
	})
}

const continueList = "ccd-limit-auto-resume.json"

func armedOnA(id string, reset time.Time) string {
	return fmt.Sprintf(`{"choices":{},"migrated":[],"windows":{"%s/%s":{"local_%s":{"resetsAt":%d,"attempt":0,"optedIn":true,"armed":true}}}}`, acctA, orgA, id, reset.Unix())
}

// goingOn is Desktop's list of the chats that go on by themselves on k, with when.
func goingOn(t *testing.T, k state.AccountKey) map[string]time.Time {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(paths.DesktopDir(), continueList))
	if err != nil {
		return nil
	}
	var l struct {
		Windows map[string]map[string]struct {
			ResetsAt int64
			Armed    bool
		}
	}
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	out := map[string]time.Time{}
	for id, w := range l.Windows[k.AccountUUID+"/"+k.OrgUUID] {
		if w.Armed {
			out[strings.TrimPrefix(id, "local_")] = time.Unix(w.ResetsAt, 0)
		}
	}
	return out
}

// Chats a limit stopped on the account Desktop leaves go on under the new one, as soon as Desktop is open again.
func TestStoppedDesktopChatsGoOnAfterTheSwitch(t *testing.T) {
	own := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	week := time.Now().Add(50 * time.Hour)
	full := func(pct, fable float64) state.Usage {
		return state.Usage{FiveHour: &state.Window{Pct: pct, ResetsAt: own}, SevenDay: &state.Window{Pct: 10, ResetsAt: week},
			Models: []state.Model{{Name: "Fable", Window: state.Window{Pct: fable, ResetsAt: week}}}}
	}
	now := time.Time{} // in want: at once
	for name, c := range map[string]struct {
		autoContinue bool
		b            state.Usage
		want         map[string]time.Time
	}{
		"auto-continue":                             {true, full(10, 10), map[string]time.Time{"five": now, "week": now, "fable": now}},
		"auto-continue, Fable is out there too":     {true, full(10, 100), map[string]time.Time{"five": now, "week": now}},
		"auto-continue, the new account is out too": {true, full(100, 10), map[string]time.Time{"five": own}},
		"no auto-continue: what Desktop had listed": {false, full(10, 10), map[string]time.Time{"five": own}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			buf := e.captureLog()
			e.set(t, "autocontinue", map[bool]string{true: "on", false: "off"}[c.autoContinue])
			e.a.Store.SaveUsage(map[state.AccountKey]state.Usage{keyA: full(100, 10), keyB: c.b})
			desktopChat(t, "five", "five_hour", "5-hour", own)
			desktopChat(t, "week", "seven_day", "weekly", week)
			desktopChat(t, "fable", "seven_day_overage_included", "Fable", week)
			desktopChat(t, "done", "", "", own)
			desktopChat(t, "terminal", "seven_day", "weekly", week)
			writeAll(t, map[string]string{
				filepath.Join(paths.DesktopDir(), continueList):         armedOnA("five", own),
				filepath.Join(paths.ClaudeHome(), "sessions", "1.json"): fmt.Sprintf(`{"pid":%d,"entrypoint":"cli","status":"idle","sessionId":"cli-terminal"}`, os.Getpid()),
			})
			e.pendingB(t)
			var atLaunch map[string]time.Time
			e.a.Desktop = &hookDesktop{fakeDesktop: e.dt, atLaunch: func() { atLaunch = goingOn(t, keyB) }}
			if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
				t.Fatal(switched, err)
			}
			if len(atLaunch) != len(c.want) {
				t.Fatalf("going on when Desktop opened: %v", atLaunch)
			}
			for id, at := range c.want {
				got, ok := atLaunch[id]
				if at.IsZero() {
					at = time.Now()
				}
				if !ok || got.Sub(at).Abs() > 5*time.Second {
					t.Errorf("%s goes on at %v, want %v", id, got, at)
				}
			}
			if left := goingOn(t, keyA); len(left) != 0 {
				t.Errorf("still waiting on the old account: %v", left)
			}
			if want := fmt.Sprintf("%d chats that a limit stopped go on by themselves under account %s", len(c.want), acctB); !strings.Contains(buf.String(), want) {
				t.Errorf("log = %q", buf.String())
			}
		})
	}
}

// baton died once the restore was done, before the chats were carried over: the next try still does it.
func TestStoppedDesktopChatsGoOnAfterACrash(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "autocontinue", "on")
	desktopChat(t, "week", "seven_day", "weekly", time.Now().Add(50*time.Hour))
	e.dt.running = false
	e.pendingB(t)
	e.a.updateState(func(s *state.State) { s.RelaunchDesktop, s.DesktopHalfRestored = true, true })
	if _, err := desktop.Restore(acctB); err != nil {
		t.Fatal(err)
	}
	if _, reason, err := e.a.TryDesktop(context.Background(), false); reason != "" || err != nil {
		t.Fatalf("%q %v", reason, err)
	}
	if got := goingOn(t, keyB); len(got) != 1 {
		t.Fatalf("going on: %v", got)
	}
}

// A list baton can't read holds nothing back: Desktop still switches, and baton says what didn't work.
func TestUnreadableContinueListDoesNotStopTheSwitch(t *testing.T) {
	e := newSwitchEnv(t)
	e.set(t, "autocontinue", "on")
	desktopChat(t, "week", "seven_day", "weekly", time.Now().Add(50*time.Hour))
	writeAll(t, map[string]string{filepath.Join(paths.DesktopDir(), continueList): `{"windows":`})
	e.pendingB(t)
	switched, _, err := e.a.TryDesktop(context.Background(), true)
	if !switched || err == nil || !strings.Contains(err.Error(), continueList) {
		t.Fatal(switched, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}

// baton has a chat go on once for each stop. The user may have unticked it then, and Desktop forgets that after 6 hours.
func TestAStoppedChatGoesOnOnlyOnce(t *testing.T) {
	e := newSwitchEnv(t)
	e.setPct(keyA, 10)
	e.set(t, "autocontinue", "on")
	week := time.Now().Add(50 * time.Hour)
	to := func(k state.AccountKey, want int) {
		t.Helper()
		if err := e.a.SwitchCode(context.Background(), k); err != nil {
			t.Fatal(err)
		}
		if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
			t.Fatal(switched, err)
		}
		if got := goingOn(t, k); len(got) != want {
			t.Fatalf("going on under %s: %v, want %d", k.AccountUUID, got, want)
		}
		desktopLogs(t, desktopStarts, signedIn(k))
	}
	e.a.updateState(func(s *state.State) {
		s.WentOn = map[string]time.Time{"local_old": time.Now().Add(-8 * 24 * time.Hour)}
	})
	desktopChat(t, "week", "seven_day", "weekly", week)
	terminal := filepath.Join(paths.ClaudeHome(), "sessions", "1.json")
	writeAll(t, map[string]string{terminal: fmt.Sprintf(`{"pid":%d,"entrypoint":"cli","status":"idle","sessionId":"cli-week"}`, os.Getpid())})
	to(keyB, 0)
	os.Remove(terminal) // it didn't go on, so its turn is still to come
	to(keyA, 1)
	writeAll(t, map[string]string{filepath.Join(paths.DesktopDir(), continueList): `{"choices":{},"windows":{}}`})
	to(keyB, 0)
	to(keyA, 0)
	desktopChat(t, "week", "seven_day", "weekly", week) // the user went on with it, and the limit stopped it again
	to(keyB, 1)
	if _, ok := e.state(t).WentOn["local_old"]; ok {
		t.Error("a stop that is too old to count is still remembered")
	}
}

// How long ago a limit may have stopped a chat for it to go on is the user's choice.
func TestChatsGoOnAsFarBackAsSet(t *testing.T) {
	for _, c := range []struct {
		catchup string
		want    []string
	}{{"1h", nil}, {"default", []string{"today"}}, {"3d", []string{"today", "yesterday"}}} {
		e := newSwitchEnv(t)
		e.setPct(keyA, 10)
		e.set(t, "autocontinue", "on")
		e.set(t, "catchup", c.catchup)
		week := time.Now().Add(50 * time.Hour)
		for id, ago := range map[string]time.Duration{"today": 5 * time.Hour, "yesterday": 30 * time.Hour, "before": 80 * time.Hour} {
			desktopChat(t, id, "seven_day", "weekly", week)
			_, end := stopChat(t, "seven_day", "weekly", week, time.Now().Add(-ago))
			writeAll(t, map[string]string{filepath.Join(paths.ClaudeHome(), "projects", "-app", "cli-"+id+".jsonl"): readFile(t, end)})
		}
		e.pendingB(t)
		if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
			t.Fatal(switched, err)
		}
		if got := slices.Sorted(maps.Keys(goingOn(t, keyB))); !slices.Equal(got, c.want) {
			t.Errorf("%s: going on: %v, want %v", c.catchup, got, c.want)
		}
		// a longer time set later doesn't bring back what had its turn and was unticked
		desktopLogs(t, desktopStarts, signedIn(keyB))
		writeAll(t, map[string]string{filepath.Join(paths.DesktopDir(), continueList): `{"choices":{},"windows":{}}`})
		e.set(t, "catchup", "1h")
		for _, k := range []state.AccountKey{keyA, keyB} {
			if err := e.a.SwitchCode(context.Background(), k); err != nil {
				t.Fatal(err)
			}
			if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil {
				t.Fatal(switched, err)
			}
			desktopLogs(t, desktopStarts, signedIn(k))
			e.set(t, "catchup", "7d")
		}
		if got := slices.Sorted(maps.Keys(goingOn(t, keyB))); slices.ContainsFunc(got, func(id string) bool { return slices.Contains(c.want, id) }) {
			t.Errorf("%s: %v go on again, of which %v had their turn", c.catchup, got, c.want)
		}
	}
}

// By the next switch Desktop has let a chat of the last one go. Unless it had its turn there, that switch takes it up.
func TestStoppedChatsStillGoOnAfterTheNextSwitch(t *testing.T) {
	for name, c := range map[string]struct {
		closed bool
		late   bool          // it quit only after baton had given up on that
		passed time.Duration // since baton entered it in Desktop's list
		says   []string
		want   int
	}{
		"Desktop was closed all the while":   {closed: true, want: 1},
		"it stood at its login page":         {says: []string{desktopStarts, atLoginPage}, want: 1},
		"they signed in there after 7 hours": {passed: 7 * time.Hour, says: []string{desktopStarts, atLoginPage, leftSignIn, signedIn(keyB)}, want: 1},
		"they signed in there after 5 hours": {passed: 5 * time.Hour, says: []string{desktopStarts, atLoginPage, leftSignIn, signedIn(keyB)}},
		"it was open, but its log is silent": {},
		"that, and it took long to quit":     {late: true},
	} {
		e := newSwitchEnv(t)
		e.setPct(keyA, 10)
		e.set(t, "autocontinue", "on")
		desktopChat(t, "week", "seven_day", "weekly", time.Now().Add(50*time.Hour))
		e.dt.running = !c.closed
		e.pendingB(t)
		if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil || len(goingOn(t, keyB)) != 1 {
			t.Fatal(name, switched, err)
		}
		e.a.updateState(func(s *state.State) { s.LoginCheck.ChatsAt = time.Now().Add(-c.passed) })
		desktopLogs(t, c.says...)
		writeAll(t, map[string]string{filepath.Join(paths.DesktopDir(), continueList): `{"choices":{},"windows":{}}`})
		if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
			t.Fatal(name, err)
		}
		if c.late {
			e.dt.quitErr = desktop.ErrQuitRefused
			e.a.TryDesktop(context.Background(), true)
			e.dt.running, e.dt.quitErr = false, nil
		}
		if switched, _, err := e.a.TryDesktop(context.Background(), true); !switched || err != nil || len(goingOn(t, keyA)) != c.want {
			t.Errorf("%s: %v %v, going on %v, want %d", name, switched, err, goingOn(t, keyA), c.want)
		}
	}
}

// Desktop drops a chat that should have gone on 6 hours ago. While it stays closed after a switch, baton keeps them.
func TestStoppedChatsWaitForAClosedDesktop(t *testing.T) {
	e := newSwitchEnv(t)
	(&fakeAPI{usage: map[string]int{"at-" + acctA: 10, "at-B": 10}}).serve(t, e)
	e.set(t, "autocontinue", "on")
	desktopChat(t, "week", "seven_day", "weekly", time.Now().Add(50*time.Hour))
	e.dt.running = false
	e.pendingB(t)
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatal(switched, err)
	}
	later := func(passed time.Duration, fresh bool) {
		t.Helper()
		then := time.Now().Add(-passed)
		p := filepath.Join(paths.DesktopDir(), continueList)
		writeAll(t, map[string]string{p: strings.Replace(armedOnA("week", then), acctA+"/"+orgA, acctB+"/"+orgB, 1)})
		e.a.updateState(func(s *state.State) {
			if s.LoginCheck != nil {
				s.LoginCheck.ChatsAt = then
			}
		})
		e.tickAt(t, 0)
		if at := goingOn(t, keyB)["week"]; (time.Since(at).Abs() < time.Minute) != fresh {
			t.Fatalf("%v later it goes on at %v", passed, at)
		}
	}
	later(4*time.Hour, false)
	later(5*time.Hour+time.Minute, true)
	later(9*time.Hour, true)   // the Mac slept
	later(-24*time.Hour, true) // its clock was wrong at the switch
	e.a.updateState(func(s *state.State) { s.DesktopDisabled = true })
	later(9*time.Hour, false)
	e.a.updateState(func(s *state.State) { s.DesktopDisabled = false })
	terminal := filepath.Join(paths.ClaudeHome(), "sessions", "1.json")
	writeAll(t, map[string]string{terminal: fmt.Sprintf(`{"pid":%d,"entrypoint":"cli","status":"idle","sessionId":"cli-week"}`, os.Getpid())})
	later(9*time.Hour, false)
	os.Remove(terminal) // left out once, not for good
	later(9*time.Hour, true)
	e.setPct(keyB, 100)
	later(9*time.Hour, false)
	e.setPct(keyB, 10) // the new account has room again
	e.tickAt(t, 0)
	if at := goingOn(t, keyB)["week"]; time.Since(at) > time.Minute {
		t.Fatalf("with room again it goes on at %v", at)
	}
	e.dt.running = true
	later(9*time.Hour, false)
	e.says(t, desktopStarts, signedIn(keyB))
	e.dt.running = false // opened and closed again: from then on it is Desktop's business
	later(9*time.Hour, false)
}

// Only the chats of the last switch wait for a closed Desktop. One of an earlier switch went on then, or the user
// unticked it.
func TestChatsOfAnEarlierSwitchDoNotWait(t *testing.T) {
	e := newSwitchEnv(t)
	(&fakeAPI{usage: map[string]int{"at-" + acctA: 10, "at-B": 10}}).serve(t, e)
	e.setPct(keyA, 10)
	e.set(t, "autocontinue", "on")
	desktopChat(t, "week", "seven_day", "weekly", time.Now().Add(50*time.Hour))
	e.pendingB(t)
	e.a.TryDesktop(context.Background(), true)
	if got := goingOn(t, keyB); len(got) != 1 {
		t.Fatalf("going on under B: %v", got)
	}
	desktopLogs(t, desktopStarts, signedIn(keyB))
	writeAll(t, map[string]string{filepath.Join(paths.DesktopDir(), continueList): `{"choices":{},"windows":{}}`}) // unticked, 7 hours ago
	desktopChat(t, "new", "seven_day", "weekly", time.Now().Add(50*time.Hour))
	e.dt.running = false
	if err := e.a.SwitchCode(context.Background(), keyA); err != nil {
		t.Fatal(err)
	}
	if switched, _, err := e.a.TryDesktop(context.Background(), false); !switched || err != nil {
		t.Fatal(switched, err)
	}
	desktopChat(t, "terminal", "seven_day", "weekly", time.Now().Add(50*time.Hour)) // stopped since, elsewhere
	e.a.updateState(func(s *state.State) { s.LoginCheck.ChatsAt = time.Now().Add(-6 * time.Hour) })
	e.tickAt(t, 0)
	if got := goingOn(t, keyA); len(got) != 1 || got["new"].IsZero() || time.Since(e.state(t).LoginCheck.ChatsAt) > time.Minute {
		t.Fatalf("going on under A: %v", got)
	}
}
