#ifndef YOGOD_HOTKEY_DARWIN_H
#define YOGOD_HOTKEY_DARWIN_H

// 在主线程上装热键处理器并注册 n 个无修饰键热键（id 从 1 起，keycodes[i] 对应 id i+1）。
// 主循环还没跑时会排队，等 Cocoa 主循环起来后执行。
void yogod_hotkeys_register(const int *keycodes, int n);

#endif
