package ui

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework UserNotifications
#import <Foundation/Foundation.h>
#import <UserNotifications/UserNotifications.h>

// UNUserNotificationCenter needs a real bundle: it throws for a bare binary.
static int baton_has_bundle(void) {
	NSBundle *b = [NSBundle mainBundle];
	return b.bundleIdentifier != nil && [b.bundlePath hasSuffix:@".app"];
}

extern void batonDesktopButton(int now); // button_darwin.go: a file with exports can't hold the code below

// The notice about a Desktop switch has buttons. Its category is its identifier too, so a new one replaces the old.
static NSString *const desktopNotice = @"desktop-switch";
static NSString *const nowButton = @"now";
static NSString *const laterButton = @"later";

@interface BatonNotifyDelegate : NSObject <UNUserNotificationCenterDelegate>
@end
@implementation BatonNotifyDelegate
// Show banners even while the menu is open (baton counts as the active app then).
- (void)userNotificationCenter:(UNUserNotificationCenter *)c willPresentNotification:(UNNotification *)n
         withCompletionHandler:(void (^)(UNNotificationPresentationOptions))done {
	done(UNNotificationPresentationOptionBanner | UNNotificationPresentationOptionList);
}
- (void)userNotificationCenter:(UNUserNotificationCenter *)c didReceiveNotificationResponse:(UNNotificationResponse *)r
         withCompletionHandler:(void (^)(void))done {
	if ([r.actionIdentifier isEqualToString:nowButton]) {
		batonDesktopButton(1);
	} else if ([r.actionIdentifier isEqualToString:laterButton]) {
		batonDesktopButton(0);
	}
	done();
}
@end

// baton_watch_buttons makes the buttons work, also those of a notice that an earlier baton showed.
static void baton_watch_buttons(void) {
	static BatonNotifyDelegate *delegate;
	static dispatch_once_t once;
	dispatch_once(&once, ^{
		UNUserNotificationCenter *c = [UNUserNotificationCenter currentNotificationCenter];
		delegate = [BatonNotifyDelegate new];
		c.delegate = delegate;
		NSArray *buttons = @[
			[UNNotificationAction actionWithIdentifier:nowButton title:@"Switch Now" options:UNNotificationActionOptionNone],
			[UNNotificationAction actionWithIdentifier:laterButton title:@"Wait 30 Minutes" options:UNNotificationActionOptionNone],
		];
		[c setNotificationCategories:[NSSet setWithObject:
			[UNNotificationCategory categoryWithIdentifier:desktopNotice actions:buttons intentIdentifiers:@[]
			                                       options:UNNotificationCategoryOptionNone]]];
	});
}

// Requests made before the authorization answer are queued and sent from its completion handler.
static NSObject *queueLock;
static NSMutableArray<UNNotificationRequest *> *queued;
static BOOL authorized; // the answer arrived (granted or not)

static void baton_notify(const char *title, const char *body, int desktop) {
	@autoreleasepool {
		baton_watch_buttons();
		static dispatch_once_t once;
		UNUserNotificationCenter *c = [UNUserNotificationCenter currentNotificationCenter];
		dispatch_once(&once, ^{
			queueLock = [NSObject new];
			queued = [NSMutableArray new];
			[c requestAuthorizationWithOptions:UNAuthorizationOptionAlert
			                 completionHandler:^(BOOL granted, NSError *err) {
				NSArray<UNNotificationRequest *> *pending;
				@synchronized (queueLock) {
					authorized = YES;
					pending = [queued copy];
					[queued removeAllObjects];
				}
				for (UNNotificationRequest *r in pending) {
					[c addNotificationRequest:r withCompletionHandler:nil];
				}
			}];
		});
		UNMutableNotificationContent *content = [UNMutableNotificationContent new];
		content.title = [NSString stringWithUTF8String:title] ?: @"";
		content.body = [NSString stringWithUTF8String:body] ?: @""; // nil for invalid UTF-8
		if (desktop) {
			content.categoryIdentifier = desktopNotice;
		}
		UNNotificationRequest *req = [UNNotificationRequest requestWithIdentifier:desktop ? desktopNotice : [NSUUID UUID].UUIDString
		                                                                  content:content
		                                                                  trigger:nil];
		@synchronized (queueLock) {
			if (!authorized) {
				[queued addObject:req];
				return;
			}
		}
		[c addNotificationRequest:req withCompletionHandler:nil];
	}
}
*/
import "C"

import (
	"sync"
	"unsafe"
)

var hasBundle = sync.OnceValue(func() bool { return C.baton_has_bundle() != 0 })

// nativeNotify shows a notification; with desktop set it has the buttons for a Desktop switch.
func nativeNotify(title, body string, desktop bool) {
	ct, cb := C.CString(title), C.CString(body)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cb))
	buttons := C.int(0)
	if desktop {
		buttons = 1
	}
	C.baton_notify(ct, cb, buttons)
}

// watchButtons makes the buttons of notifications call desktopButton. It needs the bundle.
func watchButtons() { C.baton_watch_buttons() }
