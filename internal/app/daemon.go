package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/DogukanK/baton/internal/codeauth"
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

const (
	pollConcurrency = 3
	unhealthyAfter  = 3
	logCap          = 1 << 20

	tickSlack    = 10 * time.Second // the tick's jitter: a 60 s interval must not skip a 50 s tick
	backoffFirst = 2 * time.Minute  // HTTP 429 without Retry-After: doubles up to backoffMax
	backoffMax   = 30 * time.Minute
	staleAfter   = 30 * time.Minute // a 429 keeps the last good reading usable while it is younger than this

	// What went wrong is tried again after so long, however long the user has between two that work.
	readRetry   = 3 * time.Minute // an account's usage
	switchRetry = 5 * time.Minute // an automatic switch
)

// fetchSched is one account's usage schedule, in memory only.
type fetchSched struct {
	at, until time.Time     // last usage attempt; no attempt before until (HTTP 429)
	failed    bool          // that one gave no reading
	refusal   string        // that 429
	backoff   time.Duration // last 429 wait without Retry-After; 0 after a success
}

var (
	ErrDaemonRunning = errors.New("baton is already running.")
	errSignInAgain   = errors.New("needs to sign in again")
)

// Frontend is the menu bar. Run owns the calling (main) goroutine until the user quits or ctx ends;
// Refresh is called from the poll goroutine after each tick. On macOS it waits for the main thread, so nothing Run's
// caller waits for may call it.
type Frontend interface {
	Run(ctx context.Context)
	Refresh()
}

// RunDaemon holds daemon.lock for its whole life, polls in the background and runs fe on the calling goroutine.
// It returns ErrDaemonRunning when another daemon holds the lock.
func (a *App) RunDaemon(ctx context.Context, fe Frontend) error {
	unlock, ok, err := a.Store.TryLock("daemon.lock")
	if err != nil {
		return err
	}
	if !ok {
		return ErrDaemonRunning
	}
	defer unlock()
	a.LogToFile()
	a.logf("daemon started")
	a.noteUpdated()
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			err = a.refreshAgent(exe)
		}
		if err != nil {
			a.logf("update the LaunchAgent: %v", err)
		}
	}
	if err := a.checkDesktop(); err != nil {
		a.logf("desktop checks: %v", err)
	}
	a.pruneOld()
	ctx, cancel := context.WithCancel(ctx)
	a.busy.Lock()
	a.quit = ctx
	a.busy.Unlock()
	go a.loop(ctx, fe.Refresh)
	fe.Run(ctx)
	cancel()
	// A switch in progress finishes before the process exits. Not the loop itself: its refresh waits for the main
	// thread, which is here and no longer answers.
	a.busy.Lock()
	a.quitting = true
	a.busy.Unlock()
	if err := a.saveAllUnsaved(); err != nil { // after the last poll, which may have refreshed a login
		a.logf("quit: %v", err)
	}
	a.logf("daemon stopped")
	return nil
}

var errQuitting = errors.New("baton is quitting")

// Work runs f, which Quit must not cut off halfway: RunDaemon returns only once f has. f must not touch the menu,
// wait for the user or call Work again. Once baton is quitting, f doesn't run and Work returns an error.
// An error from an f that baton quit under is logged here: the process may be gone before the caller could report it.
func (a *App) Work(f func() error) error {
	a.busy.RLock()
	defer a.busy.RUnlock()
	if a.quitting {
		return errQuitting
	}
	err := f()
	if err != nil && a.quit != nil && a.quit.Err() != nil {
		a.logf("while quitting: %s", logText(err))
	}
	return err
}

// pruneOld deletes the backups and chat transcripts that are older than the keep setting, at most once a day: the
// daemon can run for weeks. While settings.json can't be read it keeps them all: the user may want them for longer.
func (a *App) pruneOld() {
	now := a.clock().Round(0) // wall time: the monotonic clock stands still while the Mac sleeps
	if now.Sub(a.prunedAt) < 24*time.Hour {
		return
	}
	set, err := a.Store.Settings()
	if err != nil {
		return
	}
	a.prunedAt = now
	a.dropSignIns(signInMax)
	if err := pruneBackups(now, set.KeepCopies); err != nil {
		a.logf("prune old backups: %v", err)
	}
	if err := pruneHandoffs(now, set.KeepCopies); err != nil {
		a.logf("prune old chat transcripts: %v", err)
	}
}

