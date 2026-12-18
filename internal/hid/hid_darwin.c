#include "hid_darwin.h"

#include <stdlib.h>
#include <string.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/hid/IOHIDKeys.h>

extern void yogodHIDInput(uintptr_t handle, uint8_t *data, long len);
extern void yogodHIDRemoved(uintptr_t handle);

static int int_prop(io_service_t s, CFStringRef key) {
	int v = 0;
	CFTypeRef ref = IORegistryEntryCreateCFProperty(s, key, kCFAllocatorDefault, 0);
	if (!ref) return 0;
	if (CFGetTypeID(ref) == CFNumberGetTypeID()) {
		CFNumberGetValue((CFNumberRef)ref, kCFNumberSInt32Type, &v);
	}
	CFRelease(ref);
	return v;
}

static void str_value(CFTypeRef ref, char *out, int cap) {
	out[0] = 0;
	if (ref && CFGetTypeID(ref) == CFStringGetTypeID()) {
		CFStringGetCString((CFStringRef)ref, out, cap, kCFStringEncodingUTF8);
	}
}

// 报告描述符里有没有 Report ID 项（全局项 tag 8：0x84|size）。
// 用 report id 的接口，IOKit 报的最大长度已经含了 id 字节。
static int uses_report_ids(io_service_t s) {
	CFTypeRef ref = IORegistryEntryCreateCFProperty(s, CFSTR(kIOHIDReportDescriptorKey), kCFAllocatorDefault, 0);
	if (!ref) return 0;
	int found = 0;
	if (CFGetTypeID(ref) == CFDataGetTypeID()) {
		const uint8_t *p = CFDataGetBytePtr((CFDataRef)ref);
		CFIndex n = CFDataGetLength((CFDataRef)ref);
		CFIndex i = 0;
		while (i < n) {
			uint8_t b = p[i];
			if (b == 0xFE) { // 长项：0xFE, 长度, 标签, 数据
				if (i + 1 >= n) break;
				i += 3 + p[i + 1];
				continue;
			}
			if ((b & 0xFC) == 0x84) { found = 1; break; }
			int size = b & 3;
			i += 1 + (size == 3 ? 4 : size);
		}
	}
	CFRelease(ref);
	return found;
}

int yogod_hid_transient(int r) {
	// 2.4G 接收器偶尔拒掉一包时报这几种；其余错误重发也不会好
	return r == kIOReturnError || r == kIOReturnNotResponding ||
	       r == kIOReturnBusy || r == kIOReturnTimeout;
}

int yogod_hid_enumerate(yogod_hid_info *out, int cap) {
	io_iterator_t it = 0;
	if (IOServiceGetMatchingServices(MACH_PORT_NULL, IOServiceMatching(kIOHIDDeviceKey), &it) != KERN_SUCCESS) {
		return -1;
	}
	int n = 0;
	io_service_t s;
	while ((s = IOIteratorNext(it))) {
		if (n < cap) {
			yogod_hid_info *i = &out[n];
			memset(i, 0, sizeof(*i));
			IORegistryEntryGetRegistryEntryID(s, &i->entry_id);
			i->vid = int_prop(s, CFSTR(kIOHIDVendorIDKey));
			i->pid = int_prop(s, CFSTR(kIOHIDProductIDKey));
			i->usage_page = int_prop(s, CFSTR(kIOHIDPrimaryUsagePageKey));
			i->usage = int_prop(s, CFSTR(kIOHIDPrimaryUsageKey));
			i->max_in = int_prop(s, CFSTR(kIOHIDMaxInputReportSizeKey));
			i->max_out = int_prop(s, CFSTR(kIOHIDMaxOutputReportSizeKey));
			i->report_ids = uses_report_ids(s);
			CFTypeRef name = IORegistryEntryCreateCFProperty(s, CFSTR(kIOHIDProductKey), kCFAllocatorDefault, 0);
			str_value(name, i->product, sizeof(i->product));
			if (name) CFRelease(name);
		}
		n++;
		IOObjectRelease(s);
	}
	IOObjectRelease(it);
	return n;
}

static void input_cb(void *ctx, IOReturn result, void *sender, IOHIDReportType type,
                     uint32_t report_id, uint8_t *report, CFIndex len) {
	(void)result; (void)sender; (void)type; (void)report_id;
	yogodHIDInput((uintptr_t)ctx, report, (long)len);
}

