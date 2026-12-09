package desktop

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVersionReadsPlist(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Info.plist")
	os.WriteFile(p, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>18.35363.2</string></dict></plist>`), 0o600)
	if v, err := Version(p); err != nil || v != "18.35363.2" {
		t.Fatalf("Version = %q %v", v, err)
	}
	if _, err := Version(filepath.Join(t.TempDir(), "missing.plist")); err == nil {
		t.Fatal("missing plist: want error")
	}
}

func TestUntested(t *testing.T) {
	for v, want := range map[string]bool{
		"18.35363.2": false, "18.99999.0": false, "18": false, "17.1.0": false,
		"19.0.0": true, "19": true, "beta": true, "": true,
	} {
		if got := Untested(v); got != want {
			t.Errorf("Untested(%q) = %v, want %v", v, got, want)
		}
	}
}
