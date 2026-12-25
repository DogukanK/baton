// Package ui is baton's menu bar and notifications. It stays thin: labels and decisions live in internal/app.
package ui

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"

	"github.com/DogukanK/baton/internal/app"
)

// Notify shows a notification titled "baton": native when running from the .app bundle, else through osascript.
func Notify(text string) {
	if hasBundle() {
		nativeNotify("baton", text, "")
		return
	}
	// The text travels as an argument ("--" ends osascript's options), never as AppleScript or shell source.
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display notification (item 1 of argv) with title "baton"`,
		"-e", "end run", "--", text).Run()
}

// desktopButton runs when the user clicks a button of the notice about a Desktop switch: switch now, or else later.
var desktopButton atomic.Pointer[func(now bool)]

// NotifyDesktop is Notify with buttons for what the menu offers while a Desktop switch waits: to do it now, and one
// titled later. Only the .app bundle can have them; without it nothing is shown and it returns false.
func NotifyDesktop(text, later string) bool {
	if !hasBundle() {
		return false
	}
	nativeNotify("baton", text, later)
	return true
}

// Alert shows a dialog titled "baton" and waits until it is closed. The text travels as an argument, like Notify's.
func Alert(text string) {
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display alert "baton" message (item 1 of argv)`,
		"-e", "end run", "--", text).Run()
}

// AskKeepSessions asks app.KeepSessionsQuestion in a dialog, which ctx's end closes. No button is the default: the
// dialog can come up while the user is typing, and Return must not answer it.
func AskKeepSessions(ctx context.Context) (on, ok bool) {
	const yes, no = "Keep Them Going", "Ask Each Time"
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", "on run argv",
		"-e", `return button returned of (display dialog (item 1 of argv) with title "baton" buttons {item 2 of argv, item 3 of argv})`,
		"-e", "end run", "--", app.KeepSessionsQuestion, no, yes).Output()
	answer := strings.TrimSpace(string(out))
	return answer == yes, err == nil && (answer == yes || answer == no)
}
