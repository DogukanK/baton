// Package state is baton's on-disk store under ~/.baton (accounts, state, usage, settings).
package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
)

// AccountKey identifies an account: (accountUuid, orgUuid). Serializes as "<account>:<org>".
type AccountKey struct{ AccountUUID, OrgUUID string }

func (k AccountKey) MarshalText() ([]byte, error) {
	return []byte(k.AccountUUID + ":" + k.OrgUUID), nil
}

func (k *AccountKey) UnmarshalText(b []byte) error {
	a, o, ok := strings.Cut(string(b), ":")
	if !ok {
		return fmt.Errorf("bad account key %q", b)
	}
	k.AccountUUID, k.OrgUUID = a, o
	return nil
}

type Account struct {
	Slot            int            `json:"slot"`
	Key             AccountKey     `json:"key"`
	Email           string         `json:"email"`
	OrgName         string         `json:"orgName"`
	Alias           string         `json:"alias"`
	Disabled        bool           `json:"disabled"`
	HasCode         bool           `json:"hasCode"`
	HasDesktop      bool           `json:"hasDesktop"`
	Unhealthy       bool           `json:"unhealthy"`
	RefreshFailures int            `json:"refreshFailures"`
	OAuthAccount    map[string]any `json:"oauthAccount,omitempty"` // ids/emails/names from ~/.claude.json, never tokens
}

type Window struct {
	Pct      float64   `json:"pct"`
	ResetsAt time.Time `json:"resetsAt"`
}

// Model is a weekly limit of one model, named as Claude shows it.
type Model struct {
	Name string `json:"name"`
	Window
}

type Usage struct {
	FiveHour *Window `json:"fiveHour,omitempty"`
	SevenDay *Window `json:"sevenDay,omitempty"`
	Models   []Model `json:"models,omitempty"` // weekly limits that count one model only
	// The answer had this window without its number: the last known one still counts. Never saved
	FiveHourUnknown bool      `json:"-"`
	SevenDayUnknown bool      `json:"-"`
	Limited         bool      `json:"limited"`
	FetchedAt       time.Time `json:"fetchedAt"`
	HitUntil        time.Time `json:"hitUntil,omitempty"` // Claude Code reported a limit: full until then, whatever readings say
	HitModel        string    `json:"hitModel,omitempty"` // that limit was only this model's, named as in Models. Kept until it resets
	Err             string    `json:"err,omitempty"`
	// ReadFailed: Err came from the usage request itself (429, 5xx, offline) while the saved login worked, so the
	// last numbers are only old, not untrustworthy
	ReadFailed bool `json:"readFailed,omitempty"`
}

// Switching is the Claude Code switch being made: saved before it starts, dropped with the save after it.
type Switching struct {
	To   AccountKey `json:"to"`
	At   time.Time  `json:"at"`
	Auto bool       `json:"auto,omitempty"`
}

// Stay is an account the user went back to after auto-switch had left it: they want to use it up.
type Stay struct {
	On    AccountKey `json:"on"`
	Until time.Time  `json:"until"` // its limits reset then
}

// StoppedSession is a Claude Code session that a limit stopped, as noted by its `baton hook --resume`.
type StoppedSession struct {
	Hook  int       `json:"hook,omitempty"` // the process of that hook, which wakes the session after a switch; 0 once it has ended
	Since time.Time `json:"since"`
	Asks  bool      `json:"asks,omitempty"`  // Claude Code asks the user something before the session goes on
	Model string    `json:"model,omitempty"` // the one model whose limit it was; "" for one of the whole account
}

// LoginCheck waits to hear from Desktop's log whether the login a switch gave Desktop works.
type LoginCheck struct {
	To        AccountKey `json:"to"`
	At        time.Time  `json:"at"`                  // when the switch was done
	LogFrom   int64      `json:"logFrom"`             // the log ended here then
	SignedOut bool       `json:"signedOut,omitempty"` // it doesn't: Desktop came up at its login page
	// Chats are the ones a limit stopped that go on once Desktop has come up, each with when it was stopped
	Chats   map[string]time.Time `json:"chats,omitempty"`
	ChatsAt time.Time            `json:"chatsAt"` // when baton last entered them in Desktop's list
}

