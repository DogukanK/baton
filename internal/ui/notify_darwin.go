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

static void baton_watch_buttons(void) {
	static BatonNotifyDelegate *delegate;
	static dispatch_once_t once;
	dispatch_once(&once, ^{
		delegate = [BatonNotifyDelegate new];
		[UNUserNotificationCenter currentNotificationCenter].delegate = delegate;
	});
}

// baton_buttons gives the notices about a Desktop switch their buttons, the second one titled later.
static void baton_buttons(const char *later) {
	@autoreleasepool {
		baton_watch_buttons();
		NSArray *buttons = @[
			[UNNotificationAction actionWithIdentifier:nowButton title:@"Switch Now" options:UNNotificationActionOptionNone],
			[UNNotificationAction actionWithIdentifier:laterButton title:([NSString stringWithUTF8String:later] ?: @"Wait")
			                                    options:UNNotificationActionOptionNone],
		];
		[[UNUserNotificationCenter currentNotificationCenter] setNotificationCategories:[NSSet setWithObject:
			[UNNotificationCategory categoryWithIdentifier:desktopNotice actions:buttons intentIdentifiers:@[]
			                                       options:UNNotificationCategoryOptionNone]]];
	}
}

// post shows r. Asking for the categories first waits until macOS has the buttons set just before it.
static void post(UNNotificationRequest *r) {
	UNUserNotificationCenter *c = [UNUserNotificationCenter currentNotificationCenter];
	if (r.content.categoryIdentifier.length == 0) {
		[c addNotificationRequest:r withCompletionHandler:nil];
		return;
	}
	[c getNotificationCategoriesWithCompletionHandler:^(NSSet<UNNotificationCategory *> *all) {
		[c addNotificationRequest:r withCompletionHandler:nil];
	}];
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
					post(r);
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
		post(req);
	}
}
*/
import "C"

import (
	"sync"
	"unsafe"
)

var hasBundle = sync.OnceValue(func() bool { return C.baton_has_bundle() != 0 })

// nativeNotify shows a notification; with later given it has the buttons for a Desktop switch, that one being the title
// of the button to postpone it.
func nativeNotify(title, body, later string) {
	ct, cb := C.CString(title), C.CString(body)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cb))
	buttons := C.int(0)
	if later != "" {
		watchButtons(later)
		buttons = 1
	}
	C.baton_notify(ct, cb, buttons)
}

// watchButtons makes the buttons of notifications call desktopButton, also those of a notice that an earlier baton
// showed. It needs the bundle.
func watchButtons(later string) {
	cl := C.CString(later)
	defer C.free(unsafe.Pointer(cl))
	C.baton_buttons(cl)
}
