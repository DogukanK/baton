package ui

/*
#cgo LDFLAGS: -framework Carbon
#import <AppKit/AppKit.h>
#import <Carbon/Carbon.h>

extern void batonHotkey(void); // button_darwin.go

static EventHotKeyRef hotkey;

static OSStatus pressed(EventHandlerCallRef next, EventRef e, void *data) {
	batonHotkey();
	return noErr;
}

// codeFor is the key that types c on the keyboard layout in use, or -1. On some layouts digits need Shift. The keypad is
// left out: not every keyboard has one.
static int codeFor(UniChar c) {
	TISInputSourceRef source = TISCopyCurrentASCIICapableKeyboardLayoutInputSource();
	CFDataRef data = source ? TISGetInputSourceProperty(source, kTISPropertyUnicodeKeyLayoutData) : NULL;
	int code = -1;
	for (int n = 0; data != NULL && code < 0 && n < 2 * 128; n++) {
		int i = n % 128, shift = n / 128 * (shiftKey >> 8);
		if (i >= kVK_ANSI_KeypadDecimal && i <= kVK_ANSI_Keypad9) {
			continue;
		}
		UniChar typed[4];
		UniCharCount len = 0;
		UInt32 dead = 0;
		if (UCKeyTranslate((const UCKeyboardLayout *)CFDataGetBytePtr(data), i, kUCKeyActionDown, shift, LMGetKbdType(),
		                   kUCKeyTranslateNoDeadKeysMask, &dead, 4, &len, typed) == noErr && len == 1 && typed[0] == c) {
			code = i;
		}
	}
	if (source) {
		CFRelease(source);
	}
	return code;
}

// baton_hotkey makes the key that types c, held with mods, call batonHotkey instead of the one before. c 0 is none. It
// returns 0 when macOS won't have it.
static int baton_hotkey(int c, int mods) {
	__block int ok = 1;
	void (^set)(void) = ^{
		static dispatch_once_t once;
		dispatch_once(&once, ^{
			EventTypeSpec press = {kEventClassKeyboard, kEventHotKeyPressed};
			InstallApplicationEventHandler(pressed, 1, &press, NULL, NULL);
		});
		if (hotkey != NULL) {
			UnregisterEventHotKey(hotkey);
			hotkey = NULL;
		}
		if (c != 0) {
			EventHotKeyID name = {'batn', 1};
			int code = codeFor(c);
			ok = code >= 0 && RegisterEventHotKey(code, mods, name, GetApplicationEventTarget(), 0, &hotkey) == noErr;
		}
	};
	if (NSThread.isMainThread) {
		set();
	} else {
		dispatch_sync(dispatch_get_main_queue(), set);
	}
	return ok;
}
*/
import "C"

import "strings"

// setHotkey makes keys, a shortcut as the setting has it, run hotkey in any app. It reports whether macOS took it.
func setHotkey(keys string) bool {
	if keys == "" || keys == "off" {
		return C.baton_hotkey(0, 0) != 0
	}
	parts := strings.Split(keys, "+")
	mods := 0
	for _, m := range parts[:len(parts)-1] {
		mods |= map[string]int{"ctrl": C.controlKey, "opt": C.optionKey, "shift": C.shiftKey, "cmd": C.cmdKey}[m]
	}
	return C.baton_hotkey(C.int(parts[len(parts)-1][0]), C.int(mods)) != 0
}