// checkDesktop runs the doctor's Desktop checks at daemon start and before every Desktop switch: a failure
// pauses Desktop switching (Claude Code keeps switching), and a pass clears the pause. State is written only
// when the outcome changes.
func (a *App) checkDesktop() error {
	reason, detail := "", ""
	for _, c := range doctor.Desktop(a.DoctorEnv()) {
		if !c.OK && !c.Warn {
			reason, detail = c.Name, c.Detail
			break
		}
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	if st.DesktopDisabled == (reason != "") && st.DesktopDisabledReason == reason {
		return nil
	}
	if reason != "" {
		a.logf("Desktop switching paused: %s: %s", reason, detail)
	} else {
		a.logf("Desktop switching resumed")
	}
	return a.updateState(func(s *state.State) { s.DesktopDisabled, s.DesktopDisabledReason = reason != "", reason })
}

func (a *App) loop(ctx context.Context, refresh func()) {
	var updates sync.WaitGroup
	defer updates.Wait() // ctx's end stops a download; quitting waits for an app being put in place through Work
	for {
		a.ticking.Lock()
		if ctx.Err() != nil { // baton quit while an update or an import held the loop: a cancelled poll reads nothing
			a.ticking.Unlock()
			return
		}
		if err := a.Work(func() error { return a.Tick(ctx) }); err != nil && ctx.Err() == nil {
			a.logf("tick: %v", err)
		}
		if err := a.Work(func() error { return a.askKeepSessions(ctx, refresh) }); ctx.Err() == nil {
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			if msg != "" && msg != a.keepErr {
				a.logf("keep open sessions going: %s", msg)
			}
			a.keepErr = msg
		}
		a.ticking.Unlock()
		if ctx.Err() == nil {
			a.pruneOld()
			a.autoCheckUpdate(ctx)
			updates.Go(func() { a.autoInstallUpdate(ctx) }) // a slow download must not hold up polling; a success restarts baton
		}
		refresh()
		select {
		case <-ctx.Done():
			return
		case <-time.After(a.pollEvery() - tickSlack + rand.N(2*tickSlack)):
		}
	}
}

// pollEvery is the time between two ticks.
func (a *App) pollEvery() time.Duration {
	set, _ := a.Store.Settings() // unreadable: the default. The tick says what is wrong
	return set.PollEvery
}

type pollResult struct {
	key     state.AccountKey
	usage   state.Usage
	err     error // no reading this time: keep the last numbers and record the error
	keep    bool  // nothing to read (the live token expired): keep the last reading as is
	dead    bool  // the saved refresh token was rejected
	readErr bool  // err came from the usage request, not from the login
	healthy bool  // the account's token was accepted
}

// Tick is one poll: fresh usage for every enabled account that is due, then the auto-switch decision and a
// Desktop attempt.
func (a *App) Tick(ctx context.Context) error {
	a.learnLogin(ctx, false)
	a.followLive()
	a.followDesktop()
	a.checkLogin(false)
	if err := a.keepGoingOn(); err != nil {
		a.logf("keep the stopped chats for Claude Desktop: %v", err)
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	us, err := a.Store.Usage()
	if err != nil {
		return err
	}
	set, err := a.Store.Settings() // unreadable: usage is still read, as often as by default
	a.tellMistake(err)
	now := a.clock().Round(0) // wall clock only: the monotonic one stands still while the Mac sleeps, and waits must not
	results := make([]pollResult, len(accts))
	sem := make(chan struct{}, pollConcurrency)
	var wg sync.WaitGroup
	for i, x := range accts {
		active := st.ActiveCode != nil && *st.ActiveCode == x.Key
		// The active account is read even if disabled: it may need leaving. So is the one Desktop is on.
		desktops := st.ActiveDesktop != nil && *st.ActiveDesktop == x.Key
		if (x.Disabled && !active && !desktops) || !x.HasCode {
			continue
		}
		if !a.due(x.Key, us[x.Key], set.ReadEvery, now) {
			if err := a.saveUnsaved(x.Key); err != nil { // a rotated token must not wait for the next fetch
				a.logf("account %s: %v", x.Key.AccountUUID, err)
			}
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = a.poll(ctx, x.Key, active, x.Unhealthy && (active || !a.diedLive(x.Key)))
			a.setDiedLive(x.Key, results[i], active)
		})
	}
	wg.Wait()
	if ctx.Err() != nil { // baton quit during the poll: no readings came, and a switch must not start now
		return nil
	}
	a.schedule(results, now)
	sick, err := a.saveReadings(results, now)
	if err != nil {
		return err
	}
	for _, k := range sick {
		a.logf("account %s needs to sign in again", k.AccountUUID)
		if a.NotifySignIn == nil || !a.NotifySignIn(a.displayName(k)+" needs to sign in again.", k) {
			a.notify(a.needsSignIn(k))
		}
	}
	return a.autoSwitch(ctx)
}

// learnTimeout bounds learnLogin's request, so a switch never waits long for it.
const learnTimeout = 10 * time.Second

// learnedLogin is what the server said about a login that doesn't name its account, in memory only.
type learnedLogin struct {
	token   string           // the login's refresh token
	owner   state.AccountKey // zero while there is no answer
	until   time.Time        // no answer: a tick doesn't ask again before this
	limited bool             // until is the server's own Retry-After, so a switch keeps to it too
	backoff time.Duration    // last wait without Retry-After
}

// learnLogin keeps the saved copy of Claude Code's login up to date when the login doesn't name its account, as with
// some Claude Code versions. baton then knows it only by the refresh token it saved, and Claude Code replaces that
// token on every refresh: with a stale ~/.claude.json on top, the login would be filed under the wrong account and
// overwrite that account's own. So the server is asked whose it is, until it answers, and the answer is kept for
// readLive. Without one ~/.claude.json is believed, so a switch (switching set) doesn't wait out a tick's backoff.
func (a *App) learnLogin(ctx context.Context, switching bool) {
	c, unknown := codeauth.UnknownLogin(a.KC)
	if !unknown {
		return
	}
	k := a.owner(c)
	if k == (state.AccountKey{}) {
		if k = a.askOwner(ctx, c, switching); k == (state.AccountKey{}) {
			return
		}
	}
	unlock, err := a.Store.Lock()
	if err != nil {
		return
	}
	defer unlock()
	if now, unknown := codeauth.UnknownLogin(a.KC); !unknown || now.RefreshToken != c.RefreshToken {
		return // switched or refreshed meanwhile
	}
	accts, err := a.Store.Accounts()
	if err != nil || !slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == k }) || hasUnsaved(k) {
		return
	}
	if saved, err := codeauth.Load(a.KC, k); err == nil && codeauth.Newer(saved, c) {
		return // an old login put back: the saved one is newer. A switch away keeps both.
	}
	if err := codeauth.Keep(a.KC, k, c); err != nil { // the next tick tries again
		a.logf("account %s: save Claude Code's login: %v", k.AccountUUID, err)
	}
}

