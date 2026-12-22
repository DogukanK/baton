package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// mainThreadFrontend is the menu bar as systray does it on macOS: Refresh waits for the main thread, which only
// answers while Run is running.
type mainThreadFrontend struct {
	calls chan chan struct{}
	quit  chan struct{}
}

func newMainThreadFrontend() *mainThreadFrontend {
	return &mainThreadFrontend{calls: make(chan chan struct{}), quit: make(chan struct{})}
}

func (f *mainThreadFrontend) Run(context.Context) {
	for {
		select {
		case c := <-f.calls:
			close(c)
		case <-f.quit:
			return
		}
	}
}

func (f *mainThreadFrontend) Refresh() {
	c := make(chan struct{})
	f.calls <- c
	<-c
}

// runDaemon starts the daemon with fe and returns the channel its end is reported on.
func runDaemon(a *App, fe Frontend) chan error {
	ret := make(chan error, 1)
	go func() { ret <- a.RunDaemon(context.Background(), fe) }()
	return ret
}

func TestQuitDuringTickWaitsForTheTickButNotTheMenu(t *testing.T) {
	e := newSwitchEnv(t)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.WriteHeader(500)
	}))
	defer srv.Close()
	e.a.Client.HTTP, e.a.Client.APIBase = srv.Client(), srv.URL
	// the real client gives up when quitting cancels the poll; hold the tick on something that doesn't
	inIdle, idleGo := make(chan struct{}), make(chan struct{})
	e.a.idle = func() (time.Duration, error) { close(inIdle); <-idleGo; return 0, nil }
	e.pendingB(t)

	fe := newMainThreadFrontend()
	ret := runDaemon(e.a, fe)
	<-started
	close(release)
	<-inIdle
	close(fe.quit) // Quit baton, in the middle of the tick's Desktop attempt
	select {
	case <-ret:
		t.Fatal("quit cut off a tick")
	case <-time.After(100 * time.Millisecond):
	}
	close(idleGo)
	select {
	case err := <-ret:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("quit during a tick hangs")
	}
	unlock, ok, err := e.a.Store.TryLock("daemon.lock")
	if err != nil || !ok {
		t.Fatalf("daemon.lock still held: %v", err)
	}
	unlock()
}

func TestQuitWaitsForWorkFromTheMenu(t *testing.T) {
	e := newEnv(t)
	fe := newMainThreadFrontend()
	ret := runDaemon(e.a, fe)
	started, release := make(chan struct{}), make(chan struct{})
	finished := false
	go func() {
		e.a.Work(func() error { close(started); <-release; finished = true; return nil })
		fe.Refresh() // like every menu action; never answered once the menu is gone
	}()
	<-started
	close(fe.quit)
	select {
	case <-ret:
		t.Fatal("quit cut off a menu action")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-ret:
	case <-time.After(5 * time.Second):
		t.Fatal("quit hangs on the menu action's refresh")
	}
	if !finished {
		t.Fatal("returned before the action finished")
	}
	if err := e.a.Work(func() error { t.Error("work started after quit"); return nil }); err != errQuitting {
		t.Fatalf("Work after quit = %v", err)
	}
}
