package app

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/state"
)

func TestMenuLabels(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	u := &state.Usage{
		FiveHour: &state.Window{Pct: 2.4, ResetsAt: now.Add(4*time.Hour + 45*time.Minute + 30*time.Second)},
		SevenDay: &state.Window{Pct: 2, ResetsAt: now.Add(6*24*time.Hour + 18*time.Hour + 10*time.Minute)},
	}
	work := Row{Slot: 1, Alias: "work", Email: "me@x.com", Active: true, Usage: u}
	home := Row{Slot: 2, Email: "jane.doe@y.com"}

	cases := []struct{ got, want string }{
		{MenuTitle([]Row{home, work}, "account"), "work 2%"},
		{MenuTitle([]Row{home}, "account"), "baton"},
		{MenuTitle(nil, "account"), ""},
		{MenuTitle([]Row{{Email: "jane@y.com", Active: true}}, "account"), "jane"},
		{StatusLine([]Row{home, work}), "baton: work 5h 2%"},
		{StatusLine([]Row{home}), ""},
		{StatusLine(nil), ""},
		{StatusLine([]Row{{Email: "jane@y.com", Active: true}}), "baton: jane"},
		{RowLabel(work, now), "✓ work  5h 2% · 7d 2%"},
		{RowLabel(home, now), "  jane.doe"},
		{RowLabel(Row{Email: "a@b", Disabled: true, Unhealthy: true}, now), "  a  auto-switch off · needs sign-in"},
		{DesktopPausedLabel(state.State{DesktopDisabled: true, DesktopDisabledReason: "Desktop config"}, ""), "Desktop switching paused: the Desktop config check failed. Run doctor."},
		{ResetsLabel(u, now), "Resets: 5h in 4h 45m · 7d in 6d 18h"},
		{ResetsLabel(nil, now), ""},
		{ChatLabel(chats.Conversation{Name: "Name", UpdatedAt: time.Date(2026, 12, 4, 22, 0, 0, 0, time.Local)}), "Name · Dec 4"},
		{ChatLabel(chats.Conversation{UpdatedAt: time.Date(2026, 12, 4, 22, 0, 0, 0, time.Local)}), "Untitled chat · Dec 4"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: got %q, want %q", i, c.got, c.want)
		}
	}
}

// The menu bar has little room, next to the notch even less: what it shows there is the user's choice.
func TestMenuBarShowsWhatTheUserPicked(t *testing.T) {
	win := func(pct float64) *state.Window { return &state.Window{Pct: pct} }
	home := Row{Alias: "home"}
	work := Row{Alias: "work", Active: true, Usage: &state.Usage{FiveHour: win(42), SevenDay: win(71)}}
	weekly := Row{Alias: "free", Active: true, Usage: &state.Usage{SevenDay: win(12)}}
	unread := Row{Alias: "new", Active: true}
	for _, c := range []struct {
		row                          *Row
		show, update, title, tooltip string
		icon                         bool
	}{
		{&work, "account", "", "work 42%", "baton: work  5h 42% · 7d 71%", false},
		{&work, "both", "", "work 42% · 7d 71%", "baton: work  5h 42% · 7d 71%", false},
		{&work, "usage", "", "42%", "baton: work  5h 42% · 7d 71%", true},
		{&work, "icon", "", "", "baton: work  5h 42% · 7d 71%", true},
		{&work, "account", "1.3.0", "work 42% ↑", "baton: work  5h 42% · 7d 71%\nbaton 1.3.0 is available", false},
		{&work, "icon", "1.3.0", "↑", "baton: work  5h 42% · 7d 71%\nbaton 1.3.0 is available", true},
		{&weekly, "account", "", "free 7d 12%", "baton: free  7d 12%", false},
		{&weekly, "both", "", "free 7d 12%", "baton: free  7d 12%", false},
		{&weekly, "usage", "", "7d 12%", "baton: free  7d 12%", true},
		{&unread, "both", "", "new", "baton: new", false},
		{&unread, "usage", "", "", "baton: new", true},
		{&home, "account", "", "baton", "baton", false}, // none is active
		{&home, "usage", "", "", "baton", true},
		{nil, "account", "", "", "baton", true},
		{nil, "account", "1.3.0", "↑", "baton 1.3.0 is available", true},
	} {
		var rows []Row
		if c.row != nil {
			rows = []Row{home, *c.row}
		}
		if title, tooltip, icon := MenuBar(rows, c.show, c.update, time.Now()); title != c.title || tooltip != c.tooltip || icon != c.icon {
			t.Errorf("%+v, %s, update %q: %q, %q, icon %v; want %q, %q, icon %v", rows, c.show, c.update, title, tooltip, icon, c.title, c.tooltip, c.icon)
		}
	}
}

func TestHandoffSourcePrefersOfferThenNewestSnapshot(t *testing.T) {
	e := newSwitchEnv(t) // Desktop on A; B has a snapshot
	if k, ok := e.a.HandoffSource(); !ok || k != keyB {
		t.Fatalf("source = %v %v", k, ok)
	}
	e.a.OfferHandoff(keyA)
	if k, ok := e.a.HandoffSource(); !ok || k != keyB {
		t.Fatalf("source with Desktop back on the offered account = %v %v", k, ok)
	}
	e.a.updateState(func(s *state.State) { s.ActiveDesktop = &keyB })
	if k, ok := e.a.HandoffSource(); !ok || k != keyA {
		t.Fatalf("offered source = %v %v", k, ok)
	}
	accts, _ := e.a.Store.Accounts()
	e.a.Store.SaveAccounts(accts[1:])
	if k, ok := e.a.HandoffSource(); ok {
		t.Fatalf("removed account offered: %v", k)
	}
}

