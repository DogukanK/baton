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

@interface BatonNotifyDelegate : NSObject <UNUserNotificationCenterDelegate>
@end
@implementation BatonNotifyDelegate
// Show banners even while the menu is open (baton counts as the active app then).
- (void)userNotificationCenter:(UNUserNotificationCenter *)c willPresentNotification:(UNNotification *)n
         withCompletionHandler:(void (^)(UNNotificationPresentationOptions))done {
	done(UNNotificationPresentationOptionBanner | UNNotificationPresentationOptionList);
}
@end

// Requests made before the authorization answer are queued and sent from its completion handler.
static NSObject *queueLock;
static NSMutableArray<UNNotificationRequest *> *queued;
static BOOL authorized; // the answer arrived (granted or not)

static void baton_notify(const char *title, const char *body) {
	@autoreleasepool {
		static BatonNotifyDelegate *delegate;
		static dispatch_once_t once;
		UNUserNotificationCenter *c = [UNUserNotificationCenter currentNotificationCenter];
		dispatch_once(&once, ^{
			queueLock = [NSObject new];
			queued = [NSMutableArray new];
			delegate = [BatonNotifyDelegate new];
			c.delegate = delegate;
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
		UNNotificationRequest *req = [UNNotificationRequest requestWithIdentifier:[NSUUID UUID].UUIDString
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

func nativeNotify(title, body string) {
	ct, cb := C.CString(title), C.CString(body)
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cb))
	C.baton_notify(ct, cb)
}
