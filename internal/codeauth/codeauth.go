// Package codeauth swaps Claude Code's Keychain credential and ~/.claude.json identity between accounts.
package codeauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// codeServices: normal installs first, then managed installs.
var codeServices = []string{"Claude Code-credentials", "Claude Code"}

const batonService = "baton"

// lockWait exceeds lockStale so a lock left by a dead process is always broken rather than timing out.
var lockWait = lockStale + 15*time.Second

var ErrForeignLogin = errors.New("Claude Code is logged in to a different account")

type Live struct {
	Key   state.AccountKey
	Email string
	Creds oauth.Creds
	// OAuthAccount is ~/.claude.json's object, from the same read as Key: ids, emails and names, no tokens
	OAuthAccount map[string]any
}

func macUser() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// readBlob returns Claude Code's credential blob, top-level keys kept as raw bytes, and the service it came from.
func readBlob(kc keychain.Keychain) (service string, raw []byte, blob map[string]json.RawMessage, err error) {
	return readBlobOf(kc, codeServices)
}

func readBlobOf(kc keychain.Keychain, services []string) (service string, raw []byte, blob map[string]json.RawMessage, err error) {
	for _, s := range services {
		raw, err = kc.Get(s, macUser())
		if errors.Is(err, keychain.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", nil, nil, err
		}
		if err = json.Unmarshal(raw, &blob); err != nil {
			if !strings.Contains(s, "-credentials") { // a Console API key is stored raw under this name: no subscription login
				continue
			}
			return "", nil, nil, errors.New("Claude Code credential is not valid JSON")
		}
		return s, raw, blob, nil
	}
	return "", nil, nil, fmt.Errorf("Claude Code credential: %w", keychain.ErrNotFound)
}

func credsFromRaw(b []byte) (oauth.Creds, error) {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return oauth.Creds{}, errors.New("claudeAiOauth is not a JSON object")
	}
	c := oauth.Creds{Raw: m}
	c.AccessToken, _ = m["accessToken"].(string)
	c.RefreshToken, _ = m["refreshToken"].(string)
	exp, _ := m["expiresAt"].(float64)
	c.ExpiresAt = int64(exp)
	if c.RefreshToken == "" {
		return oauth.Creds{}, errors.New("claudeAiOauth has no refreshToken")
	}
	return c, nil
}

// rawOf is the claudeAiOauth object for c: Raw with the token fields brought in line.
func rawOf(c oauth.Creds) ([]byte, error) {
	m := maps.Clone(c.Raw)
	if m == nil {
		m = map[string]any{}
	}
	m["accessToken"], m["refreshToken"], m["expiresAt"] = c.AccessToken, c.RefreshToken, c.ExpiresAt
	return encode(m, false)
}

func readClaudeJSON() (map[string]json.RawMessage, os.FileMode, error) {
	p := paths.ClaudeJSON()
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, 0, err
	}
	fi, err := os.Stat(p)
	if err != nil {
		return nil, 0, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, 0, fmt.Errorf("%s is not valid JSON", p)
	}
	return m, fi.Mode().Perm(), nil
}

