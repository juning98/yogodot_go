#include "hotkey_darwin.h"

#include <Carbon/Carbon.h>
#include <dispatch/dispatch.h>
#include <stdlib.h>
#include <string.h>

extern void yogodHotKey(int id, int status);

static OSStatus on_hotkey(EventHandlerCallRef next, EventRef ev, void *ud) {
	(void)next; (void)ud;
	EventHotKeyID hk;
	if (GetEventParameter(ev, kEventParamDirectObject, typeEventHotKeyID, NULL,
	                      sizeof(hk), NULL, &hk) == noErr) {
		yogodHotKey((int)hk.id, 0);
	}
	return noErr;
}

void yogod_hotkeys_register(const int *keycodes, const int *mods, const int *ids, int n) {
	int *codes = malloc(sizeof(int) * 3 * (n > 0 ? n : 1));
	memcpy(codes, keycodes, sizeof(int) * n);
	memcpy(codes + n, mods, sizeof(int) * n);
	memcpy(codes + 2 * n, ids, sizeof(int) * n);
	// Carbon 热键要在主线程注册，事件也由主线程的 Cocoa 主循环派发
	dispatch_async(dispatch_get_main_queue(), ^{
		static int installed = 0;
		if (!installed) {
			EventTypeSpec spec = {kEventClassKeyboard, kEventHotKeyPressed};
			InstallApplicationEventHandler(NewEventHandlerUPP(on_hotkey), 1, &spec, NULL, NULL);
			installed = 1;
		}
		for (int i = 0; i < n; i++) {
			EventHotKeyRef ref;
			EventHotKeyID hk = {'yogo', (UInt32)codes[2 * n + i]};
			OSStatus st = RegisterEventHotKey(codes[i], (UInt32)codes[n + i], hk, GetApplicationEventTarget(), 0, &ref);
			if (st != noErr) {
				yogodHotKey(-(i + 1), (int)st); // 注册失败：负 id 带上错误码
			}
		}
		free(codes);
	});
}