func TestMenuChatsFetchesOnlyWhenAsked(t *testing.T) {
	e := newHandoffEnv(t)
	ctx := context.Background()
	done := make(chan struct{}, 1)
	menuChats := func() ([]chats.Conversation, ChatsState, error) {
		return e.a.MenuChats(e.key, func() { done <- struct{}{} })
	}
	loaded := func() ([]chats.Conversation, ChatsState, error) { // a build that starts a fetch, then the one after it
		t.Helper()
		if _, st, err := menuChats(); st != ChatsLoading || err != nil {
			t.Fatalf("asked: %v %v", st, err)
		}
		<-done
		return menuChats()
	}
	if convs, st, err := menuChats(); st != ChatsNone || convs != nil || err != nil || e.hits.Load() != 0 {
		t.Fatalf("fetched without being asked: %v %v %v, %d hits", convs, st, err, e.hits.Load())
	}
	e.a.WantChats() // "Load recent chats"
	if convs, st, err := loaded(); st != ChatsLoaded || err != nil || len(convs) != 1 {
		t.Fatalf("asked: %v %v %v", convs, st, err)
	}
	hits := e.hits.Load()
	age := func(d time.Duration) { // pretend the last fetch happened d ago
		e.a.mu.Lock()
		c := e.a.chatCache[e.key]
		c.at = time.Now().Add(-d)
		e.a.chatCache[e.key] = c
		e.a.mu.Unlock()
	}
	age(5 * time.Minute)
	if convs, st, _ := menuChats(); st != ChatsLoaded || len(convs) != 1 || e.hits.Load() != hits {
		t.Fatal("the loaded list should show without a refetch")
	}
	age(11 * time.Minute)
	if _, st, _ := menuChats(); st != ChatsNone || e.hits.Load() != hits {
		t.Fatal("an old list should go away, not be refetched")
	}
	e.a.OfferHandoff(e.key) // after a Desktop switch
	if _, st, err := loaded(); st != ChatsLoaded || err != nil {
		t.Fatalf("offer: %v %v", st, err)
	}
	hits = e.hits.Load()

	// errors are cached too: a denied Keychain prompt is not retried every call
	e.a.KC = keychain.NewFake() // no Claude Safe Storage password
	age(3 * time.Minute)
	if _, err := e.a.RecentChats(ctx, e.key); err == nil {
		t.Fatal("expected a cookie error")
	}
	e.a.KC = nil // a second read would panic
	if _, err := e.a.RecentChats(ctx, e.key); err == nil || e.hits.Load() != hits {
		t.Fatal("cached error not returned")
	}
}

// promptKC is a Keychain whose Desktop cookie key sits behind a macOS prompt until answered.
type promptKC struct {
	keychain.Keychain
	asked    atomic.Int32
	answered chan struct{}
}

func (k *promptKC) Get(service, account string) ([]byte, error) {
	if service == "Claude Safe Storage" {
		k.asked.Add(1)
		<-k.answered
	}
	return k.Keychain.Get(service, account)
}

func TestMenuChatsDoesNotWaitForAKeychainPrompt(t *testing.T) {
	e := newHandoffEnv(t)
	kc := &promptKC{Keychain: e.a.KC, answered: make(chan struct{})}
	e.a.KC = kc
	done := make(chan struct{}, 1)
	build := func() ChatsState {
		t.Helper()
		got := make(chan ChatsState, 1)
		go func() {
			_, st, _ := e.a.MenuChats(e.key, func() { done <- struct{}{} })
			got <- st
		}()
		select {
		case st := <-got:
			return st
		case <-time.After(5 * time.Second):
			t.Fatal("the menu waits for the prompt")
			return 0
		}
	}
	for range 3 { // later ticks, and a second click, while the prompt is open
		e.a.WantChats()
		if st := build(); st != ChatsLoading {
			t.Fatalf("state %v while the prompt is open", st)
		}
	}
	close(kc.answered)
	<-done
	if n := kc.asked.Load(); n != 1 {
		t.Fatalf("%d prompts", n)
	}
	build() // the click made meanwhile is served from the cache
	<-done
	if st := build(); st != ChatsLoaded {
		t.Fatalf("state %v after the answer", st)
	}
}

func TestMenuChatsShowsATimeoutAndRetriesAtOnce(t *testing.T) {
	e := newHandoffEnv(t)
	slow := e.a.chatClient
	e.a.chatClient = func(c map[string]string) *chats.Client {
		cl := slow(c)
		cl.HTTP = &http.Client{Transport: timeoutTransport{}}
		return cl
	}
	done := make(chan struct{}, 1)
	load := func() (ChatsState, error) {
		e.a.WantChats()
		e.a.MenuChats(e.key, func() { done <- struct{}{} })
		<-done
		_, st, err := e.a.MenuChats(e.key, nil)
		return st, err
	}
	if st, err := load(); st != ChatsLoaded || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("after a timeout: %v %v", st, err)
	}
	e.a.chatClient = slow
	if st, err := load(); st != ChatsLoaded || err != nil {
		t.Fatalf("retry: %v %v", st, err)
	}
}

type timeoutTransport struct{}

func (timeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}
