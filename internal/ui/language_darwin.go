package ui

/*
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>

static int baton_macos_is_turkish(void) {
	@autoreleasepool {
		return [NSLocale.preferredLanguages.firstObject hasPrefix:@"tr"];
	}
}
*/
import "C"

import (
	"sync/atomic"

	"github.com/DogukanK/baton/internal/l10n"
	"github.com/DogukanK/baton/internal/state"
)

var language atomic.Pointer[string] // what SetLanguage got last

// SetLanguage makes this package show everything in the language that the setting stands for. It reports whether that is
// another setting than before.
func SetLanguage(setting string) bool {
	if was := language.Swap(&setting); was != nil && *was == setting {
		return false
	}
	l10n.SetTurkish(setting == state.LanguageTurkish || setting == state.LanguageAuto && C.baton_macos_is_turkish() != 0)
	return true
}

// tr is s in the user's language. Whatever this package shows goes through it.
func tr(s string) string { return l10n.Text(s) }
