// Package app holds baton's commands; the CLI and the menu bar daemon both call into it.
package app

import (
	"context"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/engine"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/state"
)

type App struct {
	Store  *state.Store
	KC     keychain.Keychain
	Client *oauth.Client

	Notify func(text string) // nil-safe: use a.notify
	// NotifyDesktop shows a notice about a Desktop switch with buttons to do it now or to postpone it. Nil, or false
	// from it: there are no buttons, and the notice goes to Notify.
	NotifyDesktop func(text string) bool
	Desktop       desktop.Process
	// AskKeepSessions asks KeepSessionsQuestion and waits for the answer; ok is false without one. Nil: never ask.
	AskKeepSessions func(ctx context.Context) (on, ok bool)

	mu             sync.Mutex
	ticking        sync.Mutex   // held by each daemon tick; ImportFromMenu and InstallUpdate hold it to pause the loop. Taken before busy
	busy           sync.RWMutex // read-held by Work; RunDaemon takes it to wait for all of it. Never nested. Taken before the store lock
	quitting       bool         // guarded by busy: the menu is gone, so Work starts nothing more
	updating       sync.Mutex   // held by InstallUpdate: one update at a time
	updated        atomic.Bool  // an update is in place but this baton hasn't restarted into it; only the restart is left
	offer          *state.AccountKey
	wantChats      bool                             // the next menu build fetches chats; set by WantChats and OfferHandoff
	chatsLoading   bool                             // MenuChats' fetch is running
	notified       map[string]time.Time             // last time each notification text was shown
	logger         *log.Logger                      // set by LogToFile; nil means no log
	unsaved        map[state.AccountKey]oauth.Creds // refreshed logins whose Keychain save failed; retried first
	lastRecoverErr string                           // the interrupted-switch error followLive last logged, so it logs a stuck one once
	lastLoginErr   string                           // the login-mismatch error followLive last logged, for the same reason
	learned        learnedLogin                     // what the server said about the last login learnLogin asked about
	loginSeen      loginPair                        // the login mismatch the previous tick saw; zero when it saw none
	loginFixes     map[loginPair][]time.Time        // the daemon's repairs of each login mismatch in the last hour
	keepErr        string                           // the askKeepSessions error the loop last logged, so it logs a lasting one once
	keepAsked      bool                             // askKeepSessions has asked since the start; only the poll goroutine touches it
	autoFailAt     time.Time                        // last failed auto-switch; only the poll goroutine touches it
	stayTold       time.Time                        // the reset the user was last told baton stays for; same goroutine
	fetch          map[state.AccountKey]fetchSched  // per-account usage schedule and 429 backoff
	chatCache      map[state.AccountKey]chatCacheEntry
	chatClient     func(cookies map[string]string) *chats.Client                                         // test seam; nil means chats.NewClient
	copyToClip     func(text string) error                                                               // test seam; nil means pbcopy
	front          func() (bool, error)                                                                  // test seam; nil means desktop.Frontmost
	idle           func() (time.Duration, error)                                                         // test seam; nil means engine.InputIdle
	swap           func(kc keychain.Keychain, from, to state.AccountKey, toAccount map[string]any) error // test seam; nil means codeauth.Swap
	run            func(name string, args ...string) ([]byte, error)                                     // test seam; nil means runCmd's exec
	now            func() time.Time                                                                      // test seam; nil means time.Now
	userHome       string                                                                                // test seam; "" means os.UserHomeDir
	binDirs        []string                                                                              // test seam; nil means cliDirs' defaults
	notice         time.Duration                                                                         // Desktop switch notice; New sets engine.DesktopNotice, tests leave 0
	version        string                                                                                // the running build, like "v1.2.3"; "dev" never updates

	quit     context.Context // guarded by busy: done once baton is quitting; nil outside the daemon
	prunedAt time.Time       // last pruneOld; only RunDaemon, then the poll goroutine, touch it

	updateTransport http.RoundTripper // test seam; nil means http.DefaultTransport
	appPath         string            // test seam; "" means the bundle this process runs from
	restartGrace    time.Duration     // how long launchd gets to end this process after an update; tests leave 0
}

type chatCacheEntry struct {
	at    time.Time
	convs []chats.Conversation
	err   error
}

// New wires the real Keychain, oauth endpoints and ~/.baton.
func New(version string) (*App, error) {
	st, err := state.Open()
	if err != nil {
		return nil, err
	}
	return &App{Store: st, KC: keychain.System(), Client: oauth.New(version), Desktop: desktop.SystemProcess(), notice: engine.DesktopNotice, version: version, restartGrace: restartGrace}, nil
}

func NewForTest(st *state.Store, kc keychain.Keychain, c *oauth.Client) *App {
	return &App{Store: st, KC: kc, Client: c}
}