// askOwner asks the server whose login c is and remembers the answer; zero without one. A failed request is repeated
// after Retry-After, or else a backoff like the usage reads'.
func (a *App) askOwner(ctx context.Context, c oauth.Creds, switching bool) state.AccountKey {
	now := a.clock()
	a.mu.Lock()
	l := a.learned
	a.mu.Unlock()
	if l.token != c.RefreshToken {
		l = learnedLogin{token: c.RefreshToken}
	}
	if c.ExpiresAt <= now.UnixMilli() || (now.Before(l.until) && (l.limited || !switching)) {
		return state.AccountKey{}
	}
	ctx, cancel := context.WithTimeout(ctx, learnTimeout)
	defer cancel()
	_, acct, org, _, err := a.Client.Profile(ctx, c.AccessToken) // without the store lock: it can be slow
	if err == nil && acct != "" && org != "" {
		l = learnedLogin{token: c.RefreshToken, owner: state.AccountKey{AccountUUID: acct, OrgUUID: org}}
	} else if rl, ok := errors.AsType[oauth.RateLimitedError](err); ok && rl.RetryAfter > 0 {
		l.until, l.limited = now.Add(rl.RetryAfter), true
	} else {
		l.backoff = min(max(2*l.backoff, backoffFirst), backoffMax)
		l.until, l.limited = now.Add(l.backoff), false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.learned.token == l.token && a.learned.owner != (state.AccountKey{}) {
		return a.learned.owner // a request that ran at the same time got the answer: a failure must not erase it
	}
	a.learned = l
	return l.owner
}

// AskLogin asks the server whose Claude Code's login is when nothing on this Mac tells, for the doctor. It saves nothing.
func (a *App) AskLogin(ctx context.Context) {
	if c, unknown := codeauth.UnknownLogin(a.KC); unknown && a.owner(c) == (state.AccountKey{}) {
		a.askOwner(ctx, c, true)
	}
}

// owner is the account the server said login c belongs to; zero if it hasn't said.
func (a *App) owner(c oauth.Creds) state.AccountKey {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c.RefreshToken == "" || a.learned.token != c.RefreshToken {
		return state.AccountKey{}
	}
	return a.learned.owner
}

// readLive is codeauth.ReadLive, except that a login the server said is another account's than ~/.claude.json names
// is ErrForeignLogin too.
func (a *App) readLive() (codeauth.Live, error) {
	live, err := codeauth.ReadLive(a.KC)
	if k := a.owner(live.Creds); err == nil && k != (state.AccountKey{}) && k != live.Key {
		return codeauth.Live{Creds: live.Creds}, fmt.Errorf("%w: the server names another account than ~/.claude.json", codeauth.ErrForeignLogin)
	}
	return live, err
}

// followLive makes ActiveCode name the account Claude Code is really on. It finishes a switch that a crash cut
// off, and follows a /login the user ran inside Claude Code. Without it baton would refresh (rotate) the token
// Claude Code holds, mark the wrong account full and fail every switch. An account baton doesn't know changes
// nothing: there is no saved login to manage.
func (a *App) followLive() { a.followLogin(true) }

// followLogin is followLive; without daemon set it puts a ~/.claude.json that is behind right at once (fixClaudeJSON).
func (a *App) followLogin(daemon bool) {
	// Under the store lock, taken first: a switch holds it from its first read to its last write, so the login
	// read below can't be one a switch is about to replace. Store lock, then Claude Code's: switchCode's order.
	unlock, err := a.Store.Lock()
	if err != nil {
		a.logf("check Claude Code's login: %v", err)
		return
	}
	defer unlock()
	rerr := codeauth.Recover(a.KC)
	if msg := fmt.Sprint(rerr); rerr != nil && msg != a.lastRecoverErr { // a stuck journal would log every tick
		a.logf("check Claude Code's login: %v", rerr)
	}
	a.lastRecoverErr = ""
	if rerr != nil {
		a.lastRecoverErr = fmt.Sprint(rerr)
		return
	}
	live, err := a.readLive()
	if errors.Is(err, codeauth.ErrForeignLogin) {
		live, err = a.fixClaudeJSON(err, daemon)
	} else {
		a.loginSeen, a.lastLoginErr = loginPair{}, ""
	}
	if err != nil && !errors.Is(err, codeauth.ErrEmptied) {
		return // logged out or unreadable: poll reports it
	}
	st, err := a.Store.State()
	if err != nil {
		return
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return
	}
	was, k := st.ActiveCode, live.Key
	var x state.Switched
	if was != nil {
		x = followed(st, k)
	}
	if !follow(&st, accts, k) {
		return
	}
	if err := a.Store.SaveState(st); err != nil {
		a.logf("check Claude Code's login: %v", err)
		return
	}
	if was == nil || *was != k { // else only a failed switch was dropped
		a.logf("Claude Code is on account %s: baton follows it", k.AccountUUID)
		if was != nil {
			a.remember(x)
		}
	}
}

// liveCode is the account Claude Code's login belongs to, also while ~/.claude.json names another one.
func (a *App) liveCode() (state.AccountKey, error) {
	live, err := a.readLive()
	if !errors.Is(err, codeauth.ErrForeignLogin) {
		return live.Key, err
	}
	if k := a.owner(live.Creds); k != (state.AccountKey{}) {
		return k, nil
	}
	k, kerr := codeauth.LoginKey(a.KC)
	if kerr != nil || k.AccountUUID == "" || k.OrgUUID == "" {
		return state.AccountKey{}, err
	}
	return k, nil
}

// CheckCode returns nil when Claude Code really is on k, else what is wrong, in words for the user.
func (a *App) CheckCode(k state.AccountKey) error {
	switch on, err := a.liveCode(); {
	case errors.Is(err, keychain.ErrNotFound):
		return errLoggedOut
	case errors.Is(err, codeauth.ErrEmptied):
		return errors.New(a.needsSignIn(k))
	case err != nil:
		return fmt.Errorf("baton couldn't check which account Claude Code is on: %w", err)
	case on != k:
		return fmt.Errorf("%w. Run baton switch again.", codeauth.ErrForeignLogin)
	}
	return nil
}

// loginPair is a mismatch between the account Claude Code's Keychain login names and the one ~/.claude.json names.
type loginPair struct{ login, config state.AccountKey }

// maxLoginFixes is how many times an hour the daemon puts ~/.claude.json back for one mismatch. More means a
// Claude Code process keeps writing the old account back, and rewriting the file every tick would only fight it.
const maxLoginFixes = 3

// fixClaudeJSON handles a ~/.claude.json that names another account than Claude Code's Keychain login: when the
// login is a saved account, it puts that account's oauthAccount back, or every usage read and switch would stop on
// ErrForeignLogin until the user logged in again. foreign is ReadLive's error; the caller holds the store lock.
// The daemon (daemon set) repairs a mismatch only once the tick before saw it too, since a /login writes the
// Keychain and ~/.claude.json one after the other, and stops repairing one that keeps coming back.
func (a *App) fixClaudeJSON(foreign error, daemon bool) (codeauth.Live, error) {
	fail := func(err error) (codeauth.Live, error) {
		if msg := fmt.Sprint(err); msg != a.lastLoginErr { // logged once, not every tick
			a.lastLoginErr = msg
			a.logf("check Claude Code's login: %v", err)
		}
		return codeauth.Live{}, err
	}
	k, err := codeauth.LoginKey(a.KC)
	if err != nil {
		return fail(err)
	}
	login, _ := codeauth.UnknownLogin(a.KC)
	vouched := ""
	if o := a.owner(login); o != (state.AccountKey{}) {
		k, vouched = o, login.RefreshToken
	}
	c, _ := codeauth.ConfigKey() // unreadable or missing: zero, still a mismatch to repair
	p := loginPair{k, c}
	now := a.clock()
	var fixes []time.Time
	if daemon {
		if p != a.loginSeen {
			a.loginSeen = p
			return codeauth.Live{}, foreign
		}
		for _, t := range a.loginFixes[p] {
			if now.Sub(t) < time.Hour {
				fixes = append(fixes, t)
			}
		}
		if len(fixes) >= maxLoginFixes {
			a.notify("A Claude Code session keeps putting another account back in ~/.claude.json. Quit the Claude Code sessions that were open before the switch.")
			return fail(fmt.Errorf("%w; a Claude Code session keeps writing account %s back, so baton stopped putting it right for now", foreign, c.AccountUUID))
		}
	}
	accts, err := a.Store.Accounts()
	if err != nil {
		return fail(err)
	}
	var match []int
	for i, x := range accts {
		if x.HasCode && x.OAuthAccount != nil && x.Key.AccountUUID == k.AccountUUID && (k.OrgUUID == "" || x.Key.OrgUUID == k.OrgUUID) {
			match = append(match, i)
		}
	}
	if k.AccountUUID == "" || len(match) != 1 { // none saved, or no organization to tell two apart
		return fail(fmt.Errorf("%w; run claude, then /login", foreign))
	}
	wrote, err := codeauth.FixOAuthAccount(a.KC, accts[match[0]].OAuthAccount, vouched)
	if err != nil {
		return fail(err)
	}
	if wrote {
		if len(fixes) == 0 { // a repeat within the hour is not logged again
			a.logf("~/.claude.json named account %s, not Claude Code's login %s: set it back", c.AccountUUID, k.AccountUUID)
		}
		if daemon {
			if a.loginFixes == nil {
				a.loginFixes = map[loginPair][]time.Time{}
			}
			a.loginFixes[p] = append(fixes, now)
		}
	}
	live, err := a.readLive()
	if err != nil {
		return fail(err)
	}
	return live, nil
}

func (a *App) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// due reports whether k's usage should be fetched now, whatever the tick and also close to the limit: the endpoint
// answers about 28 requests an hour and then none for an hour (measured by claude-swap), which would leave baton blind
// just when it counts, so every isn't under 3 minutes. Before the first attempt (daemon start) the stored reading's age
// counts, so restarts don't fetch fresh readings again.
func (a *App) due(k state.AccountKey, u state.Usage, every time.Duration, now time.Time) bool {
	a.mu.Lock()
	f, ok := a.fetch[k]
	a.mu.Unlock()
	if !ok {
		f.at = u.FetchedAt
	}
	if now.Before(f.at) { // the clock moved back: these times say nothing any more
		return true
	}
	if f.failed {
		every = readRetry
	}
	return !now.Before(f.until) && now.Sub(f.at) >= every-tickSlack
}

// schedule records each usage attempt. A 429 waits Retry-After, or else a backoff of 2 min doubling to 30 min;
// a success resets the backoff.
func (a *App) schedule(rs []pollResult, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fetch == nil {
		a.fetch = map[state.AccountKey]fetchSched{}
	}
	for _, r := range rs {
		if r.key == (state.AccountKey{}) || r.keep { // not polled, or nothing was asked
			continue
		}
		f := a.fetch[r.key]
		f.at, f.failed = now, r.err != nil
		if rl, ok := errors.AsType[oauth.RateLimitedError](r.err); ok {
			wait := rl.RetryAfter
			if wait <= 0 {
				f.backoff = min(max(2*f.backoff, backoffFirst), backoffMax)
				wait = f.backoff
			}
			f.until, f.refusal = now.Add(wait), r.err.Error()
			a.logf("account %s: usage rate limited, next try in %s", r.key.AccountUUID, wait.Round(time.Second))
		} else if r.err == nil {
			f.backoff = 0
		}
		a.fetch[r.key] = f
	}
}

// refused is the answer because of which k's usage isn't asked for at now; "" when there is none.
func (a *App) refused(k state.AccountKey, now time.Time) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f := a.fetch[k]; now.Before(f.until) {
		return f.refusal
	}
	return ""
}

