package ui

import "C"

// batonDesktopButton is called on the main thread when the user clicks a button of the notice about a Desktop switch.
//
//export batonDesktopButton
func batonDesktopButton(now C.int) {
	if f := desktopButton.Load(); f != nil {
		go (*f)(now != 0)
	}
}
