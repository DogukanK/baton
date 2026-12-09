package main

import "testing"

func TestPathHint(t *testing.T) {
	want := "Its folder is not on your PATH. To use the baton command, run this, then open a new Terminal window:\n" +
		"  echo 'export PATH=\"$HOME/.local/bin:$PATH\"' >> ~/.zprofile\n"
	if got := pathHint("/Users/me/.local/bin", "/Users/me"); got != want {
		t.Fatalf("got %q", got)
	}
}
