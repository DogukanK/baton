// The Settings window. It shows the tabs it gets from app.SettingsTabs as JSON and says what the user picks; what there is
// to set, and what it does, it doesn't know. Everything here runs on the main thread.
#import <AppKit/AppKit.h>
#import "settings_darwin.h"

extern void batonSettingsAct(char *name, char *value);     // settings_darwin.go
extern char *batonSettingsCheck(char *name, char *value); // what is wrong with value, or ""; the caller frees it

static const CGFloat paneWidth = 760, margin = 20, padding = 12;

@interface BatonSettings : NSObject <NSToolbarDelegate>
@property(nonatomic) NSArray<NSDictionary *> *tabs;
@property(nonatomic) NSDictionary<NSString *, NSString *> *words; // the window's own, in the user's language
@property(nonatomic) NSWindow *window;
@property(nonatomic) NSMutableSet<NSString *> *unfolded; // the keys of the tabs that show what is folded away
@property(nonatomic) NSString *shown; // the key of the tab in front
@property(nonatomic) NSArray *shape;  // of the tabs the views were made for
@property(nonatomic) NSMutableDictionary<NSString *, NSView *> *panes;                  // by the tab's key
@property(nonatomic) NSMutableDictionary<NSString *, NSControl *> *controls;            // by the row's name
@property(nonatomic) NSMutableDictionary<NSString *, NSTextField *> *labels, *helps;    // too
@end

@implementation BatonSettings

- (NSDictionary *)rowNamed:(NSString *)name {
	for (NSDictionary *tab in self.tabs) {
		for (NSDictionary *row in tab[@"Rows"]) {
			if ([row[@"Name"] isEqualToString:name]) {
				return row;
			}
		}
	}
	return nil;
}

- (void)act:(NSString *)name value:(NSString *)value {
	batonSettingsAct((char *)name.UTF8String, (char *)value.UTF8String);
}

#pragma mark the user's clicks

- (void)flip:(NSSwitch *)control {
	[self act:control.identifier value:control.state == NSControlStateValueOn ? @"on" : @"off"];
}

- (void)pick:(NSPopUpButton *)control {
	NSString *value = control.selectedItem.representedObject;
	if (value != nil) {
		[self act:control.identifier value:value];
		return;
	}
	NSDictionary *row = [self rowNamed:control.identifier];
	if (row != nil) {
		[self ask:row[@"Label"] help:row[@"Type"] name:row[@"Name"] value:row[@"Value"] problem:nil];
	}
}

- (void)press:(NSButton *)control {
	NSDictionary *row = [self rowNamed:control.identifier];
	if ([row[@"Confirm"] length] == 0) {
		[self act:control.identifier value:@""];
		return;
	}
	[self confirm:row[@"Confirm"] help:row[@"Help"] button:[row[@"Button"] stringByReplacingOccurrencesOfString:@"…" withString:@""]
	         name:control.identifier];
}

- (void)pickItem:(NSPopUpButton *)control {
	NSDictionary *item = control.selectedItem.representedObject;
	if ([item[@"Ask"] length] == 0) {
		[self act:item[@"Name"] value:@""];
	} else if ([item[@"Type"] boolValue]) {
		[self ask:item[@"Ask"] help:item[@"Help"] name:item[@"Name"] value:item[@"Value"] problem:nil];
	} else {
		[self confirm:item[@"Ask"] help:item[@"Help"] button:item[@"Button"] name:item[@"Name"]];
	}
}

// confirm does what name says once the user has clicked button.
- (void)confirm:(NSString *)question help:(NSString *)help button:(NSString *)button name:(NSString *)name {
	NSAlert *alert = [NSAlert new];
	alert.messageText = question;
	alert.informativeText = help;
	NSButton *yes = [alert addButtonWithTitle:button];
	yes.keyEquivalent = @""; // Return must not do it
	yes.hasDestructiveAction = YES;
	[alert addButtonWithTitle:self.words[@"Cancel"]].keyEquivalent = @"\033"; // macOS does this only for the English word
	[alert beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse r) {
		if (r == NSAlertFirstButtonReturn) {
			[self act:name value:@""];
		}
	}];
}

