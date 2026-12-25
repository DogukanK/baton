package ui

import "C"

import "sync/atomic"

// batonNoticeButton is called on the main thread when the user clicks a button of a notification.
//
//export batonNoticeButton
func batonNoticeButton(button, info *C.char) {
	if f := noticeButton.Load(); f != nil {
		go (*f)(C.GoString(button), C.GoString(info))
	}
}

// hotkey runs when the user presses the shortcut.
var hotkey atomic.Pointer[func()]

//export batonHotkey
func batonHotkey() {
	if f := hotkey.Load(); f != nil {
		go (*f)()
	}
}