// diedLive reports whether k is unhealthy only because the login Claude Code had for it stopped working. baton's own copy
// can be another one, so it gets one try once Claude Code is elsewhere.
func (a *App) diedLive(k state.AccountKey) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deadLive[k]
}

// setDiedLive notes what a poll of k says about that.
func (a *App) setDiedLive(k state.AccountKey, r pollResult, active bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.healthy || r.dead && !active {
		delete(a.deadLive, k)
	} else if r.dead {
		if a.deadLive == nil {
			a.deadLive = map[state.AccountKey]bool{}
		}
		a.deadLive[k] = true
	}
}

// poll reads one account's usage. The active account's live token belongs to Claude Code and is never
// refreshed here (that would rotate the refresh token Claude Code holds); an expired one keeps the last reading.
// An unhealthy account is not refreshed again: its token only comes back through baton add.
func (a *App) poll(ctx context.Context, k state.AccountKey, active, unhealthy bool) pollResult {
	r := pollResult{key: k}
	var access string
	if active {
		live, err := a.readLive()
		if err != nil {
			r.err, r.dead = err, errors.Is(err, codeauth.ErrEmptied) && (live.Key == k || live.Key == (state.AccountKey{}))
			return r
		}
		if live.Key != k || live.Creds.ExpiresAt <= a.clock().UnixMilli() {
			r.keep = true
			return r
		}
		access = live.Creds.AccessToken
	} else {
		var err error
		if access, err = a.freshToken(ctx, k, !unhealthy); err != nil {
			r.err, r.dead = err, errors.Is(err, oauth.ErrRefreshDead)
			return r
		}
		if access == "" { // became the active account meanwhile
			r.keep = true
			return r
		}
	}
	u, err := a.Client.Usage(ctx, access)
	if errors.Is(err, oauth.ErrUnauthorized) && !active && !unhealthy {
		// the server dropped this access token before its expiry: refresh once and read again
		var fresh string
		if fresh, err = a.refreshToken(ctx, k, true, true); err != nil {
			r.err, r.dead = err, errors.Is(err, oauth.ErrRefreshDead)
			return r
		}
		if fresh == "" {
			r.keep = true
			return r
		}
		u, err = a.Client.Usage(ctx, fresh)
	}
	if err != nil {
		r.err, r.readErr = err, !errors.Is(err, oauth.ErrUnauthorized)
		return r
	}
	r.usage, r.healthy = u, true // the token works, so the saved login is good
	return r
}