type State struct {
	ActiveCode            *AccountKey               `json:"activeCode,omitempty"`
	Switching             *Switching                `json:"switching,omitempty"` // still there later: baton died mid-switch, or a switch that failed half-way
	Stay                  *Stay                     `json:"stay,omitempty"`
	ActiveDesktop         *AccountKey               `json:"activeDesktop,omitempty"`
	PendingDesktop        *AccountKey               `json:"pendingDesktop,omitempty"`
	PendingReason         string                    `json:"pendingReason,omitempty"`
	PendingSince          time.Time                 `json:"pendingSince"`                  // since when Desktop is meant to leave its account, whichever way
	PostponedUntil        time.Time                 `json:"postponedUntil"`                // the user postponed the pending Desktop switch until then
	PendingManual         bool                      `json:"pendingManual,omitempty"`       // the user asked for the pending switch: Desktop needn't wait for its account to run out
	PendingAsked          bool                      `json:"pendingAsked,omitempty"`        // they asked for it now (Switch Desktop now): it goes on whatever the desktop setting is
	NoticeSince           time.Time                 `json:"noticeSince"`                   // when the user was told Desktop would restart: the notice runs from here
	NoticeAsks            bool                      `json:"noticeAsks,omitempty"`          // that was a question, which says nothing about when
	EarlyTold             int                       `json:"earlyTold,omitempty"`           // how often they were told of a restart at a quiet moment that then passed
	EarlyRefused          bool                      `json:"earlyRefused,omitempty"`        // Desktop wouldn't quit at such a moment: this switch waits until its account is full
	RelaunchDesktop       bool                      `json:"relaunchDesktop,omitempty"`     // baton quit Desktop for a switch and owes it a relaunch
	DesktopHalfRestored   bool                      `json:"desktopHalfRestored,omitempty"` // a restore of Desktop's login began and didn't finish: never start Desktop on it
	LoginCheck            *LoginCheck               `json:"loginCheck,omitempty"`
	LastSwitch            time.Time                 `json:"lastSwitch"`
	StoppedSessions       map[string]StoppedSession `json:"stoppedSessions,omitempty"` // of Claude Code, by id
	DesktopBackoffUntil   time.Time                 `json:"desktopBackoffUntil"`
	QuitUnfinished        bool                      `json:"quitUnfinished,omitempty"` // baton gave up waiting for that: Desktop may still quit until DesktopBackoffUntil, which ends once it has
	AutoSwitch            bool                      `json:"autoSwitch"`
	AutoSwitchChosen      bool                      `json:"autoSwitchChosen,omitempty"` // by the user: adding the first account doesn't turn it on
	NotifiedAllExhausted  bool                      `json:"notifiedAllExhausted"`
	DesktopDisabled       bool                      `json:"desktopDisabled"`
	DesktopDisabledReason string                    `json:"desktopDisabledReason,omitempty"`
	WarnedAccount         *AccountKey               `json:"warnedAccount,omitempty"`       // the active account baton last warned was nearly full
	UpdateCheckedAt       time.Time                 `json:"updateCheckedAt"`               // last check for a baton update
	UpdateCheckFailed     bool                      `json:"updateCheckFailed,omitempty"`   // that one got no answer
	UpdateVersion         string                    `json:"updateVersion,omitempty"`       // newer release that check found, like "1.2.3"
	UpdateNotes           string                    `json:"updateNotes,omitempty"`         // one line about UpdateVersion: its release name or first note
	UpdateFailedVersion   string                    `json:"updateFailedVersion,omitempty"` // a version auto-update failed to install: told once, retried daily
	UpdateFailedAt        time.Time                 `json:"updateFailedAt"`                // when auto-update last failed to install UpdateFailedVersion
	SessionsKept          bool                      `json:"sessionsKept,omitempty"`        // baton turned Claude Code's account question off: undone by uninstall
	SessionsAsked         bool                      `json:"sessionsAsked,omitempty"`       // the user chose whether open sessions go on after a switch: don't ask again
	RanVersion            string                    `json:"ranVersion,omitempty"`          // the version the daemon last started as, to tell the user it was updated
	// Warned: a limit of WarnedAccount, by its name in engine.Window -> when the window ends that the user was warned of
	Warned map[string]time.Time `json:"warned,omitempty"`
	// Resumed: Claude Code session id -> the LastSwitch `baton hook --resume` woke it for, so it wakes once per switch
	Resumed map[string]time.Time `json:"resumed,omitempty"`
	// WentOn: a chat in Desktop's Code tab -> the limit's stop after which baton had it go on, so it does once per stop
	WentOn map[string]time.Time `json:"wentOn,omitempty"`
}

