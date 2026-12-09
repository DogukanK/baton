package keychain

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"
)

func TestFake(t *testing.T) {
	f := NewFake()
	if _, err := f.Get("s", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	f.Set("s", "a", []byte("1"))
	f.Set("s", "a", []byte("2"))
	if v, _ := f.Get("s", "a"); string(v) != "2" {
		t.Fatal(string(v))
	}
	f.Delete("s", "a")
	if err := f.Delete("s", "a"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// BATON_LIVE=1: round-trips a throwaway item in the real Keychain and cleans up.
func TestLiveSystemRoundTrip(t *testing.T) {
	if os.Getenv("BATON_LIVE") != "1" {
		t.Skip("BATON_LIVE not set")
	}
	kc := System()
	const svc, acct = "baton-selftest", "selftest"
	defer kc.Delete(svc, acct)
	want := []byte(`{"k":"v","n":"line\nbreak","u":"café"}`) // backslash and non-ASCII come back from -g as hex
	if err := kc.Set(svc, acct, want); err != nil {
		t.Fatal(err)
	}
	if err := kc.Set(svc, acct, want); err != nil { // -U update in place
		t.Fatal(err)
	}
	got, err := kc.Get(svc, acct)
	if err != nil || string(got) != string(want) {
		t.Fatalf("get: %q %v", got, err)
	}
	if err := kc.Delete(svc, acct); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.Get(svc, acct); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := kc.Set(svc, "bad\"acct", want); err == nil {
		t.Fatal("quote must be rejected")
	}
}

// BATON_LIVE=1: a ~64 KB value (Claude Code's real blob is ~32 KB) must survive one `security -i` stdin line.
func TestLiveSystemLargeValue(t *testing.T) {
	if os.Getenv("BATON_LIVE") != "1" {
		t.Skip("BATON_LIVE not set")
	}
	kc := System()
	const svc, acct = "baton-selftest-large", "selftest"
	defer kc.Delete(svc, acct)
	buf := make([]byte, 32<<10)
	rand.Read(buf)
	want := []byte(hex.EncodeToString(buf)) // printable: `find-generic-password -w` hex-dumps binary values
	if err := kc.Set(svc, acct, want); err != nil {
		t.Fatal(err)
	}
	got, err := kc.Get(svc, acct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("round trip mismatch: got %d bytes, want %d", len(got), len(want))
	}
	if err := kc.Delete(svc, acct); err != nil {
		t.Fatal(err)
	}
}
