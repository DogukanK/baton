// Package paths resolves the on-disk locations baton touches, with env overrides for tests.
package paths

import (
	"os"
	"path/filepath"
)

func Home() string {
	if v := os.Getenv("BATON_HOME"); v != "" {
		return v
	}
	return filepath.Join(userHome(), ".baton")
}

func ClaudeHome() string {
	if v := os.Getenv("BATON_CLAUDE_HOME"); v != "" {
		return v
	}
	return filepath.Join(userHome(), ".claude")
}

func ClaudeJSON() string {
	if v := os.Getenv("BATON_CLAUDE_JSON"); v != "" {
		return v
	}
	return filepath.Join(userHome(), ".claude.json")
}

func DesktopDir() string {
	if v := os.Getenv("BATON_DESKTOP_DIR"); v != "" {
		return v
	}
	return filepath.Join(userHome(), "Library", "Application Support", "Claude")
}

// DesktopInfoPlist is Claude Desktop's Info.plist, which holds its version.
func DesktopInfoPlist() string {
	if v := os.Getenv("BATON_DESKTOP_PLIST"); v != "" {
		return v
	}
	return "/Applications/Claude.app/Contents/Info.plist"
}

// DesktopLog is where Claude Desktop logs what it does.
func DesktopLog() string {
	if v := os.Getenv("BATON_DESKTOP_LOG"); v != "" {
		return v
	}
	return filepath.Join(userHome(), "Library", "Logs", "Claude", "main.log")
}

func userHome() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}