// ask lets the user type a value for what name says, and again while there is a problem with it.
- (void)ask:(NSString *)question help:(NSString *)help name:(NSString *)name value:(NSString *)value problem:(NSString *)problem {
	NSAlert *alert = [NSAlert new];
	alert.messageText = question;
	alert.informativeText = problem ?: help;
	NSTextField *field = [[NSTextField alloc] initWithFrame:NSMakeRect(0, 0, 220, 24)];
	field.stringValue = value;
	field.accessibilityLabel = question;
	alert.accessoryView = field;
	[alert addButtonWithTitle:self.words[@"Save"]];
	[alert addButtonWithTitle:self.words[@"Cancel"]].keyEquivalent = @"\033"; // macOS does this only for the English word
	alert.window.initialFirstResponder = field;
	[alert beginSheetModalForWindow:self.window completionHandler:^(NSModalResponse r) {
		if (r != NSAlertFirstButtonReturn) {
			[self fill]; // the control is on Custom…
			return;
		}
		NSString *typed = field.stringValue;
		char *c = batonSettingsCheck((char *)name.UTF8String, (char *)typed.UTF8String);
		NSString *wrong = [NSString stringWithUTF8String:c];
		free(c);
		if (wrong.length == 0) {
			[self act:name value:typed];
			return;
		}
		dispatch_async(dispatch_get_main_queue(), ^{ // once this sheet is gone
			[self ask:question help:help name:name value:typed problem:wrong];
		});
	}];
}

#pragma mark the views

static NSTextField *text(NSString *s, CGFloat size, NSColor *color) {
	NSTextField *t = [NSTextField wrappingLabelWithString:s];
	t.font = [NSFont systemFontOfSize:size];
	t.textColor = color;
	t.selectable = NO;
	[t setContentCompressionResistancePriority:NSLayoutPriorityDefaultLow forOrientation:NSLayoutConstraintOrientationHorizontal];
	return t;
}

- (NSControl *)controlFor:(NSDictionary *)row {
	NSString *kind = row[@"Kind"];
	NSControl *control;
	if ([kind isEqualToString:@"switch"]) {
		control = [NSSwitch new];
		control.action = @selector(flip:);
	} else if ([kind isEqualToString:@"choice"]) {
		control = [[NSPopUpButton alloc] initWithFrame:NSZeroRect pullsDown:NO];
		control.action = @selector(pick:);
	} else if ([kind isEqualToString:@"menu"]) {
		control = [[NSPopUpButton alloc] initWithFrame:NSZeroRect pullsDown:YES];
		control.action = @selector(pickItem:);
	} else if ([kind isEqualToString:@"button"]) {
		control = [NSButton buttonWithTitle:row[@"Button"] target:nil action:@selector(press:)];
	} else {
		return nil;
	}
	control.target = self;
	control.identifier = row[@"Name"];
	control.accessibilityLabel = [kind isEqualToString:@"button"] ? row[@"Button"] : row[@"Label"];
	control.accessibilityHelp = row[@"Help"];
	[control setContentHuggingPriority:NSLayoutPriorityRequired forOrientation:NSLayoutConstraintOrientationHorizontal];
	[control setContentCompressionResistancePriority:NSLayoutPriorityRequired forOrientation:NSLayoutConstraintOrientationHorizontal];
	return control;
}

