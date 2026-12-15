#import <Cocoa/Cocoa.h>
#include "activate_darwin.h"

int yogod_activate_app(const char *bundle_id) {
	@autoreleasepool {
		NSString *bid = [NSString stringWithUTF8String:bundle_id];
		NSArray<NSRunningApplication *> *apps = [NSRunningApplication runningApplicationsWithBundleIdentifier:bid];
		if (apps.count == 0) {
			return 0;
		}
		BOOL ok = NO;
		for (NSRunningApplication *app in apps) {
			// 带上全部窗口：窗口在别的桌面 / 全屏空间时，系统会切过去
			ok = [app activateWithOptions:NSApplicationActivateAllWindows] || ok;
		}
		return ok ? 1 : -1;
	}
}
