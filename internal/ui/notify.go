// Package ui is baton's menu bar and notifications. It stays thin: labels and decisions live in internal/app.
package ui

import "os/exec"

// Notify shows a notification titled "baton": native when running from the .app bundle, else through osascript.
func Notify(text string) {
	if hasBundle() {
		nativeNotify("baton", text)
		return
	}
	// The text travels as an argument ("--" ends osascript's options), never as AppleScript or shell source.
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display notification (item 1 of argv) with title "baton"`,
		"-e", "end run", "--", text).Run()
}

// Alert shows a dialog titled "baton" and waits until it is closed. The text travels as an argument, like Notify's.
func Alert(text string) {
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display alert "baton" message (item 1 of argv)`,
		"-e", "end run", "--", text).Run()
}
