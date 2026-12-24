// Package state is baton's on-disk store under ~/.baton (accounts, state, usage, settings).
package state

import (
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
	ActiveCode            *AccountKey `json:"activeCode,omitempty"`
	Switching             *Switching  `json:"switching,omitempty"` // still there later: baton died mid-switch, or a switch that failed half-way
	ActiveDesktop         *AccountKey `json:"activeDesktop,omitempty"`
	PendingDesktop        *AccountKey `json:"pendingDesktop,omitempty"`
	PendingReason         string      `json:"pendingReason,omitempty"`
	PendingSince          time.Time   `json:"pendingSince"`                  // since when Desktop is meant to leave its account, whichever way
	PostponedUntil        time.Time   `json:"postponedUntil"`                // the user postponed the pending Desktop switch until then
	PendingManual         bool        `json:"pendingManual,omitempty"`       // the user asked for the pending switch: Desktop needn't wait for its account to run out
	NoticeSince           time.Time   `json:"noticeSince"`                   // when the user was told Desktop would restart: the notice runs from here
	RelaunchDesktop       bool        `json:"relaunchDesktop,omitempty"`     // baton quit Desktop for a switch and owes it a relaunch
	DesktopHalfRestored   bool        `json:"desktopHalfRestored,omitempty"` // a restore of Desktop's login began and didn't finish: never start Desktop on it
	LoginCheck            *LoginCheck `json:"loginCheck,omitempty"`
	LastSwitch            time.Time   `json:"lastSwitch"`
	DesktopBackoffUntil   time.Time   `json:"desktopBackoffUntil"`
	QuitUnfinished        bool        `json:"quitUnfinished,omitempty"` // baton gave up waiting for Desktop to quit: that backoff ends once it has
	AutoSwitch            bool        `json:"autoSwitch"`
	NotifiedAllExhausted  bool        `json:"notifiedAllExhausted"`
	DesktopDisabled       bool        `json:"desktopDisabled"`
	DesktopDisabledReason string      `json:"desktopDisabledReason,omitempty"`
	WarnedAccount         *AccountKey `json:"warnedAccount,omitempty"`       // the active account baton last warned was nearly full
	WarnedUntil           time.Time   `json:"warnedUntil"`                   // until that warning's window resets
	UpdateCheckedAt       time.Time   `json:"updateCheckedAt"`               // last check for a baton update
	UpdateVersion         string      `json:"updateVersion,omitempty"`       // newer release that check found, like "1.2.3"
	UpdateNotes           string      `json:"updateNotes,omitempty"`         // one line about UpdateVersion: its release name or first note
	UpdateFailedVersion   string      `json:"updateFailedVersion,omitempty"` // a version auto-update failed to install: told once, retried daily
	UpdateFailedAt        time.Time   `json:"updateFailedAt"`                // when auto-update last failed to install UpdateFailedVersion
	SessionsKept          bool        `json:"sessionsKept,omitempty"`        // baton turned Claude Code's account question off: undone by uninstall
	SessionsAsked         bool        `json:"sessionsAsked,omitempty"`       // the user chose whether open sessions go on after a switch: don't ask again
	RanVersion            string      `json:"ranVersion,omitempty"`          // the version the daemon last started as, to tell the user it was updated
	// Resumed: Claude Code session id -> the LastSwitch `baton hook --resume` woke it for, so it wakes once per switch
	Resumed map[string]time.Time `json:"resumed,omitempty"`
	// WentOn: a chat in Desktop's Code tab -> the limit's stop after which baton had it go on, so it does once per stop
	WentOn map[string]time.Time `json:"wentOn,omitempty"`
}

type Settings struct {
	ThresholdPct, HysteresisPct    float64
	Cooldown, PollEvery, InputIdle time.Duration
	Strategy                       string
	ChatHandoff                    bool // off by default: it reads claude.ai's undocumented API
	AutoContinue                   bool // opt-in, off by default: `baton hook --resume` wakes a session stopped by a limit after a switch
	AutoUpdate                     bool // off by default: the daemon installs a new release by itself
	KeepSessions                   bool // off until the user says yes: Claude Code doesn't stop open sessions after a switch to ask about the account
}

// DesktopSignedOut reports whether the last switch brought Desktop up at its login page for the account with this uuid,
// and nobody has signed in there since.
func (st State) DesktopSignedOut(uuid string) bool {
	return st.LoginCheck != nil && st.LoginCheck.SignedOut && st.LoginCheck.To.AccountUUID == uuid
}

// ClearPending drops the pending Desktop switch and everything that times it.
func (st *State) ClearPending() {
	st.PendingDesktop, st.PendingReason, st.PendingSince, st.PostponedUntil, st.PendingManual = nil, "", time.Time{}, time.Time{}, false
	st.NoticeSince, st.QuitUnfinished = time.Time{}, false
}

// settingsFile stores durations as readable strings like "5m0s".
type settingsFile struct {
	ThresholdPct  float64 `json:"thresholdPct"`
	HysteresisPct float64 `json:"hysteresisPct"`
	Cooldown      string  `json:"cooldown"`
	PollEvery     string  `json:"pollEvery"`
	InputIdle     string  `json:"inputIdle"`
	Strategy      string  `json:"strategy"`
	ChatHandoff   bool    `json:"chatHandoff"`
	AutoContinue  bool    `json:"autoContinue"`
	AutoUpdate    bool    `json:"autoUpdate"`
	KeepSessions  bool    `json:"keepSessions"`
}

func defaultSettings() Settings {
	return Settings{95, 10, 5 * time.Minute, 60 * time.Second, 60 * time.Second, "best", false, false, false, false}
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

func (s *Store) Settings() (Settings, error) {
	d := defaultSettings()
	f := settingsFile{d.ThresholdPct, d.HysteresisPct, d.Cooldown.String(), d.PollEvery.String(), d.InputIdle.String(), d.Strategy, d.ChatHandoff, d.AutoContinue, d.AutoUpdate, d.KeepSessions}
	if err := s.load("settings.json", &f); err != nil {
		return d, err
	}
	out := Settings{ThresholdPct: f.ThresholdPct, HysteresisPct: f.HysteresisPct, Strategy: f.Strategy, ChatHandoff: f.ChatHandoff, AutoContinue: f.AutoContinue, AutoUpdate: f.AutoUpdate, KeepSessions: f.KeepSessions}
	for _, p := range []struct {
		src string
		dst *time.Duration
	}{{f.Cooldown, &out.Cooldown}, {f.PollEvery, &out.PollEvery}, {f.InputIdle, &out.InputIdle}} {
		v, err := time.ParseDuration(p.src)
		if err != nil {
			return d, fmt.Errorf("settings.json: %w", err)
		}
		*p.dst = v
	}
	return out, nil
}

func (s *Store) SaveSettings(v Settings) error {
	return s.save("settings.json", settingsFile{v.ThresholdPct, v.HysteresisPct,
		v.Cooldown.String(), v.PollEvery.String(), v.InputIdle.String(), v.Strategy, v.ChatHandoff, v.AutoContinue, v.AutoUpdate, v.KeepSessions})
}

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
