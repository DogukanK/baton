package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPathHint(t *testing.T) {
	want := "Its folder is not on your PATH. To use the baton command, run this, then open a new Terminal window:\n" +
		"  echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.zprofile\n"
	if got := pathHint("/Users/me/.local/bin", "/Users/me"); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestShellPathDoesNotWaitForBackgroundJobs(t *testing.T) {
	sh := filepath.Join(t.TempDir(), "sh")
	// a shell whose startup file prints and leaves a job behind that holds on to stdout
	if err := os.WriteFile(sh, []byte("#!/bin/sh\nsleep 8 &\necho welcome\nPATH=/from/rc:/bin\neval \"$2\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", sh)
	start := time.Now()
	if got := shellPath(); got != "/from/rc:/bin" {
		t.Fatalf("PATH = %q", got)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
}
