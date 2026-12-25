package app

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/state"
)

// What can be done with an account in the Settings window. A RowItem's Name is one of these and the account's key.
const (
	ActRename   = "rename account"
	ActMoveUp   = "move account up"
	ActMoveDown = "move account down"
	ActLeaveOut = "leave out account"
	ActUse      = "use account"
	ActSignIn   = "sign in"
	ActRemove   = "remove account"
)

// accountAct is the Name of a RowItem that does act with account k.
func accountAct(act string, k state.AccountKey) string {
	key, _ := k.MarshalText() // never fails
	return act + " " + string(key)
}

// CutAccountAct is what name does, and with which account. ok is false when it isn't about an account.
func CutAccountAct(name string) (act string, k state.AccountKey, ok bool) {
	i := strings.LastIndex(name, " ")
	if i < 0 || k.UnmarshalText([]byte(name[i+1:])) != nil {
		return "", state.AccountKey{}, false
	}
	return name[:i], k, true
}

// AccountAct does act with account k; value is what the user typed. It is for all of them but ActSignIn, which needs a
// Terminal window.
func (a *App) AccountAct(act string, k state.AccountKey, value string) error {
	switch act {
	case ActRename:
		return a.SetAliasKey(k, value)
	case ActMoveUp:
		return a.moveAccount(k, -1)
	case ActMoveDown:
		return a.moveAccount(k, 1)
	case ActLeaveOut, ActUse:
		return a.SetDisabledKey(k, act == ActLeaveOut)
	case ActRemove:
		return a.RemoveKey(k)
	}
	return fmt.Errorf("baton can't do %q with an account", act)
}

// accountRows are the Accounts tab: a line for each account with a menu of what can be done with it.
func accountRows(rows []Row, st state.State, now time.Time) []SettingsRow {
	var out []SettingsRow
	for i, r := range rows {
		on := "" // which of the two is on it
		code, desk := r.Active, st.ActiveDesktop != nil && *st.ActiveDesktop == r.Key
		switch {
		case code && desk:
			on = " · Claude Code and Desktop are on it"
		case code:
			on = " · Claude Code is on it"
		case desk:
			on = " · Claude Desktop is on it"
		}
		email := r.Email
		if r.showOrg && r.OrgName != "" {
			email += " (" + r.OrgName + ")"
		}
		usage := strings.Join(slices.DeleteFunc([]string{usageLabel(r, now), strings.Join(flags(r), " · ")}, func(s string) bool { return s == "" }), " · ")
		if usage == "" {
			usage = "No usage read yet"
		}
		toggle := RowItem{Name: accountAct(ActLeaveOut, r.Key), Label: "Leave Out of Auto-Switch"}
		if r.Disabled {
			toggle = RowItem{Name: accountAct(ActUse, r.Key), Label: "Use for Auto-Switch"}
		}
		name := RowName(r)
		out = append(out, SettingsRow{Name: accountAct("account", r.Key), Label: name, Help: email + on + "\n" + usage, Kind: RowMenu, Button: "Edit", Items: []RowItem{
			{Name: accountAct(ActRename, r.Key), Label: "Rename…", Ask: "Rename " + name, Help: "Leave it empty to show the part of the email before the @.", Type: true, Value: r.Alias, Button: "Save"},
			toggle,
			{},
			{Name: accountAct(ActMoveUp, r.Key), Label: "Move Up", Off: i == 0},
			{Name: accountAct(ActMoveDown, r.Key), Label: "Move Down", Off: i == len(rows)-1},
			{},
			{Name: accountAct(ActSignIn, r.Key), Label: "Sign In Again"},
			{Name: accountAct(ActRemove, r.Key), Label: "Remove…", Off: code || desk, Ask: "Remove " + name + " from baton?", Help: "baton forgets its saved login. To use it again you have to sign in.", Button: "Remove"},
		}})
	}
	return out
}

// moveAccount moves k up or down by as many places as by says. The numbers go along: see SetOrder.
func (a *App) moveAccount(k state.AccountKey, by int) error {
	return a.reorder(func(accts []state.Account) error {
		i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == k })
		if i < 0 {
			return errNotSaved
		}
		if to := i + by; to >= 0 && to < len(accts) {
			accts[i], accts[to] = accts[to], accts[i]
		}
		return nil
	})
}

var errNotSaved = errors.New("that account isn't saved in baton anymore.")

// checkAlias says what is wrong with alias as the name of the account with key k, or nil.
func checkAlias(k state.AccountKey, all []state.Account, alias string) error {
	if _, err := strconv.Atoi(alias); err == nil {
		return errors.New("an alias can't be a number, it would clash with slot numbers")
	}
	for _, o := range all {
		// "<email> #<number>" is baton's own name for an account whose email is shared
		name, _, _ := strings.Cut(alias, " #")
		if alias != "" && o.Key != k && (o.Alias == alias || strings.EqualFold(o.Email, alias) || strings.EqualFold(o.Email, name)) {
			return peopleErr{fmt.Sprintf("alias %q is already in use", alias), "that alias is already in use"} // it may be an email
		}
	}
	return nil
}

// CheckTyped tells people what is wrong with a value they typed in the Settings window for the row or item called name, or "".
func (a *App) CheckTyped(name, value string) string {
	var err error
	if act, k, ok := CutAccountAct(name); ok && act == ActRename {
		var all []state.Account
		if all, err = a.Store.Accounts(); err == nil {
			err = checkAlias(k, all, strings.TrimSpace(value))
		}
	} else {
		var x state.Setting
		if x, err = FindSetting(name); err == nil {
			err = x.Set(new(state.Config), value)
		}
	}
	if err != nil {
		return sentence(strings.TrimSuffix(err.Error(), "."))
	}
	return ""
}
