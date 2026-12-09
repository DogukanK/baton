package codeauth

import (
	"errors"
	"io/fs"
	"os"
	"sync"
	"time"
)

// proper-lockfile parameters Claude Code uses: a lock is a directory, stale after 60s, refreshed every 5s.
const (
	lockStale = 60 * time.Second
	lockTouch = 5 * time.Second
	lockPoll  = 50 * time.Millisecond
)

var ErrLockTimeout = errors.New("timed out waiting for Claude Code lock")

// AcquireProperLock takes a proper-lockfile style lock at dir, waiting up to wait.
func AcquireProperLock(dir string, wait time.Duration) (release func(), err error) {
	deadline := time.Now().Add(wait)
	for {
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if fi, err := os.Stat(dir); err == nil && time.Since(fi.ModTime()) > lockStale {
			// holder died; same race as proper-lockfile's own stale break. If removal fails, keep honoring wait.
			if os.Remove(dir) == nil {
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, ErrLockTimeout
		}
		time.Sleep(lockPoll)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(lockTouch)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				os.Chtimes(dir, now, now)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-stopped
			os.Remove(dir)
		})
	}, nil
}