- (NSView *)viewFor:(NSDictionary *)row {
	NSView *view = [NSView new];
	NSTextField *label = text(row[@"Label"], NSFont.systemFontSize, NSColor.labelColor);
	NSTextField *help = text(row[@"Help"], NSFont.smallSystemFontSize, NSColor.secondaryLabelColor);
	NSStackView *words = [NSStackView stackViewWithViews:@[ label, help ]];
	words.orientation = NSUserInterfaceLayoutOrientationVertical;
	words.alignment = NSLayoutAttributeLeading;
	words.spacing = 2;
	words.translatesAutoresizingMaskIntoConstraints = NO;
	[view addSubview:words];
	self.labels[row[@"Name"]] = label;
	self.helps[row[@"Name"]] = help;
	NSLayoutXAxisAnchor *end = view.trailingAnchor;
	NSControl *control = [self controlFor:row];
	if (control != nil) {
		self.controls[row[@"Name"]] = control;
		control.translatesAutoresizingMaskIntoConstraints = NO;
		[view addSubview:control];
		[NSLayoutConstraint activateConstraints:@[
			[control.trailingAnchor constraintEqualToAnchor:view.trailingAnchor constant:-padding],
			[control.centerYAnchor constraintEqualToAnchor:view.centerYAnchor],
		]];
		end = control.leadingAnchor;
	}
	[NSLayoutConstraint activateConstraints:@[
		[words.leadingAnchor constraintEqualToAnchor:view.leadingAnchor constant:padding],
		[words.trailingAnchor constraintEqualToAnchor:end constant:-padding],
		[words.topAnchor constraintEqualToAnchor:view.topAnchor constant:8],
		[words.bottomAnchor constraintEqualToAnchor:view.bottomAnchor constant:-8],
		[label.widthAnchor constraintEqualToAnchor:words.widthAnchor],
		[help.widthAnchor constraintEqualToAnchor:words.widthAnchor],
	]];
	return view;
}

// cardFor is a box with the rows of tab that are advanced, or with the others; nil without any.
- (NSView *)cardFor:(NSDictionary *)tab advanced:(BOOL)advanced {
	NSStackView *rows = [NSStackView new];
	rows.orientation = NSUserInterfaceLayoutOrientationVertical;
	rows.spacing = 0;
	rows.translatesAutoresizingMaskIntoConstraints = NO;
	for (NSDictionary *row in tab[@"Rows"]) {
		if ([row[@"Advanced"] boolValue] != advanced) {
			continue;
		}
		if (rows.arrangedSubviews.count > 0) {
			NSBox *line = [NSBox new];
			line.boxType = NSBoxSeparator;
			[rows addArrangedSubview:line];
			[line.widthAnchor constraintEqualToAnchor:rows.widthAnchor constant:-2 * padding].active = YES;
		}
		NSView *view = [self viewFor:row];
		[rows addArrangedSubview:view];
		[view.widthAnchor constraintEqualToAnchor:rows.widthAnchor].active = YES;
	}
	if (rows.arrangedSubviews.count == 0) {
		return nil;
	}
	NSBox *card = [NSBox new];
	card.boxType = NSBoxCustom;
	card.titlePosition = NSNoTitle;
	card.cornerRadius = 10;
	card.borderColor = NSColor.separatorColor;
	card.fillColor = NSColor.controlBackgroundColor;
	card.contentViewMargins = NSZeroSize;
	card.translatesAutoresizingMaskIntoConstraints = NO;
	[card.contentView addSubview:rows];
	[NSLayoutConstraint activateConstraints:@[
		[rows.leadingAnchor constraintEqualToAnchor:card.leadingAnchor], // its contentView has a frame, no constraints
		[rows.trailingAnchor constraintEqualToAnchor:card.trailingAnchor],
		[rows.topAnchor constraintEqualToAnchor:card.topAnchor],
		[rows.bottomAnchor constraintEqualToAnchor:card.bottomAnchor],
		[card.widthAnchor constraintEqualToConstant:paneWidth - 2 * margin],
	]];
	return card;
}

