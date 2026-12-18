// macOS 的 IOKit HID 胶水层。Go 侧只经由这里碰 IOKit。
#ifndef YOGOD_HID_DARWIN_H
#define YOGOD_HID_DARWIN_H

#include <pthread.h>
#include <stdint.h>
#include <IOKit/hid/IOHIDDevice.h>

typedef struct {
	uint64_t entry_id;
	int vid, pid;
	int usage_page, usage;
	int max_in, max_out;
	int report_ids; // 报告描述符里声明了 Report ID
	char product[256];
} yogod_hid_info;

// 填 out 至多 cap 项，返回系统里 IOHIDDevice 的总数；出错返回 -1。
int yogod_hid_enumerate(yogod_hid_info *out, int cap);

typedef struct {
	IOHIDDeviceRef dev;
	uint8_t *buf;
	CFIndex buf_len;
	uintptr_t handle;
	// run loop 线程和调用 stop 的线程都会碰下面两个字段，一律在 mu 里读写
	pthread_mutex_t mu;
	CFRunLoopRef rl; // 挂好回调的那个 run loop（attach 之后才有）
	int stop;
} yogod_hid_link;

// 打开注册表条目 entry_id 对应的设备。失败返回 NULL，*err 为 IOReturn 或负数。
yogod_hid_link *yogod_hid_open(uint64_t entry_id, int in_len, uintptr_t handle, int *err);
// 给已打开的设备建连接结构（yogod_hid_open 内部用；测试可以直接传桩设备）。
yogod_hid_link *yogod_hid_link_new(IOHIDDeviceRef dev, int in_len, uintptr_t handle);
// 在调用线程的 run loop 上挂好输入和移除回调并调度设备。返回后回调就能收到了。
// 必须在一个锁住的 OS 线程里调用，之后在同一线程上调用 yogod_hid_loop。
void yogod_hid_attach(yogod_hid_link *l);
// 跑 run loop 直到 stop，然后摘掉回调、取消调度。
void yogod_hid_loop(yogod_hid_link *l);
// 让 yogod_hid_loop 返回。可以从任意线程、在任意时刻调用（attach 之前也行）。
void yogod_hid_stop(yogod_hid_link *l);
// yogod_hid_loop 返回之后才可调用：关设备、释放内存。
void yogod_hid_free(yogod_hid_link *l);
// 同步写一个输出报告。返回 IOReturn。
int yogod_hid_set_report(yogod_hid_link *l, int report_id, const uint8_t *data, long len);
// 这个 IOReturn 是不是接收器偶发拒包那一类（值得稍等重发）。
int yogod_hid_transient(int r);
// 读设备产品名。
void yogod_hid_product(yogod_hid_link *l, char *out, int cap);

#endif
