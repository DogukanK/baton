package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

func TestNamesTellAccountsApart(t *testing.T) {
	key := func(a, o string) state.AccountKey { return state.AccountKey{AccountUUID: a, OrgUUID: o} }
	accts := []state.Account{
		{Slot: 1, Key: key("a", "1"), Email: "jane@gmail.com"},
		{Slot: 2, Key: key("b", "1"), Email: "Jane@work.com"},
		{Slot: 3, Key: key("c", "1"), Email: "bob@x.com"},
		{Slot: 4, Key: key("d", "1"), Email: "main@x.com"},
		{Slot: 5, Key: key("e", "1"), Email: "z@x.com", Alias: "main"},
		{Slot: 6, Key: key("f", "1"), Email: "two@x.com"},
		{Slot: 7, Key: key("f", "2"), Email: "two@x.com"},
	}
	got := names(accts)
	for i, want := range []string{"jane@gmail.com", "Jane@work.com", "bob", "main@x.com", "main", "two@x.com #6", "two@x.com #7"} {
		if n := got[accts[i].Key]; n != want {
			t.Errorf("account %d is shown as %q, want %q", i+1, n, want)
		}
	}
}

// The menu, the status line and notifications use the same names; rows with one email in two organizations show which.
func TestListNamesAndOrganizations(t *testing.T) {
	e := newSwitchEnv(t)
	e.a.Store.SaveAccounts([]state.Account{
		{Slot: 1, Key: keyA, Email: "jane@gmail.com", OrgName: "Home"},
		{Slot: 2, Key: keyB, Email: "jane@work.com", OrgName: "Work"},
	})
	rows, err := e.a.List()
	if err != nil {
		t.Fatal(err)
	}
	if got := MenuTitle(rows, "account"); got != "jane@gmail.com 100%" {
		t.Errorf("title = %q", got)
	}
	if got := e.a.displayName(keyB); got != "jane@work.com" {
		t.Errorf("displayName = %q", got)
	}
	if got := FormatRow(rows[1], time.Now()); got != "  2  jane@work.com" {
		t.Errorf("row = %q", got)
	}
	e.a.Store.SaveAccounts([]state.Account{
		{Slot: 1, Key: keyA, Email: "jane@x.com", OrgName: "Home"},
		{Slot: 2, Key: keyB, Email: "jane@x.com", OrgName: "Work"},
	})
	rows, _ = e.a.List()
	if got := FormatRow(rows[1], time.Now()); got != "  2  jane@x.com (Work)" {
		t.Errorf("row = %q", got)
	}
	if err := e.a.Remove("jane@x.com"); err == nil || !strings.Contains(err.Error(), "1 or 2") {
		t.Errorf("remove by a shared email: %v", err)
	}
	if accts, _ := e.a.Store.Accounts(); len(accts) != 2 {
		t.Error("an account was removed")
	}
}

// Only a Desktop signed in to another account is a reason to sign in again.
func TestAddedText(t *testing.T) {
	const again = "Claude Desktop is on another account"
	for name, c := range map[string]struct {
		desktop func(e *switchEnv)
		want    bool
	}{
		"another account": {func(e *switchEnv) { e.desktopLogin(t, acctB) }, true},
		"same account":    {func(e *switchEnv) { e.desktopLogin(t, acctA) }, false},
		"signed out": {func(*switchEnv) { // Desktop still remembers who was signed in last
			os.WriteFile(filepath.Join(paths.DesktopDir(), "config.json"), []byte(`{"lastKnownAccountUuid":"`+acctB+`"}`), 0o600)
		}, false},
		"no Desktop": {func(e *switchEnv) { os.RemoveAll(paths.DesktopDir()) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSwitchEnv(t)
			c.desktop(e)
			x := e.account(t, keyA)
			x.HasDesktop = false
			text := e.a.AddedText(x)
			if strings.Contains(text, again) != c.want || !strings.HasPrefix(text, "Added work for Claude Code.") {
				t.Errorf("text = %q", text)
			}
		})
	}
}
