package state

import (
	"os"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	t.Setenv("BATON_HOME", t.TempDir()+"/.baton")
	s, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSettingsDefaults(t *testing.T) {
	got, err := open(t).Settings()
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{95, 10, 5 * time.Minute, 60 * time.Second, 60 * time.Second, "best", false, false, false, false}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	s := open(t)
	in := Settings{90, 5, 2 * time.Minute, 30 * time.Second, 15 * time.Second, "round-robin", true, false, true, true}
	if err := s.SaveSettings(in); err != nil {
		t.Fatal(err)
	}
	got, err := s.Settings()
	if err != nil || got != in {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestAccountsRoundTrip(t *testing.T) {
	s := open(t)
	in := []Account{{Slot: 1, Key: AccountKey{"a", "o"}, Email: "a@x.com", Alias: "work", HasCode: true,
		OAuthAccount: map[string]any{"emailAddress": "a@x.com"}, RefreshFailures: 2}}
	if err := s.SaveAccounts(in); err != nil {
		t.Fatal(err)
	}
	got, err := s.Accounts()
	if err != nil || len(got) != 1 || got[0].Key != in[0].Key || got[0].Alias != "work" ||
		got[0].OAuthAccount["emailAddress"] != "a@x.com" || got[0].RefreshFailures != 2 {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestStateAndUsageRoundTrip(t *testing.T) {
	s := open(t)
	k := AccountKey{"a", "o"}
	st := State{ActiveCode: &k, PendingDesktop: &k, AutoSwitch: true, DesktopDisabled: true,
		DesktopDisabledReason: "x", LastSwitch: time.Unix(100, 0).UTC()}
	if err := s.SaveState(st); err != nil {
		t.Fatal(err)
	}
	got, err := s.State()
	if err != nil || got.ActiveCode == nil || *got.ActiveCode != k || got.ActiveDesktop != nil ||
		!got.DesktopDisabled || got.DesktopDisabledReason != "x" || !got.LastSwitch.Equal(st.LastSwitch) {
		t.Fatalf("got %+v err %v", got, err)
	}
	u := map[AccountKey]Usage{k: {FiveHour: &Window{Pct: 42, ResetsAt: time.Unix(200, 0).UTC()}, Limited: true}}
	if err := s.SaveUsage(u); err != nil {
		t.Fatal(err)
	}
	gu, err := s.Usage()
	if err != nil || gu[k].FiveHour == nil || gu[k].FiveHour.Pct != 42 || !gu[k].Limited {
		t.Fatalf("got %+v err %v", gu, err)
	}
	raw, _ := os.ReadFile(s.dir + "/usage.json")
	if !strings.Contains(string(raw), `"a:o"`) {
		t.Fatalf("map key format: %s", raw)
	}
}

func TestFindBySlotEmailAlias(t *testing.T) {
	s := open(t)
	if err := s.SaveAccounts([]Account{
		{Slot: 1, Key: AccountKey{"a", "o"}, Email: "a@x.com", Alias: "work"},
		{Slot: 2, Key: AccountKey{"b", "o"}, Email: "b@x.com", Alias: "home"},
	}); err != nil {
		t.Fatal(err)
	}
	for q, slot := range map[string]int{"2": 2, "a@x.com": 1, "B@X.com": 2, "work": 1, "home": 2} {
		a, err := s.Find(q)
		if err != nil || a.Slot != slot {
			t.Fatalf("Find(%q) = %+v, %v", q, a, err)
		}
	}
	if _, err := s.Find("nope"); err == nil {
		t.Fatal("want error")
	}
}

// One email can be saved for two organizations, and two emails can start the same: Find never picks one of them.
// An alias the user chose goes before a name baton made up.
func TestFindPrefersAnAliasToANumberedEmail(t *testing.T) {
	s := open(t)
	if err := s.SaveAccounts([]Account{
		{Slot: 1, Key: AccountKey{"a", "1"}, Email: "me@x.com"},
		{Slot: 2, Key: AccountKey{"a", "2"}, Email: "me@x.com"},
		{Slot: 3, Key: AccountKey{"b", "1"}, Email: "b@x.com", Alias: "me@x.com #2"},
	}); err != nil {
		t.Fatal(err)
	}
	for q, slot := range map[string]int{"me@x.com #1": 1, "me@x.com #2": 3} {
		if a, err := s.Find(q); err != nil || a.Slot != slot {
			t.Errorf("Find(%q) = %d, %v; want %d", q, a.Slot, err, slot)
		}
	}
}

func TestFindRefusesToGuess(t *testing.T) {
	s := open(t)
	if err := s.SaveAccounts([]Account{
		{Slot: 1, Key: AccountKey{"a", "1"}, Email: "me@x.com"},
		{Slot: 2, Key: AccountKey{"a", "2"}, Email: "me@x.com", Alias: "team"},
		{Slot: 3, Key: AccountKey{"b", "1"}, Email: "jane@x.com"},
		{Slot: 4, Key: AccountKey{"c", "1"}, Email: "jane@y.com", Alias: "me"},
		{Slot: 5, Key: AccountKey{"d", "1"}, Email: "bob@y.com"},
		{Slot: 6, Key: AccountKey{"e", "1"}, Email: "jane@z.com"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"me@x.com", "ME@x.com", "jane"} {
		if a, err := s.Find(q); err == nil || !strings.Contains(err.Error(), " or ") {
			t.Errorf("Find(%q) = %+v, %v", q, a, err)
		}
	}
	for q, slot := range map[string]int{"1": 1, "team": 2, "me": 4, "jane@x.com": 3, "Bob": 5} {
		if a, err := s.Find(q); err != nil || a.Slot != slot {
			t.Errorf("Find(%q) = %+v, %v", q, a, err)
		}
	}
}

func TestLockExcludes(t *testing.T) {
	s := open(t)
	unlock, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		u, err := s.Lock()
		if err != nil {
			t.Error(err)
			return
		}
		close(got)
		u()
	}()
	select {
	case <-got:
		t.Fatal("second lock acquired while first held")
	case <-time.After(150 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("second lock never acquired")
	}
}

func TestHomeIs0700(t *testing.T) {
	s := open(t)
	fi, err := os.Stat(s.dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", fi, err)
	}
	if err := s.SaveState(State{}); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Stat(s.dir + "/state.json")
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("file perm %v", fi.Mode().Perm())
	}
}

func TestFindEmptyQueryErrors(t *testing.T) {
	s := open(t)
	if err := s.SaveAccounts([]Account{{Slot: 1, Key: AccountKey{"a", "o"}}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "  ", "\t"} {
		if _, err := s.Find(q); err == nil {
			t.Fatalf("Find(%q) should error", q)
		}
	}
}

func TestFindSlotBeatsNumericAlias(t *testing.T) {
	s := open(t)
	if err := s.SaveAccounts([]Account{
		{Slot: 1, Key: AccountKey{"a", "o"}, Alias: "2"},
		{Slot: 2, Key: AccountKey{"b", "o"}, Alias: "x"},
	}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Find("2")
	if err != nil || a.Slot != 2 {
		t.Fatalf("got %+v, %v", a, err)
	}
}

func TestUnlockTwiceIsSafe(t *testing.T) {
	s := open(t)
	u1, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	u1()
	u2, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	u1() // must not release u2's lock
	got := make(chan struct{})
	go func() {
		u, _ := s.Lock()
		close(got)
		u()
	}()
	select {
	case <-got:
		t.Fatal("stale unlock released a newer lock")
	case <-time.After(150 * time.Millisecond):
	}
	u2()
	<-got
}

// Whatever baton shows for an account works in its commands: the short name although an account with an alias has
// the same one, and "<email> #<number>".
func TestFindTakesTheNamesBatonShows(t *testing.T) {
	s := open(t)
	if err := s.SaveAccounts([]Account{
		{Slot: 1, Key: AccountKey{"a", "1"}, Email: "jane@a.com", Alias: "home"},
		{Slot: 2, Key: AccountKey{"b", "1"}, Email: "jane@b.com"},
		{Slot: 3, Key: AccountKey{"c", "1"}, Email: "two@x.com"},
		{Slot: 4, Key: AccountKey{"c", "2"}, Email: "two@x.com"},
	}); err != nil {
		t.Fatal(err)
	}
	for q, slot := range map[string]int{"jane": 2, "two@x.com #3": 3, "Two@x.com #4": 4} {
		if a, err := s.Find(q); err != nil || a.Slot != slot {
			t.Errorf("Find(%q) = %+v, %v", q, a, err)
		}
	}
	for _, q := range []string{"two@x.com #1", "two@x.com", "two"} {
		if a, err := s.Find(q); err == nil {
			t.Errorf("Find(%q) = %+v", q, a)
		}
	}
}