static void removal_cb(void *ctx, IOReturn result, void *sender) {
	(void)result; (void)sender;
	yogodHIDRemoved((uintptr_t)ctx);
}

yogod_hid_link *yogod_hid_open(uint64_t entry_id, int in_len, uintptr_t handle, int *err) {
	*err = 0;
	io_service_t s = IOServiceGetMatchingService(MACH_PORT_NULL, IORegistryEntryIDMatching(entry_id));
	if (!s) { *err = -1; return NULL; }
	IOHIDDeviceRef dev = IOHIDDeviceCreate(kCFAllocatorDefault, s);
	IOObjectRelease(s);
	if (!dev) { *err = -2; return NULL; }
	// 不独占（kIOHIDOptionsTypeNone）：系统和别的程序照样能用这个口。
	IOReturn r = IOHIDDeviceOpen(dev, kIOHIDOptionsTypeNone);
	if (r != kIOReturnSuccess) { CFRelease(dev); *err = r; return NULL; }

	return yogod_hid_link_new(dev, in_len, handle);
}

yogod_hid_link *yogod_hid_link_new(IOHIDDeviceRef dev, int in_len, uintptr_t handle) {
	yogod_hid_link *l = calloc(1, sizeof(*l));
	l->dev = dev;
	l->buf_len = in_len > 0 ? in_len : 64;
	l->buf = calloc(1, l->buf_len);
	l->handle = handle;
	pthread_mutex_init(&l->mu, NULL);
	return l;
}

static int stopped(yogod_hid_link *l) {
	pthread_mutex_lock(&l->mu);
	int s = l->stop;
	pthread_mutex_unlock(&l->mu);
	return s;
}

void yogod_hid_attach(yogod_hid_link *l) {
	CFRunLoopRef rl = CFRunLoopGetCurrent();
	CFRetain(rl);
	IOHIDDeviceRegisterInputReportCallback(l->dev, l->buf, l->buf_len, input_cb, (void *)l->handle);
	IOHIDDeviceRegisterRemovalCallback(l->dev, removal_cb, (void *)l->handle);
	IOHIDDeviceScheduleWithRunLoop(l->dev, rl, kCFRunLoopDefaultMode);
	// 挂好之后再公开 rl：stop 看到 rl 就能叫醒它
	pthread_mutex_lock(&l->mu);
	l->rl = rl;
	pthread_mutex_unlock(&l->mu);
}

void yogod_hid_loop(yogod_hid_link *l) {
	// 带超时地跑：stop 若在进入 run loop 之前就置位，CFRunLoopStop 会落空，
	// 半秒一轮的检查保证不会永远卡住。
	while (!stopped(l)) {
		CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.5, false);
	}
	pthread_mutex_lock(&l->mu);
	CFRunLoopRef rl = l->rl;
	pthread_mutex_unlock(&l->mu);
	IOHIDDeviceRegisterInputReportCallback(l->dev, l->buf, l->buf_len, NULL, NULL);
	IOHIDDeviceRegisterRemovalCallback(l->dev, NULL, NULL);
	if (rl) IOHIDDeviceUnscheduleFromRunLoop(l->dev, rl, kCFRunLoopDefaultMode);
}

void yogod_hid_stop(yogod_hid_link *l) {
	pthread_mutex_lock(&l->mu);
	l->stop = 1;
	CFRunLoopRef rl = l->rl;
	if (rl) CFRetain(rl); // 出锁后还要用：持一份引用
	pthread_mutex_unlock(&l->mu);
	if (rl) {
		CFRunLoopStop(rl);
		CFRunLoopWakeUp(rl);
		CFRelease(rl);
	}
}

void yogod_hid_free(yogod_hid_link *l) {
	if (!l) return;
	IOHIDDeviceClose(l->dev, kIOHIDOptionsTypeNone);
	CFRelease(l->dev);
	if (l->rl) CFRelease(l->rl);
	pthread_mutex_destroy(&l->mu);
	free(l->buf);
	free(l);
}

int yogod_hid_set_report(yogod_hid_link *l, int report_id, const uint8_t *data, long len) {
	return IOHIDDeviceSetReport(l->dev, kIOHIDReportTypeOutput, report_id, data, len);
}

void yogod_hid_product(yogod_hid_link *l, char *out, int cap) {
	str_value(IOHIDDeviceGetProperty(l->dev, CFSTR(kIOHIDProductKey)), out, cap);
}
