package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DogukanK/baton/internal/paths"
)

func writeHook(t *testing.T, name, script string, mode os.FileMode) {
	t.Helper()
	dir := filepath.Join(paths.Home(), "hooks")
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), mode); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchHooksGetUUIDs(t *testing.T) {
	e := newSwitchEnv(t)
	out := filepath.Join(e.dir, "hook.out")
	for _, name := range []string{"pre-switch", "post-switch"} {
		writeHook(t, name, `echo "`+name+` $BATON_FROM $BATON_TO $BATON_KIND" >> `+out+"\n", 0o700)
	}
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	want := "pre-switch " + acctA + " " + acctB + " code\npost-switch " + acctA + " " + acctB + " code\n"
	if string(b) != want {
		t.Fatalf("hooks saw %q, want %q", b, want)
	}
	// already on B: no switch, no hooks
	os.Remove(out)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("hooks ran without a switch")
	}
}

func TestPreSwitchHookAborts(t *testing.T) {
	e := newSwitchEnv(t)
	post := filepath.Join(e.dir, "post.out")
	writeHook(t, "pre-switch", "exit 3\n", 0o700)
	writeHook(t, "post-switch", "touch "+post+"\n", 0o700)
	err := e.a.SwitchCode(context.Background(), keyB)
	if err == nil || !strings.Contains(err.Error(), "pre-switch") {
		t.Fatalf("err = %v, want the pre-switch hook named", err)
	}
	if st := e.state(t); *st.ActiveCode != keyA {
		t.Fatalf("active = %v, want A", st.ActiveCode)
	}
	if _, err := os.Stat(post); err == nil {
		t.Fatal("post-switch ran after an aborted switch")
	}
}

func TestPreSwitchHookTimeout(t *testing.T) {
	e := newSwitchEnv(t)
	old := hookTimeout
	hookTimeout = 200 * time.Millisecond
	t.Cleanup(func() { hookTimeout = old })
	writeHook(t, "pre-switch", "sleep 30 & wait\n", 0o700) // the child holds the output pipe too
	start := time.Now()
	err := e.a.SwitchCode(context.Background(), keyB)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("hook blocked for %s", d)
	}
}

func TestNonExecutableHookIgnored(t *testing.T) {
	e := newSwitchEnv(t)
	writeHook(t, "pre-switch", "exit 1\n", 0o600)
	if err := e.a.SwitchCode(context.Background(), keyB); err != nil {
		t.Fatal(err)
	}
	if st := e.state(t); *st.ActiveCode != keyB {
		t.Fatalf("active = %v, want B", st.ActiveCode)
	}
}
