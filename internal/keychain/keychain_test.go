package keychain

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUseStdinBoundary(t *testing.T) {
	if !useStdin(strings.Repeat("x", 4094) + "\n") {
		t.Error("4095-byte line must go over stdin")
	}
	if useStdin(strings.Repeat("x", 4095) + "\n") {
		t.Error("4096-byte line must go over argv")
	}
}

func TestParsePassword(t *testing.T) {
	for in, want := range map[string]string{ // shapes captured from /usr/bin/security -g
		"password: \"plain{\"a\":1}\"\nkeychain: \"x\"\n":                         `plain{"a":1}`,
		"password: 0x7B226E223A22636166C3A9227D  \"{\"n\":\"caf\\303\\251\"}\"\n": `{"n":"café"}`,
		"password: 0x61620A6364  \"ab\\012cd\"\n":                                 "ab\ncd",
		"password: \nkeychain: \"x\"\n":                                           "",
	} {
		got, err := parsePassword([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"keychain: \"x\"\n", "password: 0xZZ  \"\"\n", "password: what\n"} {
		if _, err := parsePassword([]byte(bad)); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

// BATON_LIVE=1: a failed write (forced through the truncating stdin path) restores the old value, or removes a new item.
func TestLiveSystemSetRestoresOnBadWrite(t *testing.T) {
	if os.Getenv("BATON_LIVE") != "1" {
		t.Skip("BATON_LIVE not set")
	}
	kc := System()
	const svc, acct = "baton-selftest-restore", "selftest"
	defer kc.Delete(svc, acct)
	orig := useStdin
	defer func() { useStdin = orig }()
	big := bytes.Repeat([]byte("a"), 3000)

	if err := kc.Set(svc, acct, []byte("previous")); err != nil {
		t.Fatal(err)
	}
	useStdin = func(string) bool { return true }
	if err := kc.Set(svc, acct, big); err == nil {
		t.Fatal("truncating write reported success")
	}
	if got, err := kc.Get(svc, acct); err != nil || string(got) != "previous" {
		t.Fatalf("not restored: %d bytes, %v", len(got), err)
	}

	useStdin = orig
	kc.Delete(svc, acct)
	useStdin = func(string) bool { return true }
	if err := kc.Set(svc, acct, big); err == nil {
		t.Fatal("truncating write reported success")
	}
	if _, err := kc.Get(svc, acct); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad new item left behind: %v", err)
	}
}

// A Keychain prompt nobody answers must not hang baton.
func TestSecurityTimesOut(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "security")
	os.WriteFile(stub, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700)
	oldSec, oldLimit := security, limit
	t.Cleanup(func() { security, limit = oldSec, oldLimit })
	security, limit = stub, 200*time.Millisecond
	start := time.Now()
	_, err := System().Get("s", "a")
	if err == nil || errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), errTimeout.Error()) || time.Since(start) > 10*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}