// encode writes JSON without HTML escaping, so untouched raw values keep their bytes.
func encode(v any, indent bool) ([]byte, error) {
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if indent {
		e.SetIndent("", "  ")
	}
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func ids(m map[string]any) (state.AccountKey, string) {
	a, _ := m["accountUuid"].(string)
	o, _ := m["organizationUuid"].(string)
	e, _ := m["emailAddress"].(string)
	return state.AccountKey{AccountUUID: a, OrgUUID: o}, e
}

// savedKeys lists the accounts in baton's accounts.json. It only reads: doctor calls this without a baton home.
func savedKeys() ([]state.AccountKey, error) {
	b, err := os.ReadFile(filepath.Join(paths.Home(), "accounts.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var accts []state.Account
	if err := json.Unmarshal(b, &accts); err != nil {
		return nil, fmt.Errorf("accounts.json: %w", err)
	}
	keys := make([]state.AccountKey, len(accts))
	for i, x := range accts {
		keys[i] = x.Key
	}
	return keys, nil
}

// credKey returns the account c itself shows it belongs to: the one it names, else the one baton saved the same
// refresh token for (some Claude Code versions write no ids). config, the account ~/.claude.json names, wins when
// several accounts hold the token. What stays unknown is left empty, e.g. after Claude Code refreshed the token.
func credKey(kc keychain.Keychain, c oauth.Creds, config state.AccountKey) (state.AccountKey, error) {
	named, _ := ids(c.Raw)
	if named.AccountUUID != "" && named.OrgUUID != "" {
		return named, nil
	}
	keys, err := savedKeys()
	if err != nil {
		return state.AccountKey{}, err
	}
	var match []state.AccountKey
	for _, k := range keys {
		if (named.AccountUUID != "" && named.AccountUUID != k.AccountUUID) || (named.OrgUUID != "" && named.OrgUUID != k.OrgUUID) {
			continue
		}
		b, err := kc.Get(batonService, batonAccount(k))
		if err != nil && !errors.Is(err, keychain.ErrNotFound) {
			return state.AccountKey{}, err // can't tell, and a guess could overwrite a saved login
		}
		if saved, perr := credsFromRaw(b); err != nil || perr != nil || saved.RefreshToken != c.RefreshToken {
			continue
		}
		if k == config {
			return k, nil
		}
		match = append(match, k)
	}
	if len(match) == 1 {
		return match[0], nil
	}
	return named, nil
}

// ErrEmptied: the server refused Claude Code's login, and Claude Code emptied it. Nothing in it is worth keeping.
var ErrEmptied = errors.New("Claude Code's login stopped working")

// emptiedLogin reports whether b, a claudeAiOauth, is such a login, and the account it still names.
func emptiedLogin(b []byte) (bool, state.AccountKey) {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m["accessToken"] != "" || m["refreshToken"] != "" {
		return false, state.AccountKey{}
	}
	k, _ := ids(m)
	return true, k
}

// ReadLive returns the account Claude Code is logged in to and its credential; with ErrEmptied only the account,
// zero when the login doesn't name it: then it is the one baton last saw there, as ~/.claude.json can be behind.
// Identity comes from ~/.claude.json; if the credential belongs to another account (credKey), that is
// ErrForeignLogin, because filing those creds under either key could overwrite another account's saved login. The
// returned Live then holds only the creds.
func ReadLive(kc keychain.Keychain) (Live, error) {
	_, _, blob, err := readBlob(kc)
	if err != nil {
		return Live{}, err
	}
	if b := blob["claudeAiOauth"]; len(b) == 0 || string(b) == "null" { // only MCP logins left: logged out
		return Live{}, fmt.Errorf("Claude Code credential has no claudeAiOauth: %w", keychain.ErrNotFound)
	}
	if emptied, whose := emptiedLogin(blob["claudeAiOauth"]); emptied {
		if on, _ := ConfigKey(); whose.AccountUUID != "" && whose.OrgUUID == "" && whose.AccountUUID == on.AccountUUID {
			whose = on
		}
		return Live{Key: whose}, ErrEmptied
	}
	c, err := credsFromRaw(blob["claudeAiOauth"])
	if err != nil {
		return Live{}, err
	}
	cj, _, err := readClaudeJSON()
	if err != nil {
		return Live{}, err
	}
	var acct map[string]any
	json.Unmarshal(cj["oauthAccount"], &acct)
	key, email := ids(acct)
	if key.AccountUUID == "" || key.OrgUUID == "" {
		return Live{}, errors.New("~/.claude.json has no oauthAccount; log in to Claude Code first")
	}
	owner, err := credKey(kc, c, key)
	if err != nil {
		return Live{}, err
	}
	if owner.AccountUUID != "" && owner.AccountUUID != key.AccountUUID {
		return Live{Creds: c}, fmt.Errorf("%w: Keychain credential and ~/.claude.json disagree on the account", ErrForeignLogin)
	}
	if owner.OrgUUID != "" && owner.OrgUUID != key.OrgUUID {
		return Live{Creds: c}, fmt.Errorf("%w: Keychain credential and ~/.claude.json disagree on the organization", ErrForeignLogin)
	}
	return Live{Key: key, Email: email, Creds: c, OAuthAccount: acct}, nil
}

// LoginReadable reports whether Claude Code's Keychain credential can be read and holds a claudeAiOauth object.
func LoginReadable(kc keychain.Keychain) error {
	_, _, blob, err := readBlob(kc)
	if err != nil {
		return err
	}
	if _, ok := blob["claudeAiOauth"]; !ok {
		return errors.New("Claude Code credential has no claudeAiOauth")
	}
	return nil
}

func batonAccount(key state.AccountKey) string { return key.AccountUUID + ":" + key.OrgUUID + ":code" }

// SaveTo stores c as key's claudeAiOauth object in baton's Keychain item.
func SaveTo(kc keychain.Keychain, key state.AccountKey, c oauth.Creds) error {
	b, err := rawOf(c)
	if err != nil {
		return err
	}
	return kc.Set(batonService, batonAccount(key), b)
}

func Load(kc keychain.Keychain, key state.AccountKey) (oauth.Creds, error) {
	b, err := kc.Get(batonService, batonAccount(key))
	if err != nil {
		return oauth.Creds{}, err
	}
	return credsFromRaw(b)
}

// maxLifetime is more than a Claude Code login ever says it has left. A later expiry was written while the Mac's clock
// was ahead, and says nothing about which of two logins is newer.
const maxLifetime = 24 * time.Hour

func misdated(c oauth.Creds) bool { return c.ExpiresAt > time.Now().Add(maxLifetime).UnixMilli() }

// Newer reports whether saved is newer than c, as far as their expiry times tell.
func Newer(saved, c oauth.Creds) bool { return saved.ExpiresAt > c.ExpiresAt && !misdated(saved) }

// Keep files c, a login of key's that turned up outside baton's item. Usually it replaces the saved one. If the saved
// one looks newer that one stays, since Claude Code can put an old login back from its cache. Expiry times can be
// wrong, though, and the refresh token that gets dropped may be the only live one, so when they disagree with the
// order the logins turned up in, the login that isn't saved is kept as a spare (Spares).
func Keep(kc keychain.Keychain, key state.AccountKey, c oauth.Creds) error {
	saved, ok, err := loadSaved(kc, key)
	switch {
	case err != nil:
		return err
	case !ok || !Newer(saved, c):
		return Replace(kc, key, c)
	case saved.RefreshToken == c.RefreshToken:
		return nil
	}
	return addSpare(kc, key, c)
}

// Replace saves c as key's login, and keeps the one it replaces as a spare when that may be the newer one.
func Replace(kc keychain.Keychain, key state.AccountKey, c oauth.Creds) error {
	saved, ok, err := loadSaved(kc, key)
	if err != nil {
		return err
	}
	if ok && saved.RefreshToken != c.RefreshToken && (saved.ExpiresAt > c.ExpiresAt || misdated(c)) {
		if err := addSpare(kc, key, saved); err != nil {
			return err
		}
	}
	return SaveTo(kc, key, c)
}

// loadSaved is Load; ok is false when nothing usable is saved. An error means the Keychain couldn't be read.
func loadSaved(kc keychain.Keychain, key state.AccountKey) (c oauth.Creds, ok bool, err error) {
	b, err := kc.Get(batonService, batonAccount(key))
	if errors.Is(err, keychain.ErrNotFound) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	c, perr := credsFromRaw(b)
	return c, perr == nil, nil
}

func spareAccount(key state.AccountKey) string { return batonAccount(key) + "-spare" }

// Spares returns key's logins that Keep and Replace set aside, oldest first. The next refresh of key finds out which
// login works and calls DropSpares.
func Spares(kc keychain.Keychain, key state.AccountKey) ([]oauth.Creds, error) {
	b, err := kc.Get(batonService, spareAccount(key))
	if errors.Is(err, keychain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var raws []json.RawMessage
	json.Unmarshal(b, &raws) // baton's own item: unreadable means there is nothing to use
	var cs []oauth.Creds
	for _, r := range raws {
		if c, err := credsFromRaw(r); err == nil {
			cs = append(cs, c)
		}
	}
	return cs, nil
}

func addSpare(kc keychain.Keychain, key state.AccountKey, c oauth.Creds) error {
	cs, err := Spares(kc, key)
	if err != nil {
		return err
	}
	cs = append(slices.DeleteFunc(cs, func(x oauth.Creds) bool { return x.RefreshToken == c.RefreshToken }), c)
	raws := make([]json.RawMessage, len(cs))
	for i, x := range cs {
		if raws[i], err = rawOf(x); err != nil {
			return err
		}
	}
	b, err := encode(raws, false)
	if err != nil {
		return err
	}
	return kc.Set(batonService, spareAccount(key), b)
}

// DropSpares deletes key's spare logins, once a login of key's was just shown to work and is saved.
func DropSpares(kc keychain.Keychain, key state.AccountKey) error {
	return ForgetItem(kc, spareAccount(key))
}

// ErrSwapInterrupted: a journal names a swap that died mid-way and the live credential matches and names neither side.
var ErrSwapInterrupted = errors.New("codeauth: interrupted swap needs attention")

// ErrJournalCleanup: the swap finished but its journal could not be removed. Treat the swap as done;
// the leftover journal is cleared by the next Recover.
var ErrJournalCleanup = errors.New("swap done; journal cleanup")

// journal marks the window between the blob write and the ~/.claude.json write. No secrets: ToAccount is ids/emails/names.
type journal struct {
	From      state.AccountKey `json:"from"`
	To        state.AccountKey `json:"to"`
	ToAccount map[string]any   `json:"toAccount"`
	StartedAt time.Time        `json:"startedAt"`
}

func journalPath() string { return filepath.Join(paths.Home(), "swap-journal.json") }

func writeJournal(j journal) error {
	if err := os.MkdirAll(paths.Home(), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(journalPath(), b, 0o600)
}

// HoldSignals stops SIGINT/SIGTERM from terminating the process until the returned func runs, then re-sends
// them so default termination (or the caller's handler) happens. It touches no other Notify registration;
// those still see the signal when it arrives, and again when it is re-sent.
func HoldSignals() (release func()) {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	return func() {
		signal.Stop(ch)
		for {
			select {
			case sig := <-ch:
				syscall.Kill(os.Getpid(), sig.(syscall.Signal))
			default:
				return
			}
		}
	}
}

func lockCredentials() (release func(), err error) {
	home := filepath.Clean(paths.ClaudeHome())
	if real, err := filepath.EvalSymlinks(home); err == nil { // Claude Code locks the resolved path too
		home = real
	}
	var rels []func()
	release = func() {
		for i := len(rels) - 1; i >= 0; i-- {
			rels[i]()
		}
	}
	for _, l := range []string{filepath.Join(home, ".oauth_refresh.lock"), home + ".lock"} {
		r, err := AcquireProperLock(l, lockWait)
		if err != nil {
			release()
			return nil, fmt.Errorf("%s: %w", filepath.Base(l), err)
		}
		rels = append(rels, r)
	}
	return release, nil
}

// Recover finishes or clears a swap that was interrupted between the credential write and the ~/.claude.json write.
func Recover(kc keychain.Keychain) error {
	if _, err := os.Stat(journalPath()); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	release, err := lockCredentials()
	if err != nil {
		return fmt.Errorf("recover: %w", err)
	}
	defer release()
	return recoverLocked(kc)
}

// recoverLocked expects the credential locks held (they are not reentrant).
func recoverLocked(kc keychain.Keychain) error {
	b, err := os.ReadFile(journalPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var j journal
	if err := json.Unmarshal(b, &j); err != nil {
		return fmt.Errorf("%w: unreadable journal", ErrSwapInterrupted)
	}
	_, _, blob, err := readBlob(kc)
	if err != nil {
		return err
	}
	emptied, named := emptiedLogin(blob["claudeAiOauth"])
	if emptied && named != j.To { // nothing was installed
		return os.Remove(journalPath())
	}
	var live oauth.Creds
	if !emptied {
		if live, err = credsFromRaw(blob["claudeAiOauth"]); err != nil {
			return err
		}
		named, _ = ids(live.Raw) // set by Claude Code versions that write the account into the credential
	}
	is := func(k state.AccountKey) bool {
		if named == k { // still true after Claude Code refreshed the token, which then matches no saved one
			return true
		}
		same := func(c oauth.Creds) bool {
			return c.RefreshToken == live.RefreshToken && c.AccessToken == live.AccessToken
		}
		if c, err := Load(kc, k); err == nil && same(c) {
			return true
		}
		spares, err := Spares(kc, k) // Swap saved the live login there if it looked older
		return err == nil && slices.ContainsFunc(spares, same)
	}
	switch {
	case is(j.To):
		if k, _ := ids(j.ToAccount); k != j.To {
			return fmt.Errorf("%w: journal toAccount does not match its target", ErrSwapInterrupted)
		}
		acct, err := encode(j.ToAccount, false)
		if err != nil {
			return err
		}
		if err := writeOAuthAccount(acct); err != nil {
			return fmt.Errorf("recover: update ~/.claude.json: %w", err)
		}
	case is(j.From): // blob never changed, or was rolled back: nothing to finish
	default:
		// Claude Code refreshed the token since; once ~/.claude.json names the target (a /login did it) the swap is done
		acct, err := ReadOAuthAccount()
		if k, _ := ids(acct); err != nil || k != j.To {
			return ErrSwapInterrupted
		}
	}
	return os.Remove(journalPath())
}

// DropJournal deletes an interrupted swap's journal, for a caller that has checked by other means which account
// Claude Code is on. A missing journal is fine.
func DropJournal() error {
	if err := os.Remove(journalPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// SwapTarget returns the account an unfinished swap was going to, and whether there is one; the account is zero if its
// journal can't be read.
func SwapTarget() (to state.AccountKey, unfinished bool) {
	b, err := os.ReadFile(journalPath())
	if errors.Is(err, os.ErrNotExist) {
		return state.AccountKey{}, false
	}
	var j journal
	if err != nil || json.Unmarshal(b, &j) != nil {
		return state.AccountKey{}, true
	}
	return j.To, true
}

// Swap moves Claude Code from account `from` to `to`, holding Claude Code's refresh locks so a token
// rotation can't land between saving from's credential and installing to's.
func Swap(kc keychain.Keychain, from, to state.AccountKey, toAccount map[string]any) error {
	if k, _ := ids(toAccount); k != to {
		return errors.New("swap: target oauthAccount does not match the target account")
	}
	toAcctRaw, err := encode(toAccount, false)
	if err != nil {
		return err
	}
	release, err := lockCredentials() // Ctrl-C still works here: nothing has changed yet
	if err != nil {
		return fmt.Errorf("swap: %w", err)
	}
	// Ctrl-C or a TERM must not kill us between the credential write and the ~/.claude.json write.
	// Locks are released before a held signal is re-sent.
	hold := HoldSignals()
	defer func() { release(); hold() }()
	if err := recoverLocked(kc); err != nil {
		return err
	}

	toCreds, err := Load(kc, to)
	if err != nil {
		return fmt.Errorf("swap: no saved Claude Code login for target: %w", err)
	}
	toRaw, err := rawOf(toCreds)
	if err != nil {
		return err
	}
	// Read after the locks: any refresh that was in flight has landed.
	live, err := ReadLive(kc)
	emptied := errors.Is(err, ErrEmptied)
	if err != nil && !emptied {
		return err
	}
	if live.Key != from && !emptied {
		return ErrForeignLogin
	}
	if !emptied { // else there is nothing to save, whosever it was
		if err := Keep(kc, from, live.Creds); err != nil {
			return fmt.Errorf("swap: save current login: %w", err)
		}
	}

	service, origBlob, blob, err := readBlob(kc)
	if err != nil {
		return err
	}
	blob["claudeAiOauth"] = toRaw
	newBlob, err := encode(blob, false)
	if err != nil {
		return err
	}
	if err := writeJournal(journal{From: from, To: to, ToAccount: toAccount, StartedAt: time.Now()}); err != nil {
		return fmt.Errorf("swap: write journal: %w", err)
	}
	if err := kc.Set(service, macUser(), newBlob); err != nil {
		// Set restores the previous value on failure; recoverLocked clears the journal once the blob is from's again.
		return errors.Join(fmt.Errorf("swap: write Claude Code credential: %w", err), recoverLocked(kc))
	}

	if err := writeOAuthAccount(toAcctRaw); err != nil {
		// Put the old credential back so the blob and ~/.claude.json keep naming the same account.
		if rerr := kc.Set(service, macUser(), origBlob); rerr != nil {
			return errors.Join(fmt.Errorf("swap: update ~/.claude.json: %w", err),
				fmt.Errorf("swap: restore Claude Code credential (journal kept for Recover): %w", rerr))
		}
		os.Remove(journalPath())
		return fmt.Errorf("swap: update ~/.claude.json: %w", err)
	}
	if err := os.Remove(journalPath()); err != nil {
		return fmt.Errorf("%w: %w", ErrJournalCleanup, err)
	}
	return nil
}

func writeOAuthAccount(acct json.RawMessage) error {
	release, err := AcquireProperLock(paths.ClaudeJSON()+".lock", lockWait)
	if err != nil {
		return err
	}
	defer release()
	cj, perm, err := readClaudeJSON() // re-read under the lock; Claude Code writes this file often
	if err != nil {
		return err
	}
	cj["oauthAccount"] = acct
	b, err := encode(cj, true)
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(paths.ClaudeJSON(), append(b, '\n'), perm)
}

// LoginKey returns the account Claude Code's Keychain credential belongs to (credKey); zero if that is unknown, and
// an empty OrgUUID if only the organization is.
func LoginKey(kc keychain.Keychain) (state.AccountKey, error) {
	_, _, blob, err := readBlob(kc)
	if err != nil {
		return state.AccountKey{}, err
	}
	c, err := credsFromRaw(blob["claudeAiOauth"])
	if err != nil {
		return state.AccountKey{}, err
	}
	config, _ := ConfigKey()
	return credKey(kc, c, config)
}

// UnknownLogin returns Claude Code's live credential when nothing on this Mac but ~/.claude.json tells whose it is:
// it doesn't name its account and organization, and its refresh token is not one baton saved.
func UnknownLogin(kc keychain.Keychain) (c oauth.Creds, unknown bool) {
	_, _, blob, err := readBlob(kc)
	if err != nil {
		return oauth.Creds{}, false
	}
	if c, err = credsFromRaw(blob["claudeAiOauth"]); err != nil {
		return oauth.Creds{}, false
	}
	config, _ := ConfigKey()
	k, err := credKey(kc, c, config)
	return c, err == nil && (k.AccountUUID == "" || k.OrgUUID == "")
}

// ConfigKey returns the account ~/.claude.json's oauthAccount names.
func ConfigKey() (state.AccountKey, error) {
	acct, err := ReadOAuthAccount()
	if err != nil {
		return state.AccountKey{}, err
	}
	k, _ := ids(acct)
	return k, nil
}

// ErrPlaintextLogin: Claude Code also keeps a login in ~/.claude/.credentials.json (its fallback when the Keychain
// can't be written), so the Keychain may not be the login it uses.
var ErrPlaintextLogin = errors.New("Claude Code also has a login in ~/.claude/.credentials.json, so baton can't tell which account it uses")

// FixOAuthAccount sets ~/.claude.json's oauthAccount to want when Claude Code's Keychain credential is want's
// (LoginKey) and ~/.claude.json names another. Claude Code sends requests with the credential, so that is the login;
// ~/.claude.json can fall behind it, e.g. a Claude Code process that started before a switch saves its old
// oauthAccount back over the new one. A credential that names no organization matches on the account alone, and one
// whose refresh token is vouched ("" for none) is want's: the server said so.
// It reports whether it wrote.
func FixOAuthAccount(kc keychain.Keychain, want map[string]any, vouched string) (bool, error) {
	key, _ := ids(want)
	if key.AccountUUID == "" || key.OrgUUID == "" {
		return false, errors.New("fix ~/.claude.json: saved oauthAccount has no account or organization")
	}
	raw, err := encode(want, false)
	if err != nil {
		return false, err
	}
	release, err := lockCredentials() // no switch or token refresh lands between the check and the write
	if err != nil {
		return false, fmt.Errorf("fix ~/.claude.json: %w", err)
	}
	defer release()
	if _, err := os.Stat(filepath.Join(paths.ClaudeHome(), ".credentials.json")); err == nil {
		return false, ErrPlaintextLogin
	}
	k, err := LoginKey(kc)
	if c, _ := UnknownLogin(kc); err == nil && vouched != "" && c.RefreshToken == vouched {
		k = key
	}
	if err != nil || k.AccountUUID != key.AccountUUID || (k.OrgUUID != "" && k.OrgUUID != key.OrgUUID) {
		return false, err
	}
	if c, err := ConfigKey(); err == nil && c == key {
		return false, nil
	}
	if err := writeOAuthAccount(raw); err != nil {
		return false, fmt.Errorf("fix ~/.claude.json: %w", err)
	}
	return true, nil
}

// ReadOAuthAccount returns the live oauthAccount object from ~/.claude.json (ids, emails, names; no tokens).
func ReadOAuthAccount() (map[string]any, error) {
	cj, _, err := readClaudeJSON()
	if err != nil {
		return nil, err
	}
	var acct map[string]any
	if err := json.Unmarshal(cj["oauthAccount"], &acct); err != nil || acct == nil {
		return nil, errors.New("~/.claude.json has no oauthAccount")
	}
	return acct, nil
}

// BackupLive copies Claude Code's whole live credential blob to baton's Keychain under the given account name.
func BackupLive(kc keychain.Keychain, account string) error {
	_, raw, _, err := readBlob(kc)
	if err != nil {
		return err
	}
	return kc.Set(batonService, account, raw)
}

// Forget deletes key's saved credential and its spares; absent items are fine.
func Forget(kc keychain.Keychain, key state.AccountKey) error {
	if err := DropSpares(kc, key); err != nil {
		return err
	}
	return ForgetItem(kc, batonAccount(key))
}

// ForgetItem deletes one of baton's own Keychain items by account name; an absent item is fine.
func ForgetItem(kc keychain.Keychain, account string) error {
	if err := kc.Delete(batonService, account); err != nil && !errors.Is(err, keychain.ErrNotFound) {
		return err
	}
	return nil
}
