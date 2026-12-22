package state

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// Lock takes a blocking exclusive flock on state.lock; call the returned func to release.
func (s *Store) Lock() (unlock func(), err error) {
	s.mu.Lock()
	release, _, err := s.flock("state.lock", syscall.LOCK_EX)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	return sync.OnceFunc(func() { release(); s.mu.Unlock() }), nil
}

// TryLock takes an exclusive flock on <name> in the baton home without waiting; ok is false when another holder has it.
func (s *Store) TryLock(name string) (unlock func(), ok bool, err error) {
	return s.flock(name, syscall.LOCK_EX|syscall.LOCK_NB)
}

func (s *Store) flock(name string, how int) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var once sync.Once
	return func() { once.Do(func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }) }, true, nil
}