// freshToken returns an inactive account's access token, refreshing its baton Keychain item first when it is
// close to expiry (if mayRefresh). It returns "" if the account became active meanwhile, or if Claude Code is
// live on k and its token has expired.
func (a *App) freshToken(ctx context.Context, k state.AccountKey, mayRefresh bool) (access string, err error) {
	return a.refreshToken(ctx, k, mayRefresh, false)
}

// settleSpares finds out which of k's logins works before a switch installs one, when baton holds more than one. If it
// can't, the switch goes on with the saved one and the spares stay.
func (a *App) settleSpares(ctx context.Context, k state.AccountKey) {
	accts, err := a.Store.Accounts()
	if err != nil || !slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == k }) {
		return // removed meanwhile: its unsaved login must not come back
	}
	if err := a.saveUnsaved(k); err != nil { // it may become a spare. The switch tries again and reports a failure.
		return
	}
	if spares, err := codeauth.Spares(a.KC, k); err != nil || len(spares) == 0 || hasUnsaved(k) {
		return
	}
	if _, err := a.refreshToken(ctx, k, true, false); err != nil {
		a.logf("account %s: check which of its logins works: %v", k.AccountUUID, err)
	}
}

// refreshToken is freshToken; force refreshes a token that hasn't reached its expiry, for one the API rejected.
// An account with spare logins (codeauth.Keep) is refreshed at once too, to find out which of them works: the saved
// one goes first, and the first the server accepts is saved. While none is, all of them stay.
func (a *App) refreshToken(ctx context.Context, k state.AccountKey, mayRefresh, force bool) (access string, err error) {
	if err := a.saveUnsaved(k); err != nil {
		return "", err // never refresh from the Keychain copy: its refresh token was already rotated away
	}
	cr, err := codeauth.Load(a.KC, k)
	if err != nil {
		return "", err
	}
	spares, err := codeauth.Spares(a.KC, k)
	if err != nil || (!force && len(spares) == 0 && !oauth.NeedsRefresh(cr, a.clock())) {
		return cr.AccessToken, err
	}
	if !mayRefresh {
		if !oauth.NeedsRefresh(cr, a.clock()) { // only a spare is waiting: a good reading allows refreshing again
			return cr.AccessToken, nil
		}
		return "", errSignInAgain
	}
	// Under the store lock, like SwitchCode: a switch must never install this token while it rotates.
	unlock, err := a.Store.Lock()
	if err != nil {
		return "", err
	}
	defer unlock()
	st, err := a.Store.State()
	if err != nil {
		return "", err
	}
	if st.ActiveCode != nil && *st.ActiveCode == k {
		return "", nil
	}
	if cr, err = codeauth.Load(a.KC, k); err != nil { // a switch may have saved a newer one
		return "", err
	}
	if spares, err = codeauth.Spares(a.KC, k); err != nil {
		return "", err
	}
	if !force && len(spares) == 0 && !oauth.NeedsRefresh(cr, a.clock()) {
		return cr.AccessToken, nil
	}
	held := func(rt string) bool {
		return rt != "" && (rt == cr.RefreshToken || slices.ContainsFunc(spares, func(c oauth.Creds) bool { return c.RefreshToken == rt }))
	}
	// Safety net for a stale ActiveCode: Claude Code live on k holds k's refresh token, so never rotate it.
	// Logged out (no credential, or an emptied one) is safe to refresh; any other read failure is not.
	switch live, err := codeauth.ReadLive(a.KC); {
	case errors.Is(err, keychain.ErrNotFound), errors.Is(err, codeauth.ErrEmptied):
	case live.Key == k, a.owner(live.Creds) == k, held(live.Creds.RefreshToken):
		// The second test catches a switch cut off between the Keychain write and ~/.claude.json: the Keychain
		// already holds k's token while ~/.claude.json still names the old account (ErrForeignLogin). The one before
		// it, k's login that learnLogin couldn't save yet.
		if live.Creds.ExpiresAt > a.clock().UnixMilli() {
			return live.Creds.AccessToken, nil
		}
		return "", nil
	case err != nil:
		return "", err
	}
	if ctx.Err() != nil { // baton quit while this waited for its turn
		return "", ctx.Err()
	}
	// Quitting must not drop a rotated token between the refresh and the save; the HTTP timeout still bounds this.
	// Nor must Ctrl-C in the CLI, which checks spare logins before a switch.
	defer codeauth.HoldSignals()()
	nc, err := a.Client.Refresh(context.WithoutCancel(ctx), cr)
	for i := len(spares) - 1; i >= 0 && errors.Is(err, oauth.ErrRefreshDead) && ctx.Err() == nil; i-- {
		if nc, err = a.Client.Refresh(context.WithoutCancel(ctx), spares[i]); err == nil {
			a.logf("account %s: its saved login no longer works, a later one baton kept does", k.AccountUUID)
		}
	}
	if err != nil && !force && !errors.Is(err, oauth.ErrRefreshDead) && !oauth.NeedsRefresh(cr, a.clock()) {
		// Only a spare asked for this refresh. The server couldn't answer, which says nothing about the saved login.
		a.logf("account %s: check which of its logins works: %v", k.AccountUUID, err)
		return cr.AccessToken, nil
	}
	if err != nil {
		return "", err
	}
	if err := codeauth.SaveTo(a.KC, k, nc); err == nil {
		clearUnsaved(k) // a marker left by an earlier daemon is out of date now
		if len(spares) > 0 {
			if err := codeauth.DropSpares(a.KC, k); err != nil { // the next refresh tries again
				a.logf("account %s: delete its spare logins: %v", k.AccountUUID, err)
			}
		}
	} else {
		a.mu.Lock()
		if a.unsaved == nil {
			a.unsaved = map[state.AccountKey]oauth.Creds{}
		}
		a.unsaved[k] = nc
		a.mu.Unlock()
		markUnsaved(k)
		a.logf("account %s: refreshed login not saved, will retry (if baton quits first, run baton add for it): %v", k.AccountUUID, err)
	}
	return nc.AccessToken, nil
}