- (NSView *)paneFor:(NSDictionary *)tab {
	NSStackView *cards = [NSStackView new];
	cards.orientation = NSUserInterfaceLayoutOrientationVertical;
	cards.alignment = NSLayoutAttributeLeading;
	cards.spacing = 12;
	cards.translatesAutoresizingMaskIntoConstraints = NO;
	NSView *first = [self cardFor:tab advanced:NO], *rest = [self cardFor:tab advanced:YES];
	if (first != nil) {
		[cards addArrangedSubview:first];
	}
	if (rest != nil) {
		NSButton *fold = [NSButton buttonWithTitle:self.words[@"Advanced"] target:self action:@selector(fold:)];
		fold.identifier = tab[@"Key"];
		fold.bordered = NO;
		fold.imagePosition = NSImageLeading;
		[cards addArrangedSubview:fold];
		[cards addArrangedSubview:rest];
		[self showFold:fold card:rest];
	}
	NSView *pane = [NSView new];
	[pane addSubview:cards];
	[NSLayoutConstraint activateConstraints:@[
		[cards.leadingAnchor constraintEqualToAnchor:pane.leadingAnchor constant:margin],
		[cards.topAnchor constraintEqualToAnchor:pane.topAnchor constant:margin],
		[cards.bottomAnchor constraintEqualToAnchor:pane.bottomAnchor constant:-margin],
	]];
	return pane;
}

// fold shows or hides what is folded away below the button.
- (void)fold:(NSButton *)button {
	NSString *key = button.identifier;
	if ([self.unfolded containsObject:key]) {
		[self.unfolded removeObject:key];
	} else {
		[self.unfolded addObject:key];
	}
	[self showFold:button card:((NSStackView *)button.superview).arrangedSubviews.lastObject];
	[self show:key];
	[self.window makeFirstResponder:button];
}

- (void)showFold:(NSButton *)button card:(NSView *)card {
	BOOL open = [self.unfolded containsObject:button.identifier];
	card.hidden = !open;
	button.image = [NSImage imageWithSystemSymbolName:open ? @"chevron.down" : @"chevron.right" accessibilityDescription:nil];
	button.accessibilityExpanded = open;
}

// fill puts the values into the controls that are there, so the one the user is on stays.
- (void)fill {
	for (NSDictionary *tab in self.tabs) {
		for (NSDictionary *row in tab[@"Rows"]) {
			self.labels[row[@"Name"]].stringValue = row[@"Label"];
			if (![row[@"Kind"] isEqualToString:@"button"]) {
				self.controls[row[@"Name"]].accessibilityLabel = row[@"Label"];
			}
			self.helps[row[@"Name"]].stringValue = row[@"Help"];
			NSControl *control = self.controls[row[@"Name"]];
			control.enabled = ![row[@"Off"] boolValue];
			self.labels[row[@"Name"]].textColor = control == nil || control.enabled ? NSColor.labelColor : NSColor.secondaryLabelColor;
			if ([control isKindOfClass:NSSwitch.class]) {
				((NSSwitch *)control).state = [row[@"On"] boolValue] ? NSControlStateValueOn : NSControlStateValueOff;
			} else if ([row[@"Kind"] isEqualToString:@"menu"]) {
				NSPopUpButton *popup = (NSPopUpButton *)control;
				popup.autoenablesItems = NO;
				[popup removeAllItems];
				[popup addItemWithTitle:row[@"Button"]]; // the first one is the button's own title
				for (NSDictionary *it in row[@"Items"]) {
					if ([it[@"Label"] length] == 0) {
						[popup.menu addItem:NSMenuItem.separatorItem];
						continue;
					}
					NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:it[@"Label"] action:nil keyEquivalent:@""];
					item.representedObject = it;
					item.enabled = ![it[@"Off"] boolValue];
					[popup.menu addItem:item];
				}
			} else if ([control isKindOfClass:NSPopUpButton.class]) {
				NSPopUpButton *popup = (NSPopUpButton *)control;
				[popup removeAllItems];
				for (NSDictionary *choice in row[@"Choices"]) {
					NSMenuItem *item = [[NSMenuItem alloc] initWithTitle:choice[@"Label"] action:nil keyEquivalent:@""];
					item.representedObject = choice[@"Value"];
					[popup.menu addItem:item];
					if ([choice[@"Value"] isEqualToString:row[@"Value"]]) {
						[popup selectItem:item];
					}
				}
				if ([row[@"Type"] length] > 0) {
					[popup.menu addItem:NSMenuItem.separatorItem];
					[popup.menu addItem:[[NSMenuItem alloc] initWithTitle:self.words[@"Custom…"] action:nil keyEquivalent:@""]];
				}
			}
		}
	}
}

