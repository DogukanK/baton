package ui

import "C"

// batonNoticeButton is called on the main thread when the user clicks a button of a notification.
//
//export batonNoticeButton
func batonNoticeButton(button, info *C.char) {
	if f := noticeButton.Load(); f != nil {
		go (*f)(C.GoString(button), C.GoString(info))
	}
}
