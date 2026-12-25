// Package ui is baton's menu bar and notifications. It stays thin: labels and decisions live in internal/app.
package ui

import (
	"context"
	"os/exec"
	"strings"
	"sync/atomic"

	"github.com/DogukanK/baton/internal/app"
	"github.com/DogukanK/baton/internal/state"
)

// Notify shows a notification titled "baton": native when running from the .app bundle, else through osascript.
func Notify(text string) {
	text = tr(text)
	if hasBundle() {
		nativeNotify("baton", text, "", "")
		return
	}
	// The text travels as an argument ("--" ends osascript's options), never as AppleScript or shell source.
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display notification (item 1 of argv) with title "baton"`,
		"-e", "end run", "--", text).Run()
}

// noticeButton runs when the user clicks a button of a notification: which one, and the info the notification had.
var noticeButton atomic.Pointer[func(button, info string)]

// The buttons, and what kind of notification has them. notify_darwin.go has them too.
const (
	nowButton    = "now"
	laterButton  = "later"
	signInButton = "sign-in"
	backButton   = "back"

	desktopNotice  = "desktop-switch"
	signInNotice   = "sign-in"
	switchedNotice = "switched"
)

// NotifyDesktop is Notify with buttons for what the menu offers while a Desktop switch waits: to do it now, and one
// titled later. Only the .app bundle can have them; without it nothing is shown and it returns false.
func NotifyDesktop(text, later string) bool {
	if !hasBundle() {
		return false
	}
	watchButtons(later)
	nativeNotify("baton", tr(text), desktopNotice, "")
	return true
}

// NotifySignIn is Notify with a button to give account k a new login. It returns false like NotifyDesktop.
func NotifySignIn(text string, k state.AccountKey) bool {
	if !hasBundle() {
		return false
	}
	key, _ := k.MarshalText() // never fails
	nativeNotify("baton", tr(text), signInNotice, string(key))
	return true
}

// NotifySwitched is Notify with a button that undoes the switch from one account to the other. It returns false like
// NotifyDesktop.
func NotifySwitched(text string, from, to state.AccountKey) bool {
	if !hasBundle() {
		return false
	}
	f, _ := from.MarshalText() // never fails
	t, _ := to.MarshalText()
	nativeNotify("baton", tr(text), switchedNotice, string(f)+" "+string(t))
	return true
}

// Alert shows a dialog titled "baton" and waits until it is closed. The text travels as an argument, like Notify's.
func Alert(text string) {
	exec.Command("/usr/bin/osascript", "-e", "on run argv", "-e", `display alert "baton" message (item 1 of argv)`,
		"-e", "end run", "--", tr(text)).Run()
}

// AskKeepSessions asks app.KeepSessionsQuestion in a dialog, which ctx's end closes. No button is the default: the
// dialog can come up while the user is typing, and Return must not answer it.
func AskKeepSessions(ctx context.Context) (on, ok bool) {
	yes, no := tr("Keep Them Going"), tr("Ask Each Time")
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", "on run argv",
		"-e", `return button returned of (display dialog (item 1 of argv) with title "baton" buttons {item 2 of argv, item 3 of argv})`,
		"-e", "end run", "--", tr(app.KeepSessionsQuestion), no, yes).Output()
	answer := strings.TrimSpace(string(out))
	return answer == yes, err == nil && (answer == yes || answer == no)
}