// heightOf is how high pane has to be. Its texts know how many lines they take only once they have their width.
static CGFloat heightOf(NSView *pane) {
	pane.frame = NSMakeRect(0, 0, paneWidth, pane.frame.size.height);
	[pane layoutSubtreeIfNeeded];
	return pane.fittingSize.height;
}

// show brings the tab with this key to the front. The window's top edge stays where it is.
- (void)show:(NSString *)key {
	NSView *pane = self.panes[key];
	if (pane == nil) {
		key = self.tabs.firstObject[@"Key"];
		pane = self.panes[key];
	}
	self.shown = key;
	self.window.toolbar.selectedItemIdentifier = key;
	NSView *content = self.window.contentView;
	[content.subviews.firstObject removeFromSuperview];
	NSSize size = NSMakeSize(paneWidth, heightOf(pane));
	NSRect frame = self.window.frame;
	CGFloat more = size.height - content.frame.size.height;
	frame.origin.y -= more;
	frame.size.height += more;
	[self.window setFrame:frame display:YES animate:self.window.visible && !NSWorkspace.sharedWorkspace.accessibilityDisplayShouldReduceMotion];
	pane.frame = NSMakeRect(0, 0, size.width, size.height);
	[content addSubview:pane];
}

- (void)update {
	if (self.window == nil) {
		return;
	}
	self.window.title = self.words[@"baton Settings"];
	NSMutableArray *shape = [NSMutableArray new];
	for (NSDictionary *tab in self.tabs) {
		[shape addObject:@[ tab[@"Key"], tab[@"Title"] ]];
		for (NSDictionary *row in tab[@"Rows"]) {
			[shape addObject:@[ row[@"Name"], row[@"Kind"], row[@"Advanced"] ]];
		}
	}
	if ([shape isEqual:self.shape]) {
		[self fill];
		if (heightOf(self.panes[self.shown]) != self.window.contentView.frame.size.height) { // a help text takes another line
			[self show:self.shown];
		}
		return;
	}
	self.shape = shape;
	self.panes = [NSMutableDictionary new];
	self.controls = [NSMutableDictionary new];
	self.labels = [NSMutableDictionary new];
	self.helps = [NSMutableDictionary new];
	for (NSDictionary *tab in self.tabs) {
		self.panes[tab[@"Key"]] = [self paneFor:tab];
	}
	[self fill];
	NSToolbar *bar = [[NSToolbar alloc] initWithIdentifier:[@"settings" stringByAppendingFormat:@"%lu%@", self.tabs.count, self.tabs.firstObject[@"Title"]]];
	bar.delegate = self;
	bar.allowsUserCustomization = NO;
	bar.displayMode = NSToolbarDisplayModeIconAndLabel;
	self.window.toolbar = bar;
	[self show:self.shown];
}

- (void)makeWindow {
	self.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, paneWidth, 400)
	                                          styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskMiniaturizable
	                                            backing:NSBackingStoreBuffered
	                                              defer:YES];
	self.window.releasedWhenClosed = NO;
	self.window.toolbarStyle = NSWindowToolbarStylePreference;
	self.window.collectionBehavior = NSWindowCollectionBehaviorMoveToActiveSpace;
	[self update];
	[self.window center];
}

- (void)reopen:(NSAppleEventDescriptor *)event reply:(NSAppleEventDescriptor *)reply {
	baton_settings_show();
}