// DesktopSignedOut reports whether the last switch brought Desktop up at its login page for the account with this uuid,
// and nobody has signed in there since.
func (st State) DesktopSignedOut(uuid string) bool {
	return st.LoginCheck != nil && st.LoginCheck.SignedOut && st.LoginCheck.To.AccountUUID == uuid
}

// WantNow marks the pending Desktop switch as one the user wants now: it waits for no limit, no yes and no postponement.
func (st *State) WantNow() {
	st.PendingManual, st.PendingAsked, st.NoticeAsks, st.PostponedUntil = true, true, false, time.Time{}
}

// ClearPending drops the pending Desktop switch and everything that times it.
func (st *State) ClearPending() {
	st.PendingDesktop, st.PendingReason, st.PendingSince, st.PostponedUntil, st.PendingManual = nil, "", time.Time{}, time.Time{}, false
	st.PendingAsked, st.NoticeSince, st.NoticeAsks, st.EarlyTold, st.EarlyRefused = false, time.Time{}, false, 0, false
}

type Store struct {
	dir string
	mu  sync.Mutex // held with state.lock: a flock alone doesn't synchronise this process's goroutines in Go's eyes
}

// Open creates the baton home (0700) if needed.
func Open() (*Store, error) {
	dir := paths.Home()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// load reads name into v; a missing file leaves v untouched.
func (s *Store) load(name string, v any) error {
	b, err := os.ReadFile(filepath.Join(s.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		if at := (*json.SyntaxError)(nil); errors.As(err, &at) { // settings.json may be edited by hand
			return fmt.Errorf("%s: line %d: %w", name, 1+bytes.Count(b[:max(0, at.Offset-1)], []byte("\n")), err)
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (s *Store) save(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(s.dir, name), b, 0o600)
}

func (s *Store) Accounts() (a []Account, err error) { err = s.load("accounts.json", &a); return }
func (s *Store) SaveAccounts(a []Account) error     { return s.save("accounts.json", a) }

func (s *Store) State() (st State, err error) { err = s.load("state.json", &st); return }
func (s *Store) SaveState(st State) error     { return s.save("state.json", st) }

func (s *Store) Usage() (u map[AccountKey]Usage, err error) {
	err = s.load("usage.json", &u)
	if u == nil {
		u = map[AccountKey]Usage{}
	}
	return
}
func (s *Store) SaveUsage(u map[AccountKey]Usage) error { return s.save("usage.json", u) }

// Find matches in five passes: slot number, then email (case-insensitive), then alias (exact), then "<email> #<number>", then the part of the
// email before the @ of an account without an alias, which is how baton shows it. An email or a part of it that fits
// several accounts is an error, so nothing happens to the wrong one. "<email> #<number>" is baton's name for an account
// whose email is shared.
func (s *Store) Find(query string) (Account, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return Account{}, errors.New("empty account query")
	}
	accts, err := s.Accounts()
	if err != nil {
		return Account{}, err
	}
	if n, err := strconv.Atoi(query); err == nil {
		for _, a := range accts {
			if a.Slot == n {
				return a, nil
			}
		}
	}
	only := func(match func(a Account) bool) (found Account, ok bool, err error) {
		var slots []string
		for _, a := range accts {
			if match(a) {
				found, slots = a, append(slots, strconv.Itoa(a.Slot))
			}
		}
		if len(slots) > 1 {
			return Account{}, false, fmt.Errorf("%q fits %d accounts. Use the account's number instead: %s. Run baton list to see which is which.",
				query, len(slots), strings.Join(slots, " or "))
		}
		return found, len(slots) == 1, nil
	}
	if a, ok, err := only(func(a Account) bool { return strings.EqualFold(a.Email, query) }); ok || err != nil {
		return a, err
	}
	for _, a := range accts {
		if a.Alias == query {
			return a, nil
		}
	}
	for _, a := range accts {
		if a.Email != "" && strings.EqualFold(a.Email+" #"+strconv.Itoa(a.Slot), query) {
			return a, nil
		}
	}
	if a, ok, err := only(func(a Account) bool {
		name, _, _ := strings.Cut(a.Email, "@")
		return a.Alias == "" && strings.EqualFold(name, query)
	}); ok || err != nil {
		return a, err
	}
	return Account{}, fmt.Errorf("no account matches %q", query)
}
