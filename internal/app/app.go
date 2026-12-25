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
	"github.com/DogukanK/baton/internal/doctor"
	"github.com/DogukanK/baton/internal/keychain"
	"github.com/DogukanK/baton/internal/oauth"
	"github.com/DogukanK/baton/internal/state"
)

type App struct {
	Store  *state.Store
	KC     keychain.Keychain
	Client *oauth.Client

	Notify func(text string) // nil-safe: use a.notify
	// NotifyDesktop shows a notice about a Desktop switch with a button to do it now and one, titled later, to postpone
	// it. Nil, or false from it: there are no buttons, and the notice goes to Notify.
	NotifyDesktop func(text, later string) bool
	// NotifySignIn shows a notice about an account that needs a new login, with a button for that. Nil, or false from it:
	// like NotifyDesktop.
	NotifySignIn func(text string, k state.AccountKey) bool
	// NotifySwitched shows a notice about an automatic switch, with a button that calls SwitchBack. Nil, or false from it:
	// like NotifyDesktop.
	NotifySwitched func(text string, from, to state.AccountKey) bool
	Desktop        desktop.Process
	// AskKeepSessions asks KeepSessionsQuestion and waits for the answer; ok is false without one. Nil: never ask.
	AskKeepSessions func(ctx context.Context) (on, ok bool)

	checks         []doctor.Check // the last RunChecks; guarded by mu
	checked        time.Time      // when that was; guarded by mu
	checking       bool           // one is running; guarded by mu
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
	deadLive       map[state.AccountKey]bool        // see diedLive
	loginSeen      loginPair                        // the login mismatch the previous tick saw; zero when it saw none
	loginFixes     map[loginPair][]time.Time        // the daemon's repairs of each login mismatch in the last hour
	keepErr        string                           // the askKeepSessions error the loop last logged, so it logs a lasting one once
	mistake        string                           // what the user was last told about settings.json; only Tick touches it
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
	return &App{Store: st, KC: keychain.System(), Client: oauth.New(version), Desktop: desktop.SystemProcess(), version: version, restartGrace: restartGrace}, nil
}

func NewForTest(st *state.Store, kc keychain.Keychain, c *oauth.Client) *App {
	return &App{Store: st, KC: kc, Client: c}
}
