package ui

/*
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>
#include <stdatomic.h>

static atomic_int baton_menu_is_open;

// Any menu of this process: baton has only the one in the menu bar.
static void baton_watch_menu(void) {
	NSNotificationCenter *c = [NSNotificationCenter defaultCenter];
	[c addObserverForName:NSMenuDidBeginTrackingNotification object:nil queue:nil usingBlock:^(NSNotification *n) {
		atomic_store(&baton_menu_is_open, 1);
	}];
	[c addObserverForName:NSMenuDidEndTrackingNotification object:nil queue:nil usingBlock:^(NSNotification *n) {
		atomic_store(&baton_menu_is_open, 0);
	}];
}

static int baton_menu_open(void) { return atomic_load(&baton_menu_is_open); }
*/
import "C"

// watchMenu makes menuOpen work; call it once.
func watchMenu() { C.baton_watch_menu() }

// menuOpen reports whether the user has the menu open.
func menuOpen() bool { return C.baton_menu_open() != 0 }
