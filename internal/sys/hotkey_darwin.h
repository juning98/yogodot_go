#ifndef YOGOD_HOTKEY_DARWIN_H
#define YOGOD_HOTKEY_DARWIN_H

// 在主线程上装热键处理器并注册 n 个热键：第 i 个是 keycodes[i] + mods[i]（Carbon 修饰键位），
// 触发时回调 id = ids[i]；注册失败时回调 -(i+1) 和错误码。
// 主循环还没跑时会排队，等 Cocoa 主循环起来后执行。
void yogod_hotkeys_register(const int *keycodes, const int *mods, const int *ids, int n);

#endif
