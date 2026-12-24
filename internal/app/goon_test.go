package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
			e.a.Store.SaveSettings(state.Settings{AutoContinue: c.autoContinue})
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
	e.a.Store.SaveSettings(state.Settings{AutoContinue: true})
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
	e.a.Store.SaveSettings(state.Settings{AutoContinue: true})
	desktopChat(t, "week", "seven_day", "weekly", time.Now().Add(50*time.Hour))
	writeAll(t, map[string]string{filepath.Join(paths.DesktopDir(), continueList): `{"windows":`})
	e.pendingB(t)
	switched, _, err := e.a.TryDesktop(context.Background(), true)
	if !switched || err == nil || !strings.Contains(err.Error(), continueList) {
		t.Fatal(switched, err)
	}
	e.wantDesktopOn(t, keyB, 1)
}
