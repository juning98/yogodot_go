#import <Cocoa/Cocoa.h>
#include "tray_darwin.h"

extern void yogodTrayBuild(void);
extern void yogodTrayClicked(int tag);

@interface YogodTrayDelegate : NSObject <NSMenuDelegate>
@end

@implementation YogodTrayDelegate
// 每次展开菜单前重建：勾选状态（当前场景、登录自启）要反映实时情况
- (void)menuNeedsUpdate:(NSMenu *)menu {
	[menu removeAllItems];
	yogodTrayBuild();
}
- (void)itemClicked:(NSMenuItem *)item {
	yogodTrayClicked((int)item.tag);
}
@end

static NSStatusItem *gItem;
static NSMenu *gMenu;
static YogodTrayDelegate *gDelegate;

int yogod_tray_is_main_thread(void) {
	return [NSThread isMainThread] ? 1 : 0;
}

void yogod_tray_run(const char *icon_path, const char *tip) {
	@autoreleasepool {
		[NSApplication sharedApplication];
		// 只在菜单栏出现，不占程序坞
		[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];

		gDelegate = [YogodTrayDelegate new];
		gMenu = [NSMenu new];
		gMenu.delegate = gDelegate;
		gMenu.autoenablesItems = NO;

		gItem = [[[NSStatusBar systemStatusBar] statusItemWithLength:NSSquareStatusItemLength] retain];
		NSImage *img = nil;
		if (icon_path && icon_path[0]) {
			img = [[NSImage alloc] initWithContentsOfFile:[NSString stringWithUTF8String:icon_path]];
		}
		if (img) {
			img.size = NSMakeSize(18, 18);
			gItem.button.image = img;
			[img release];
		} else {
			gItem.button.title = @"YO";
		}
		if (tip) {
			gItem.button.toolTip = [NSString stringWithUTF8String:tip];
		}
		gItem.menu = gMenu;

		[NSApp run];

		[[NSStatusBar systemStatusBar] removeStatusItem:gItem];
		[gItem release];
		gItem = nil;
	}
}

void yogod_tray_add(int tag, const char *label, int checked, int disabled, int separator) {
	if (separator) {
		[gMenu addItem:[NSMenuItem separatorItem]];
		return;
	}
	NSMenuItem *mi = [[NSMenuItem alloc] initWithTitle:[NSString stringWithUTF8String:label]
	                                            action:@selector(itemClicked:)
	                                     keyEquivalent:@""];
	mi.target = gDelegate;
	mi.tag = tag;
	mi.state = checked ? NSControlStateValueOn : NSControlStateValueOff;
	mi.enabled = disabled ? NO : YES;
	[gMenu addItem:mi];
	[mi release];
}

void yogod_tray_quit(void) {
	dispatch_async(dispatch_get_main_queue(), ^{
		[NSApp stop:nil];
		// stop 要等下一个事件才生效：塞一个空事件进去
		NSEvent *e = [NSEvent otherEventWithType:NSEventTypeApplicationDefined
		                                location:NSZeroPoint
		                           modifierFlags:0
		                               timestamp:0
		                            windowNumber:0
		                                 context:nil
		                                 subtype:0
		                                   data1:0
		                                   data2:0];
		[NSApp postEvent:e atStart:YES];
	});
}
