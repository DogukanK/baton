package keychain

import "sync"

// Fake is an in-memory Keychain, safe for concurrent use.
type Fake struct {
	mu sync.Mutex
	m  map[[2]string][]byte
}

func NewFake() *Fake { return &Fake{m: map[[2]string][]byte{}} }

func (f *Fake) Get(service, account string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[[2]string{service, account}]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (f *Fake) Set(service, account string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[[2]string{service, account}] = append([]byte(nil), data...)
	return nil
}

func (f *Fake) Delete(service, account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.m[[2]string{service, account}]; !ok {
		return ErrNotFound
	}
	delete(f.m, [2]string{service, account})
	return nil
}

// Keys lists stored (service, account) pairs, for test assertions.
func (f *Fake) Keys() [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ks [][2]string
	for k := range f.m {
		ks = append(ks, k)
	}
	return ks
}