// saveUnsaved retries saving k's refreshed login if an earlier save failed.
func (a *App) saveUnsaved(k state.AccountKey) error {
	a.mu.Lock()
	_, ok := a.unsaved[k]
	a.mu.Unlock()
	if !ok {
		return nil
	}
	unlock, err := a.Store.Lock() // like a refresh: not while a switch reads this item
	if err != nil {
		return err
	}
	defer unlock()
	return a.saveUnsavedLocked(k)
}

// saveUnsavedLocked is saveUnsaved for callers holding the store lock. A Keychain item newer than the pending
// login (a switch saved a later one) wins, and the pending login becomes a spare.
func (a *App) saveUnsavedLocked(k state.AccountKey) error {
	a.mu.Lock()
	cr, ok := a.unsaved[k]
	a.mu.Unlock()
	if !ok {
		return nil
	}
	if err := codeauth.Keep(a.KC, k, cr); err != nil {
		return fmt.Errorf("save refreshed login: %w", err)
	}
	a.logf("account %s: refreshed login saved", k.AccountUUID)
	a.forgetUnsaved(k)
	return nil
}

// saveAllUnsaved retries every pending save before this process ends and the logins it holds in memory are gone. An
// account removed meanwhile is dropped, so its login doesn't come back.
func (a *App) saveAllUnsaved() error {
	a.mu.Lock()
	keys := slices.Collect(maps.Keys(a.unsaved))
	a.mu.Unlock()
	if len(keys) == 0 {
		return nil
	}
	unlock, err := a.Store.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range keys {
		if !slices.ContainsFunc(accts, func(x state.Account) bool { return x.Key == k }) {
			a.forgetUnsaved(k)
		} else if err := a.saveUnsavedLocked(k); err != nil {
			errs = append(errs, fmt.Errorf("account %s: %w", k.AccountUUID, err))
		}
	}
	return errors.Join(errs...)
}

func (a *App) forgetUnsaved(keys ...state.AccountKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, k := range keys {
		delete(a.unsaved, k)
		clearUnsaved(k)
	}
}

// The daemon keeps a refreshed login it couldn't save in memory only. A marker file (ids only, never the token)
// tells other baton processes, like `baton switch` in Terminal, that k's saved copy is out of date.
func unsavedMarker(k state.AccountKey) string {
	return filepath.Join(paths.Home(), "unsaved-"+k.AccountUUID+"-"+k.OrgUUID)
}

func markUnsaved(k state.AccountKey) { os.WriteFile(unsavedMarker(k), nil, 0o600) }

func clearUnsaved(k state.AccountKey) { os.Remove(unsavedMarker(k)) }

// hasUnsaved reports whether a baton process holds a newer login for k than the Keychain does.
func hasUnsaved(k state.AccountKey) bool { _, err := os.Stat(unsavedMarker(k)); return err == nil }

// saveReadings merges poll results into usage and accounts under the store lock, re-reading both first so a
// concurrent CLI change survives. A failed reading keeps the last numbers and FetchedAt (the last good
// reading); a 429 does not even record the error until that reading is staleAfter old, unless it replaces a login
// error: the login works again by then.
// It returns the accounts that just became unhealthy.
func (a *App) saveReadings(rs []pollResult, now time.Time) (sick []state.AccountKey, err error) {
	unlock, err := a.Store.Lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	accts, err := a.Store.Accounts()
	if err != nil {
		return nil, err
	}
	us, err := a.Store.Usage()
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		i := slices.IndexFunc(accts, func(x state.Account) bool { return x.Key == r.key })
		if i < 0 { // not polled, or removed meanwhile
			continue
		}
		switch {
		case r.keep:
		case r.err != nil:
			u := us[r.key]
			if _, limited := errors.AsType[oauth.RateLimitedError](r.err); limited && (u.Err == "" || u.ReadFailed) && now.Sub(u.FetchedAt).Abs() < staleAfter {
				break
			}
			u.Err, u.ReadFailed = r.err.Error(), r.readErr
			us[r.key] = u
		default:
			nu := r.usage
			if nu.FiveHourUnknown {
				nu.FiveHour = us[r.key].FiveHour
			}
			if nu.SevenDayUnknown {
				nu.SevenDay = us[r.key].SevenDay
			}
			nu.Limited = (nu.FiveHour != nil && nu.FiveHour.Pct >= 100) || (nu.SevenDay != nil && nu.SevenDay.Pct >= 100)
			// A fresh reading under 100% doesn't undo a limit Claude Code just hit. A mark further ahead than LimitHit
			// ever sets one was made while the clock was wrong. The clock is read here, not when the tick began, since
			// the limit may have been hit in between.
			// A model's stop stays known while its limit is used up: a switch may still be waiting because of it.
			hit := us[r.key]
			if left := hit.HitUntil.Sub(a.clock()); left > 0 && left <= staleAfter || left <= 0 && engine.ModelOut(nu, hit.HitModel, now) {
				nu.HitUntil, nu.HitModel = hit.HitUntil, hit.HitModel
			}
			us[r.key] = nu
		}
		x := &accts[i]
		switch {
		case r.dead:
			x.RefreshFailures++
			if x.RefreshFailures >= unhealthyAfter && !x.Unhealthy {
				x.Unhealthy = true
				sick = append(sick, x.Key)
			}
		case r.healthy:
			x.RefreshFailures, x.Unhealthy = 0, false
		}
	}
	for k, u := range us { // a refusal can last longer than that, and nobody asks meanwhile
		if why := a.refused(k, now); why != "" && u.Err == "" && now.Sub(u.FetchedAt) >= staleAfter {
			u.Err, u.ReadFailed = why, true
			us[k] = u
		}
	}
	if err := a.Store.SaveUsage(us); err != nil {
		return nil, err
	}
	return sick, a.Store.SaveAccounts(accts)
}

