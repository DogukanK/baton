package ui

// #include "settings_darwin.h"
import "C"

import (
	"encoding/json"
	"sync/atomic"
	"unsafe"

	"github.com/DogukanK/baton/internal/app"
)

// settingsAct runs when the user changes something in the Settings window or clicks a button there: name is the
// app.SettingsRow's. It is called on the main thread, in the order of the clicks, and must not wait.
var settingsAct atomic.Pointer[func(name, value string)]

// settingsCheck tells people what is wrong with a value they typed there, or "".
var settingsCheck atomic.Pointer[func(name, value string) string]

//export batonSettingsAct
func batonSettingsAct(name, value *C.char) {
	if f := settingsAct.Load(); f != nil {
		(*f)(C.GoString(name), C.GoString(value))
	}
}

//export batonSettingsCheck
func batonSettingsCheck(name, value *C.char) *C.char {
	wrong := ""
	if f := settingsCheck.Load(); f != nil {
		wrong = (*f)(C.GoString(name), C.GoString(value))
	}
	return C.CString(wrong)
}

// updateSettings gives the Settings window what to show, whether it is open or not.
func updateSettings(tabs []app.SettingsTab) {
	words := map[string]string{} // what the window says by itself
	for _, s := range []string{"baton Settings", "Cancel", "Save", "Custom…", "Advanced"} {
		words[s] = tr(s)
	}
	b, err := json.Marshal(map[string]any{"Tabs": app.Localized(tabs), "Words": words})
	if err != nil { // strings and bools: can't happen
		return
	}
	C.baton_settings_update(unsafe.Pointer(&b[0]), C.int(len(b)))
}

// showSettings opens the Settings window. It needs an updateSettings first.
func showSettings() { C.baton_settings_show() }

// openWithApp makes a double-click on baton.app open the Settings window while baton runs: macOS starts no second one, it
// tells this one. Call it once the app has launched.
func openWithApp() { C.baton_settings_on_reopen() }
