package app

import (
	"context"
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
		{MenuTitle([]Row{home, work}), "work 2%"},
		{MenuTitle([]Row{home}), "baton"},
		{MenuTitle(nil), ""},
		{MenuTitle([]Row{{Email: "jane@y.com", Active: true}}), "jane"},
		{StatusLine([]Row{home, work}), "baton: work 5h 2%"},
		{StatusLine([]Row{home}), ""},
		{StatusLine(nil), ""},
		{StatusLine([]Row{{Email: "jane@y.com", Active: true}}), "baton: jane"},
		{RowLabel(work), "✓ work  5h 2% · 7d 2%"},
		{RowLabel(home), "  jane.doe"},
		{RowLabel(Row{Email: "a@b", Disabled: true, Unhealthy: true}), "  a  auto-switch off · needs sign-in"},
		{AddedText(state.Account{Email: "jane@y.com", HasDesktop: true}), "Added jane. To add another, log in to Claude Code with it, then pick Add again."},
		{AddedText(state.Account{Email: "jane@y.com"}), "Added jane for Claude Code. Claude Desktop is on another account, so its login wasn't saved: sign Desktop in to this account and pick Add again."},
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
	if convs, ok, err := e.a.MenuChats(ctx, e.key); ok || convs != nil || err != nil || e.hits.Load() != 0 {
		t.Fatalf("fetched without being asked: %v %v %v, %d hits", convs, ok, err, e.hits.Load())
	}
	e.a.WantChats() // "Load recent chats"
	if convs, ok, err := e.a.MenuChats(ctx, e.key); !ok || err != nil || len(convs) != 1 {
		t.Fatalf("asked: %v %v %v", convs, ok, err)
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
	if convs, ok, _ := e.a.MenuChats(ctx, e.key); !ok || len(convs) != 1 || e.hits.Load() != hits {
		t.Fatal("the loaded list should show without a refetch")
	}
	age(11 * time.Minute)
	if _, ok, _ := e.a.MenuChats(ctx, e.key); ok || e.hits.Load() != hits {
		t.Fatal("an old list should go away, not be refetched")
	}
	e.a.OfferHandoff(e.key) // after a Desktop switch
	if _, ok, err := e.a.MenuChats(ctx, e.key); !ok || err != nil {
		t.Fatalf("offer: %v %v", ok, err)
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