// autoSwitch applies engine.Decide to the fresh readings, then lets Desktop follow if it may.
func (a *App) autoSwitch(ctx context.Context) error {
	accts, err := a.Store.Accounts()
	if err != nil {
		return err
	}
	st, err := a.Store.State()
	if err != nil {
		return err
	}
	us, err := a.Store.Usage()
	if err != nil {
		return err
	}
	set, err := a.Store.Settings()
	if err != nil {
		return err
	}
	var errs []error
	now := a.clock()
	if checkStopped(&st) {
		errs = append(errs, a.updateState(func(s *state.State) { checkStopped(s) }))
	}
	code := set
	code.AutoContinue = a.autoContinues(st, set)
	d := engine.Decide(now, st, code, accts, us)
	switch {
	case d.Switch && now.Sub(a.autoFailAt) < switchRetry: // the last attempt failed
	case d.Switch:
		from := *st.ActiveCode
		a.logf("auto-switch: %s", d.Reason)
		limit, pct := whyLimit(us[from], engine.SwitchPoint(set), now)
		err := a.switchCode(ctx, d.Target, &autoFrom{from, st.LastSwitch, limit, pct}, false)
		if errors.Is(err, errOvertaken) { // the user's word stands
			a.logf("auto-switch skipped: %v", err)
			break
		}
		if err != nil {
			a.autoFailAt = a.clock()
			a.notify("Couldn't switch Claude Code. See baton.log.")
			errs = append(errs, errors.New("auto-switch: "+logText(err))) // the tick's error goes to baton.log
			break
		}
		if after, err := a.Store.State(); err == nil { // a hook may have come or gone since
			st = after
			checkStopped(&st)
		}
		stopped, needed := a.afterSwitch(st, set, us, from, d.Target, now)
		if needed || set.Notifications != state.NotifyImportant {
			text := fmt.Sprintf("Switched Claude Code from %s to %s.%s", a.displayName(from), a.displayName(d.Target), stopped)
			// no way back to an account that is used up
			if a.NotifySwitched == nil || engine.Stopped(us[from], now) || !a.NotifySwitched(text, from, d.Target) {
				a.tell(text)
			}
		}
	case d.NotifyAllExhausted:
		a.logf("all accounts are near their limit")
		msg := "All accounts are near their limit. Staying on " + a.displayName(*st.ActiveCode) + "."
		if _, at := earliestReset(accts, us, engine.SwitchPoint(set), now); !at.IsZero() {
			msg += " Earliest reset: " + clockLabel(at, now) + "."
		}
		a.notify(msg)
		errs = append(errs, a.updateState(func(s *state.State) { s.NotifiedAllExhausted = true }))
	case !d.StayUntil.IsZero():
		if d.StayUntil.Sub(a.stayTold).Abs() > time.Minute { // each reading gives the same reset a little differently
			a.stayTold = d.StayUntil
			a.logf("account %s is out, but has room again at %s: staying", st.ActiveCode.AccountUUID, clockLabel(d.StayUntil, now))
			a.news(a.displayName(*st.ActiveCode) + " has room again at " + clockLabel(d.StayUntil, now) +
				", so baton stays on it. A session stopped by the limit goes on by itself then.")
		}
	case st.NotifiedAllExhausted && st.ActiveCode != nil && !engine.Exhausted(us[*st.ActiveCode], set, now):
		// a target showing up is handled by the switch above; this is the active account's own reset
		a.logf("account %s has room again", st.ActiveCode.AccountUUID)
		a.news(a.displayName(*st.ActiveCode) + " has room again. A session that waits at the limit goes on by itself.")
		errs = append(errs, a.updateState(func(s *state.State) { s.NotifiedAllExhausted = false }))
	}
	if !d.Switch && st.AutoSwitch && st.ActiveCode != nil {
		errs = append(errs, a.warnNearing(accts, st, us, set, now))
	}
	// A session that needs the user may have gone on, once there is room for it again
	over := func(_ string, s state.StoppedSession) bool { return s.Hook == 0 }
	if st.ActiveCode != nil && !engine.Stopped(us[*st.ActiveCode], now) {
		if n := len(st.StoppedSessions); n > 0 {
			if maps.DeleteFunc(st.StoppedSessions, over); len(st.StoppedSessions) < n {
				errs = append(errs, a.updateState(func(s *state.State) { maps.DeleteFunc(s.StoppedSessions, over) }))
			}
		}
	}
	if ctx.Err() == nil { // else baton quit meanwhile; the switch stays pending for the next start
		errs = append(errs, a.decideDesktop(accts, us, set, now))
		_, _, err = a.TryDesktop(ctx, false)
	}
	return errors.Join(append(errs, err)...)
}

// autoContinues reports whether baton may count on auto-continue for Claude Code. What becomes of the sessions known to have
// stopped, their hooks say (engine.Wakes). With none, it is enough that everything is set up: the hook is there, and Claude
// Code doesn't ask about the new account first.
func (a *App) autoContinues(st state.State, set state.Settings) bool {
	return set.AutoContinue && (len(st.StoppedSessions) > 0 || sessionsGoOn() && doctor.ClaudeHooks(a.DoctorEnv()).OK)
}

