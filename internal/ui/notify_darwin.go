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

extern void batonNoticeButton(char *button, char *info); // button_darwin.go: a file with exports can't hold the code below

// Some notices have buttons, by their category. What they are about, their info, goes along. Both are the identifier, so
// a new one replaces the old. notify.go has the names too.
static NSString *const desktopNotice = @"desktop-switch";
static NSString *const signInNotice = @"sign-in";
static NSString *const switchedNotice = @"switched";
static NSString *const nowButton = @"now";
static NSString *const laterButton = @"later";
static NSString *const signInButton = @"sign-in";
static NSString *const backButton = @"back";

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
	if ([@[ nowButton, laterButton, signInButton, backButton ] containsObject:r.actionIdentifier]) { // not a click on the notice itself
		NSString *info = r.notification.request.content.userInfo[@"info"] ?: @"";
		batonNoticeButton((char *)r.actionIdentifier.UTF8String, (char *)info.UTF8String);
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

// baton_buttons gives the notices their buttons, with these titles.
static void baton_buttons(const char *now, const char *later, const char *signIn, const char *back) {
	@autoreleasepool {
		baton_watch_buttons();
		UNNotificationAction *(^button)(NSString *, const char *) = ^(NSString *name, const char *title) {
			return [UNNotificationAction actionWithIdentifier:name title:[NSString stringWithUTF8String:title] ?: name options:UNNotificationActionOptionNone];
		};
		UNNotificationCategory *(^notice)(NSString *, NSArray *) = ^(NSString *name, NSArray *buttons) {
			return [UNNotificationCategory categoryWithIdentifier:name actions:buttons intentIdentifiers:@[]
			                                              options:UNNotificationCategoryOptionNone];
		};
		[[UNUserNotificationCenter currentNotificationCenter] setNotificationCategories:[NSSet setWithObjects:
			notice(desktopNotice, @[ button(nowButton, now), button(laterButton, later) ]),
			notice(signInNotice, @[ button(signInButton, signIn) ]),
			notice(switchedNotice, @[ button(backButton, back) ]), nil]];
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

static void baton_notify(const char *title, const char *body, const char *category, const char *info) {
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
		NSString *identifier = [NSUUID UUID].UUIDString;
		if (category[0] != 0) {
			content.categoryIdentifier = @(category);
			content.userInfo = @{@"info" : @(info)};
			identifier = [@(category) stringByAppendingString:@(info)];
		}
		UNNotificationRequest *req = [UNNotificationRequest requestWithIdentifier:identifier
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

// nativeNotify shows a notification, with the buttons of its category if that isn't "". Those give info to noticeButton.
func nativeNotify(title, body, category, info string) {
	var c [4]*C.char
	for i, s := range []string{title, body, category, info} {
		c[i] = C.CString(s)
		defer C.free(unsafe.Pointer(c[i]))
	}
	C.baton_notify(c[0], c[1], c[2], c[3])
}

// watchButtons makes the buttons of notifications call noticeButton, also those of a notice that an earlier baton
// showed. later is the title of the one that postpones a Desktop switch. It needs the bundle.
func watchButtons(later string) {
	var c [4]*C.char
	for i, s := range []string{tr("Switch Now"), tr(later), tr("Sign In Again"), tr("Switch Back")} {
		c[i] = C.CString(s)
		defer C.free(unsafe.Pointer(c[i]))
	}
	C.baton_buttons(c[0], c[1], c[2], c[3])
}
