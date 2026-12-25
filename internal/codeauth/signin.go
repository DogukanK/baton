package codeauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

// signInServices are the Keychain items of a Claude Code that runs with CLAUDE_CONFIG_DIR=dir: the usual names and a hash
// of dir.
func signInServices(dir string) []string {
	sum := sha256.Sum256([]byte(dir))
	var names []string
	for _, s := range codeServices {
		names = append(names, s+"-"+hex.EncodeToString(sum[:])[:8])
	}
	return names
}

// ReadSignIn returns the login that a Claude Code with dir as its config folder has.
func ReadSignIn(kc keychain.Keychain, dir string) (Live, error) {
	_, _, blob, err := readBlobOf(kc, signInServices(dir))
	if errors.Is(err, keychain.ErrNotFound) { // Claude Code couldn't write to the Keychain
		if b, ferr := os.ReadFile(filepath.Join(dir, ".credentials.json")); ferr == nil {
			err = json.Unmarshal(b, &blob)
		}
	}
	if err != nil {
		return Live{}, err
	}
	c, err := credsFromRaw(blob["claudeAiOauth"])
	if err != nil {
		return Live{}, err
	}
	var config struct {
		OAuthAccount map[string]any `json:"oauthAccount"`
	}
	b, err := os.ReadFile(filepath.Join(dir, ".claude.json"))
	if err == nil {
		err = json.Unmarshal(b, &config)
	}
	if err != nil {
		return Live{}, fmt.Errorf("read the new login's account: %w", err)
	}
	key, email := ids(config.OAuthAccount)
	if key.AccountUUID == "" || key.OrgUUID == "" {
		return Live{}, errors.New("the new login doesn't say whose it is")
	}
	if named, _ := ids(c.Raw); named.AccountUUID != "" && named.AccountUUID != key.AccountUUID || named.OrgUUID != "" && named.OrgUUID != key.OrgUUID {
		return Live{}, ErrForeignLogin
	}
	return Live{Key: key, Email: email, Creds: c, OAuthAccount: config.OAuthAccount}, nil
}

// SignInEnv is env for a Claude Code with dir as its config folder.
func SignInEnv(env []string, dir string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(s string) bool {
		// the second one alone would say where the login goes: over the one in use
		return strings.HasPrefix(s, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(s, "CLAUDE_SECURESTORAGE_CONFIG_DIR=")
	})
	return append(env, "CLAUDE_CONFIG_DIR="+dir)
}

// ForgetSignIn deletes the login of a Claude Code with dir as its config folder, and then dir. A dir whose login couldn't
// be deleted stays: its path is what names the Keychain item.
func ForgetSignIn(kc keychain.Keychain, dir string) error {
	var errs []error
	for _, s := range signInServices(dir) {
		if err := kc.Delete(s, macUser()); err != nil && !errors.Is(err, keychain.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		os.Remove(filepath.Join(dir, ".credentials.json"))
		return errors.Join(errs...)
	}
	return os.RemoveAll(dir)
}

// ErrNotGiven: Renew saved the new login, but Claude Code still has the one it had.
var ErrNotGiven = errors.New("Claude Code didn't get the new login")

// Renew saves c as key's login (Replace) and also gives it to Claude Code when that is on key, or logged out from it.
// account is key's oauthAccount, active the account baton last saw Claude Code on. Whose login Claude Code has is read
// before c is saved, since the saved token can be all that tells, and under Claude Code's lock. A login that can't be
// told stays: it may be the only copy.
func Renew(kc keychain.Keychain, key state.AccountKey, c oauth.Creds, account map[string]any, active state.AccountKey) error {
	if k, _ := ids(account); k != key {
		return errors.New("the oauthAccount is another account's")
	}
	raw, err := encode(account, false)
	if err != nil {
		return err
	}
	login, err := rawOf(c)
	if err != nil {
		return err
	}
	hold := HoldSignals()
	defer hold()
	release, lerr := lockCredentials()
	if lerr == nil {
		defer release()
	}
	on, oerr := liveOwner(kc, key, active)
	config, _ := ConfigKey()
	if err := Replace(kc, key, c); err != nil {
		return err
	}
	if err := errors.Join(lerr, oerr); err != nil {
		if key != active && key != config { // Claude Code is elsewhere, as far as anyone knows
			return nil
		}
		return fmt.Errorf("%w: %w", ErrNotGiven, err)
	}
	if on != key {
		return nil
	}
	service, _, blob, err := readBlob(kc)
	if errors.Is(err, keychain.ErrNotFound) {
		service, blob, err = codeServices[0], map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotGiven, err)
	}
	blob["claudeAiOauth"] = login
	b, err := encode(blob, false)
	if err == nil { // first: with this alone nothing has changed yet for Claude Code
		err = writeOAuthAccount(raw)
	}
	if err == nil {
		err = kc.Set(service, macUser(), b)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotGiven, err)
	}
	return nil
}

// liveOwner is the account whose login Claude Code has, or had before it was logged out. active is for when nothing else
// tells the latter, key the account that has a new login and may not be in accounts.json yet. An error means that it has a login and nobody can tell whose.
func liveOwner(kc keychain.Keychain, key, active state.AccountKey) (state.AccountKey, error) {
	var plain struct {
		OAuth struct {
			Access string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if b, err := os.ReadFile(filepath.Join(paths.ClaudeHome(), ".credentials.json")); err == nil && json.Unmarshal(b, &plain) == nil && plain.OAuth.Access != "" {
		return state.AccountKey{}, ErrPlaintextLogin
	}
	_, _, blob, err := readBlob(kc)
	if err != nil && !errors.Is(err, keychain.ErrNotFound) {
		return state.AccountKey{}, err
	}
	config, _ := ConfigKey()
	var m map[string]any
	if b := blob["claudeAiOauth"]; len(b) > 0 && json.Unmarshal(b, &m) != nil {
		return state.AccountKey{}, errors.New("claudeAiOauth is not a JSON object")
	}
	on, _ := ids(m)
	token, _ := m["refreshToken"].(string)
	if token != "" {
		if on, err = credKey(kc, oauth.Creds{RefreshToken: token, Raw: m}, config); err != nil {
			return state.AccountKey{}, err
		}
	}
	if on.AccountUUID != "" && on.OrgUUID == "" && config.AccountUUID == on.AccountUUID {
		on = config
	}
	if token != "" {
		if on.AccountUUID == "" || on.OrgUUID == "" {
			return state.AccountKey{}, errors.New("baton can't tell whose login Claude Code has now")
		}
		return on, nil
	}
	// Logged out, or the server refused the login. From an account baton doesn't have nobody can sign it in again here.
	saved, err := savedKeys()
	switch {
	case err != nil:
		return state.AccountKey{}, err
	case on == key || slices.Contains(saved, on):
		return on, nil
	case active == (state.AccountKey{}), on == (state.AccountKey{}) && config == key: // state.json can be behind too
		return config, nil
	}
	return active, nil
}