// afterSwitch says what becomes of a session that has stopped at a limit of from, now that Claude Code is on to, and
// whether the user is needed for one. It says nothing when its hook would have noted such a session and there is none: a
// chat in Desktop, or another computer, can use up the account as well.
func (a *App) afterSwitch(st state.State, set state.Settings, us map[state.AccountKey]state.Usage, from, to state.AccountKey, now time.Time) (text string, needed bool) {
	const message, itself = " A session stopped by the limit goes on when you send it a message.", " A session stopped by the limit goes on by itself."
	out := func(model string) string { // to has no room for it, or ""
		if model == "" || engine.HasRoom(us[to], model, now) {
			return ""
		}
		return " A session stopped by the limit needs another model: " + a.displayName(to) + " is out of " + model + " too."
	}
	auto := a.autoContinues(st, set)
	if len(st.StoppedSessions) == 0 {
		if auto {
			return "", false
		}
		return cmp.Or(out(engine.StoppedModel(us[from], now)), message), engine.Stopped(us[from], now)
	}
	for _, s := range st.StoppedSessions { // when they differ, what the user can do something about counts
		if other := out(s.Model); other != "" {
			text = other
		} else if !auto || s.Hook == 0 || s.Asks {
			return message, true
		}
	}
	return cmp.Or(text, itself), text != ""
}

// decideDesktop makes a Desktop switch pending when Desktop is on another account than Claude Code and runs out there.
func (a *App) decideDesktop(accts []state.Account, us map[state.AccountKey]state.Usage, set state.Settings, now time.Time) error {
	st, err := a.Store.State() // read again: Claude Code may have switched just now, and Desktop follows it then
	if err != nil || st.ActiveDesktop == nil || noDesktop() {
		return err
	}
	saved := slices.Clone(accts)
	for i, x := range accts {
		saved[i].HasDesktop = savedDesktop(accts, x.Key) // a saved login can have ended since
	}
	if _, ok := engine.DecideDesktop(now, st, set, saved, us); !ok {
		return nil
	}
	return a.updateState(func(s *state.State) {
		if to, ok := engine.DecideDesktop(now, *s, set, saved, us); ok { // still: the user may have switched
			a.logf("auto-switch: Claude Desktop's account %s is nearly full", s.ActiveDesktop.AccountUUID)
			if s.PendingDesktop == nil {
				s.PendingSince = time.Now()
			}
			s.PendingDesktop, s.PendingReason, s.NoticeSince = &to, "", time.Time{}
		}
	})
}

// warnNearing tells you, once for each window of each limit, that the active account is close to the switch point, and
// where baton will go. When several get close at once it is one message.
func (a *App) warnNearing(accts []state.Account, st state.State, us map[state.AccountKey]state.Usage, set state.Settings, now time.Time) error {
	cur := *st.ActiveCode
	warned := map[string]time.Time{}
	if st.WarnedAccount != nil && *st.WarnedAccount == cur {
		maps.Copy(warned, st.Warned)
	}
	near := engine.Nearing(us[cur], set, now)
	i := slices.IndexFunc(near, func(w engine.Window) bool { return !now.Before(warned[w.Name]) })
	if i < 0 {
		return nil
	}
	w := near[i]
	for _, x := range near {
		if warned[x.Name] = x.ResetsAt; x.ResetsAt.IsZero() {
			warned[x.Name] = now.Add(time.Hour)
		}
	}
	msg := fmt.Sprintf("%s is at %.0f%% of its %s limit. ", a.displayName(cur), w.Pct, w.Name)
	if next, ok := engine.Next(accts, us, cur, engine.SwitchPoint(set).Under(set.HysteresisPct), now, set); ok {
		a.news(msg + fmt.Sprintf("baton moves Claude Code to %s at %g%%.", a.displayName(next), w.Full))
	} else {
		a.notify(msg + "Every other account is nearly full too.")
	}
	return a.updateState(func(s *state.State) { s.WarnedAccount, s.Warned = &cur, warned })
}

// earliestReset is when the first account gets room again: per account, the last reset among its limits that are full by
// p at now. Zero when no reset time is known.
func earliestReset(accts []state.Account, us map[state.AccountKey]state.Usage, p engine.Point, now time.Time) (k state.AccountKey, first time.Time) {
	for _, x := range accts {
		if x.Disabled || x.Unhealthy {
			continue
		}
		var at time.Time
		for _, w := range p.Windows(us[x.Key], now) {
			if w.Pct >= w.Full && w.ResetsAt.After(at) {
				at = w.ResetsAt
			}
		}
		if !at.IsZero() && (first.IsZero() || at.Before(first)) {
			k, first = x.Key, at
		}
	}
	return k, first
}

// clockLabel is t as local "15:04" when it is today, else "Dec 8 20:00".
func clockLabel(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// peopleErr names an account for the user, while baton.log gets logText, which names it by uuid only.
type peopleErr struct{ text, logText string }

func (e peopleErr) Error() string { return e.text }

// logText is err as baton.log may show it.
func logText(err error) string {
	if pe := (peopleErr{}); errors.As(err, &pe) {
		return pe.logText
	}
	return err.Error()
}

// Report logs a failed menu action and tells the user; the error texts are written for people.
func (a *App) Report(action string, err error) {
	a.logf("%s: %s", action, logText(err))
	a.tell(err.Error())
}

func LogPath() string { return filepath.Join(paths.Home(), "baton.log") }

// LogToFile sends this process's log lines to baton.log: the daemon's, and CLI commands' whose work the daemon
// would log.
func (a *App) LogToFile() { a.logger = log.New(logFile(LogPath()), "", log.LstdFlags) }

// logf writes an event or error to baton.log. Callers pass ids and error texts only: never tokens, cookies,
// emails or chat text.
func (a *App) logf(format string, args ...any) {
	if a.logger != nil {
		a.logger.Printf(format, args...)
	}
}

// logFile appends to path, moving it to path.1 once it passes ~1 MB. It reopens per write; writes are rare.
type logFile string

func (p logFile) Write(b []byte) (int, error) {
	if fi, err := os.Stat(string(p)); err == nil && fi.Size() > logCap {
		os.Rename(string(p), string(p)+".1")
	}
	f, err := os.OpenFile(string(p), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Write(b)
}