#pragma mark NSToolbarDelegate

- (NSArray<NSToolbarItemIdentifier> *)toolbarDefaultItemIdentifiers:(NSToolbar *)bar {
	return [self.tabs valueForKey:@"Key"];
}

- (NSArray<NSToolbarItemIdentifier> *)toolbarAllowedItemIdentifiers:(NSToolbar *)bar {
	return [self.tabs valueForKey:@"Key"];
}

- (NSArray<NSToolbarItemIdentifier> *)toolbarSelectableItemIdentifiers:(NSToolbar *)bar {
	return [self.tabs valueForKey:@"Key"];
}

- (NSToolbarItem *)toolbar:(NSToolbar *)bar itemForItemIdentifier:(NSToolbarItemIdentifier)key willBeInsertedIntoToolbar:(BOOL)will {
	NSToolbarItem *item = [[NSToolbarItem alloc] initWithItemIdentifier:key];
	for (NSDictionary *tab in self.tabs) {
		if ([tab[@"Key"] isEqualToString:key]) {
			item.label = tab[@"Title"];
			item.image = [NSImage imageWithSystemSymbolName:tab[@"Icon"] accessibilityDescription:tab[@"Title"]];
		}
	}
	item.target = self;
	item.action = @selector(pickTab:);
	return item;
}

- (void)pickTab:(NSToolbarItem *)item {
	if (![item.itemIdentifier isEqualToString:self.shown]) {
		[self show:item.itemIdentifier];
	}
}

@end

static BatonSettings *settings(void) {
	static BatonSettings *one;
	if (one == nil) {
		one = [BatonSettings new];
		one.unfolded = [NSMutableSet new];
	}
	return one;
}

// A menu bar app has no menu of its own, and without one no keys for closing a window or for the clipboard.
static void addKeys(void) {
	static BOOL done;
	if (done) {
		return;
	}
	done = YES;
	NSMenu *menu = [NSMenu new];
	NSMenu *(^add)(NSString *) = ^(NSString *title) {
		NSMenu *sub = [[NSMenu alloc] initWithTitle:title];
		[menu addItemWithTitle:title action:nil keyEquivalent:@""].submenu = sub;
		return sub;
	};
	[add(@"baton") addItemWithTitle:@"Close" action:@selector(performClose:) keyEquivalent:@"w"];
	NSMenu *edit = add(@"Edit");
	[edit addItemWithTitle:@"Undo" action:@selector(undo:) keyEquivalent:@"z"];
	[edit addItemWithTitle:@"Cut" action:@selector(cut:) keyEquivalent:@"x"];
	[edit addItemWithTitle:@"Copy" action:@selector(copy:) keyEquivalent:@"c"];
	[edit addItemWithTitle:@"Paste" action:@selector(paste:) keyEquivalent:@"v"];
	[edit addItemWithTitle:@"Select All" action:@selector(selectAll:) keyEquivalent:@"a"];
	NSApp.mainMenu = menu;
}

void baton_settings_update(const void *json, int len) {
	NSDictionary *all = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:json length:len] options:0 error:nil];
	dispatch_async(dispatch_get_main_queue(), ^{
		settings().tabs = all[@"Tabs"];
		settings().words = all[@"Words"];
		[settings() update];
	});
}

void baton_settings_show(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		if (settings().tabs == nil) {
			return;
		}
		addKeys();
		if (settings().window == nil) {
			[settings() makeWindow];
		}
		[NSApp activateIgnoringOtherApps:YES];
		[settings().window makeKeyAndOrderFront:nil];
	});
}

void baton_settings_on_reopen(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		[[NSAppleEventManager sharedAppleEventManager] setEventHandler:settings()
		                                                   andSelector:@selector(reopen:reply:)
		                                                 forEventClass:kCoreEventClass
		                                                    andEventID:kAEReopenApplication];
	});
}
