// ThreadSanitizer 回归测试用（见 tsan_darwin_test.go）：IOKit 设备调用换成桩，CFRunLoop 用真的。
// 反复「建连接 → 起 run loop 线程（attach + loop）→ 从主线程停 → 等线程退出 → 释放」，
// 一半轮次不等线程挂好就停，查 stop / rl 的跨线程读写。
#include "hid_darwin.h"
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

void yogodHIDInput(uintptr_t h, uint8_t *d, long n) { (void)h; (void)d; (void)n; }
void yogodHIDRemoved(uintptr_t h) { (void)h; }
void IOHIDDeviceRegisterInputReportCallback(IOHIDDeviceRef d, uint8_t *r, CFIndex n, IOHIDReportCallback cb, void *ctx) { (void)d; (void)r; (void)n; (void)cb; (void)ctx; }
void IOHIDDeviceRegisterRemovalCallback(IOHIDDeviceRef d, IOHIDCallback cb, void *ctx) { (void)d; (void)cb; (void)ctx; }
void IOHIDDeviceScheduleWithRunLoop(IOHIDDeviceRef d, CFRunLoopRef rl, CFStringRef m) { (void)d; (void)rl; (void)m; }
void IOHIDDeviceUnscheduleFromRunLoop(IOHIDDeviceRef d, CFRunLoopRef rl, CFStringRef m) { (void)d; (void)rl; (void)m; }
IOReturn IOHIDDeviceClose(IOHIDDeviceRef d, IOOptionBits o) { (void)d; (void)o; return 0; }

static void *runner(void *p) {
	yogod_hid_attach((yogod_hid_link *)p);
	yogod_hid_loop((yogod_hid_link *)p);
	return NULL;
}

int main(int argc, char **argv) {
	int rounds = argc > 1 ? atoi(argv[1]) : 500;
	for (int i = 0; i < rounds; i++) {
		// 桩设备：随便一个 CF 对象，yogod_hid_free 会 CFRelease 它
		IOHIDDeviceRef dev = (IOHIDDeviceRef)CFStringCreateWithCString(NULL, "stub", kCFStringEncodingUTF8);
		yogod_hid_link *l = yogod_hid_link_new(dev, 32, 1);
		pthread_t t;
		pthread_create(&t, NULL, runner, l);
		if (i % 2) usleep(200);
		yogod_hid_stop(l);
		pthread_join(t, NULL);
		yogod_hid_free(l);
	}
	printf("%d rounds done\n", rounds);
	return 0;
}
